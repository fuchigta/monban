// Package cli は monban のサブコマンドを実装する。
// 入出力・環境変数・時計などは App のフィールドで差し替えられる。
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/fuchigta/monban/internal/config"
	"github.com/fuchigta/monban/internal/guard"
	"github.com/fuchigta/monban/internal/hook"
	"github.com/fuchigta/monban/internal/litellm"
	"github.com/fuchigta/monban/internal/settings"
	"github.com/fuchigta/monban/internal/spend"
	"github.com/fuchigta/monban/internal/state"
)

// タイムアウト。
const (
	hookHTTPTimeout   = 10 * time.Second
	statusHTTPTimeout = 2 * time.Second
	checkHTTPTimeout  = 10 * time.Second
)

// App は CLI の実行環境。
type App struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer

	Getenv     func(string) string
	Now        func() time.Time
	Sleep      func(ctx context.Context, d time.Duration) error
	Executable func() (string, error)
	HomeDir    func() (string, error)
	Getwd      func() (string, error)
	// NewFetcher は LiteLLM クライアントを作る。テストではフェイクに差し替える。
	NewFetcher func(baseURL, apiKey string, timeout time.Duration) spend.Fetcher

	// ConfigPath / StatePath が空なら標準の場所を使う。
	ConfigPath string
	StatePath  string
	// MaxWait は pre フックが sleep で待つ上限（0 なら hook.DefaultMaxWait）。
	MaxWait time.Duration
	// SkillsFS は同梱スキルの FS。nil なら skills.Bundled()。テストでは差し替える。
	SkillsFS fs.FS
	Version  string
}

// NewApp は実環境用の App を返す。
func NewApp(version string) *App {
	return &App{
		Stdin:      os.Stdin,
		Stdout:     os.Stdout,
		Stderr:     os.Stderr,
		Getenv:     os.Getenv,
		Now:        time.Now,
		Sleep:      hook.RealSleep,
		Executable: os.Executable,
		HomeDir:    os.UserHomeDir,
		Getwd:      os.Getwd,
		NewFetcher: func(baseURL, apiKey string, timeout time.Duration) spend.Fetcher {
			return &litellm.Client{BaseURL: baseURL, APIKey: apiKey, HTTP: &http.Client{Timeout: timeout}}
		},
		Version: version,
	}
}

const usage = `monban - Claude Code の予算・時間帯の門番

使い方:
  monban hook pre        PreToolUse フック
  monban hook post       PostToolUse フック
  monban statusline      statusline 用の 1 行を出力
  monban status [--json] 残枠・リセット時刻・禁止時間帯・状態を表示（--json で機械可読）
  monban init [--settings <path>] [--project] [--statusline] [--force] [--uninstall]
                         settings.json にフック設定を組み込む
  monban check           現在の設定・spend・時間帯の状態を表示
  monban skills <list|install|update|uninstall> [--dir <path> | --project] [--force] [<name>...]
                         エージェント用スキルを ~/.claude/skills に配置・更新・削除
  monban version         バージョンを表示
`

// Run はサブコマンドを実行し、終了コードを返す。
func (a *App) Run(ctx context.Context, args []string) int {
	if len(args) == 0 {
		fmt.Fprint(a.Stderr, usage)
		return 2
	}
	switch args[0] {
	case "hook":
		if len(args) == 2 && args[1] == "pre" {
			return a.hookPre(ctx)
		}
		if len(args) == 2 && args[1] == "post" {
			return a.hookPost(ctx)
		}
		fmt.Fprint(a.Stderr, usage)
		return 2
	case "statusline":
		return a.statusline(ctx)
	case "status":
		return a.status(ctx, args[1:])
	case "init":
		return a.init(args[1:])
	case "check":
		return a.check(ctx)
	case "skills":
		return a.skills(args[1:])
	case "version", "--version", "-v":
		fmt.Fprintf(a.Stdout, "monban %s\n", a.Version)
		return 0
	case "help", "--help", "-h":
		fmt.Fprint(a.Stdout, usage)
		return 0
	default:
		fmt.Fprintf(a.Stderr, "monban: unknown command %q\n\n%s", args[0], usage)
		return 2
	}
}

func (a *App) debugf(format string, args ...any) {
	if a.Getenv("MONBAN_DEBUG") == "1" {
		fmt.Fprintf(a.Stderr, "monban: "+format+"\n", args...)
	}
}

func (a *App) configPath() (string, error) {
	if a.ConfigPath != "" {
		return a.ConfigPath, nil
	}
	return config.Path(a.Getenv)
}

func (a *App) statePath() (string, error) {
	if a.StatePath != "" {
		return a.StatePath, nil
	}
	return state.DefaultPath()
}

// offFile はバイパス用ファイルのパス（設定ファイルと同じディレクトリの "off"）。
func offFile(cfgPath string) string { return filepath.Join(filepath.Dir(cfgPath), "off") }

func (a *App) bypassed(cfgPath string) bool {
	if a.Getenv("MONBAN_OFF") == "1" {
		return true
	}
	_, err := os.Stat(offFile(cfgPath))
	return err == nil
}

func (a *App) guardActive(cfg *config.Config) bool { return a.requireEnvMet(cfg.Guard.RequireEnv) }

// requireEnvMet は guard.require_env の条件を満たすか（name が空なら常に満たす）。
func (a *App) requireEnvMet(name string) bool { return name == "" || a.Getenv(name) == "1" }

// source は予算情報の取得元を作る。予算チェックが無効なら nil。
func (a *App) source(cfg *config.Config, timeout time.Duration) spend.Source {
	if !cfg.BudgetEnabled() {
		return nil
	}
	apiKey := a.Getenv(cfg.LiteLLM.APIKeyEnv)
	sp, err := a.statePath()
	if err != nil {
		a.debugf("state path: %v", err)
	}
	cached := &spend.Cached{
		Fetcher:  a.NewFetcher(cfg.LiteLLM.BaseURL, apiKey, timeout),
		Store:    state.Store{Path: sp},
		TTL:      cfg.Budget.CacheTTL(),
		CacheKey: spend.CacheKeyFor(cfg.LiteLLM.BaseURL, apiKey),
		Now:      a.Now,
		Timeout:  timeout,
	}
	if cfg.Budget.HasWindow() {
		return &spend.Windowed{Cached: cached, ResetMin: cfg.Budget.WindowResetMin}
	}
	return cached
}

// loadForHook はフック共通のガード条件を評価する。どちらも nil なら何もしない。
// 設定ファイルが不正で、このセッションが対象なら *config.InvalidError を返す。
func (a *App) loadForHook() (*config.Config, *config.InvalidError) {
	cfgPath, err := a.configPath()
	if err != nil {
		a.debugf("config path: %v", err)
		return nil, nil
	}
	if a.bypassed(cfgPath) {
		a.debugf("bypassed")
		return nil, nil
	}
	cfg, err := config.Load(cfgPath)
	var invalid *config.InvalidError
	if errors.As(err, &invalid) {
		a.debugf("config %s: %v", cfgPath, err)
		if !a.requireEnvMet(invalid.RequireEnv) {
			return nil, nil
		}
		return nil, invalid
	}
	if err != nil { // config.ErrNotFound
		return nil, nil
	}
	if !a.guardActive(cfg) {
		a.debugf("guard: %s != 1; inactive", cfg.Guard.RequireEnv)
		return nil, nil
	}
	return cfg, nil
}

// preWarning は pre フックでユーザーに見せる警告。topic ごと・セッションごとに一度だけ出す。
type preWarning struct {
	topic, text string
	// resolved は警告の原因が無いと確かめられたか。true なら出した記録を消し、再び起きたときにまた警告する。
	resolved bool
}

// firstWarnings は ws のうち、このセッションでまだ出していないものを 1 つの文面にまとめる。
// 原因が解消したものは、出した記録を消す。
func (a *App) firstWarnings(sessionID string, ws ...preWarning) string {
	sp, err := a.statePath()
	if err != nil {
		a.debugf("state path: %v", err)
	}
	store := state.Store{Path: sp}
	var texts []string
	for _, w := range ws {
		if w.resolved {
			hook.ForgetAnnounce(store, sessionID, w.topic)
		} else if w.text != "" && hook.FirstAnnounce(store, sessionID, w.topic, a.Now()) {
			texts = append(texts, w.text)
		}
	}
	return strings.Join(texts, "\n")
}

// invalidConfigDecision は設定ファイルが不正なときの判定。読み取れた fail_mode が closed 相当なら止め、
// そうでなければ警告して通す。
func (a *App) invalidConfigDecision(sessionID string, invalid *config.InvalidError) hook.Decision {
	cfgPath, _ := a.configPath()
	if invalid.Closed {
		return hook.Deny(guard.ConfigDenyReason(cfgPath, invalid))
	}
	d := hook.Allow()
	d.Warning = a.firstWarnings(sessionID, preWarning{topic: "config", text: guard.ConfigWarning(cfgPath, invalid)})
	return d
}

// hookPre は PreToolUse フック。どの経路でも stdout には正式形の JSON を 1 つだけ書き、exit 0 で返す。
func (a *App) hookPre(ctx context.Context) int {
	if err := hook.WriteDecision(a.Stdout, a.preDecision(ctx)); err != nil {
		a.debugf("write: %v", err)
	}
	return 0
}

// preDecision は pre フックの判定を返す。フックとして無効なら Allow（判定なし）。
// 判定中に panic したら、exit 2（PreToolUse ではブロック扱い）で落ちないよう recover し、
// 設定を読めていれば fail_mode に従って判定する（読めていなければ Allow）。
func (a *App) preDecision(ctx context.Context) (d hook.Decision) {
	var cfg *config.Config
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(a.Stderr, "monban: panic in hook pre: %v\n", r)
			d = hook.Allow()
			if cfg != nil && !guard.AllowOnFetchError(cfg.Budget) {
				d = hook.Deny(guard.InternalErrorReason(r))
			}
		}
	}()
	in, err := hook.ReadInput(a.Stdin)
	if err != nil {
		a.debugf("hook input: %v", err)
	}
	cfg, invalid := a.loadForHook()
	if invalid != nil {
		return a.invalidConfigDecision(in.SessionID, invalid)
	}
	if cfg == nil {
		return hook.Allow()
	}
	// 待機が長引いても、その間に他のフックが出した警告の記録を消さないよう、判定の前に消す。
	a.firstWarnings(in.SessionID, preWarning{topic: "config", resolved: true})
	cfgPath, _ := a.configPath()
	maxWait := a.MaxWait
	if maxWait == 0 {
		maxWait = hook.DefaultMaxWait
	}
	p := &hook.Pre{
		Config:   cfg,
		Source:   a.source(cfg, hookHTTPTimeout),
		Now:      a.Now,
		Sleep:    a.Sleep,
		Bypassed: func() bool { return a.bypassed(cfgPath) },
		MaxWait:  maxWait,
		Logf:     a.debugf,
	}
	d = p.Run(ctx)
	plaintext := ""
	if cfg.LiteLLM.PlaintextKey() {
		plaintext = guard.PlaintextKeyWarning
	}
	d.Warning = a.firstWarnings(in.SessionID,
		preWarning{topic: "budget", text: d.Warning, resolved: d.BudgetOK},
		preWarning{topic: "plaintext-key", text: plaintext, resolved: plaintext == ""})
	return d
}

// hookPost は PostToolUse フック。どの経路でも stdout には正式形の JSON を 1 つだけ書き、exit 0 で返す。
func (a *App) hookPost(ctx context.Context) int {
	if err := hook.WriteAdditionalContext(a.Stdout, a.postContext(ctx)); err != nil {
		a.debugf("write: %v", err)
	}
	return 0
}

// postContext は post フックで注入する文面を返す（空なら無操作）。panic したら recover して無操作にする。
func (a *App) postContext(ctx context.Context) (text string) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(a.Stderr, "monban: panic in hook post: %v\n", r)
			text = ""
		}
	}()
	in, err := hook.ReadInput(a.Stdin)
	if err != nil {
		a.debugf("hook input: %v", err)
	}
	cfg, _ := a.loadForHook() // 設定が不正なことは pre フックが知らせる
	if cfg == nil {
		return ""
	}
	sp, err := a.statePath()
	if err != nil {
		a.debugf("state path: %v", err)
		return ""
	}
	p := &hook.Post{
		Config: cfg,
		Source: a.source(cfg, hookHTTPTimeout),
		Store:  state.Store{Path: sp},
		Now:    a.Now,
		Logf:   a.debugf,
	}
	return p.Run(ctx, in.SessionID)
}

func (a *App) statusline(ctx context.Context) int {
	_, _ = io.Copy(io.Discard, io.LimitReader(a.Stdin, 16<<20))
	fmt.Fprintln(a.Stdout, a.statusText(ctx))
	return 0
}

func (a *App) statusText(ctx context.Context) string {
	in := a.collectStatus(ctx, statusHTTPTimeout, false)
	if in.ConfigPath == "" {
		return ""
	}
	if in.Bypassed {
		return "monban OFF"
	}
	if errors.Is(in.ConfigErr, config.ErrNotFound) {
		return ""
	}
	if in.ConfigErr != nil {
		return "monban config error"
	}
	return hook.FormatStatus(in)
}

// collectStatus は statusline と status --json の材料（設定・バイパス・ガード・予算情報）を集める。
// always が false なら、バイパス中・ガード不成立のときは予算情報を取得しない（statusline の負荷を抑えるため）。
func (a *App) collectStatus(ctx context.Context, timeout time.Duration, always bool) hook.StatusInput {
	in := hook.StatusInput{Now: a.Now()}
	cfgPath, err := a.configPath()
	if err != nil {
		in.ConfigErr = err
		return in
	}
	in.ConfigPath = cfgPath
	in.Bypassed = a.bypassed(cfgPath)
	cfg, err := config.Load(cfgPath)
	if err != nil {
		in.ConfigErr = err
		return in
	}
	in.Config = cfg
	in.GuardActive = a.guardActive(cfg)
	if !always && (in.Bypassed || !in.GuardActive) {
		return in
	}
	if src := a.source(cfg, timeout); src != nil {
		info, err := src.Get(ctx, false)
		if err != nil {
			in.FetchErr = err
		} else {
			in.Info = &info
		}
	}
	return in
}

// status は monban status [--json]。--json なら機械可読な JSON を、無ければ statusline と同じ 1 行を出す。
// 設定が無い・不正でも JSON として状態を返し、終了コードは 0 にする（呼び出し側が state を見て判断する）。
func (a *App) status(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	asJSON := fs.Bool("json", false, "JSON で出力する")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(a.Stderr, "monban status: unexpected arguments: %v\n", fs.Args())
		return 2
	}
	if !*asJSON {
		fmt.Fprintln(a.Stdout, a.statusText(ctx))
		return 0
	}
	r := hook.BuildReport(a.collectStatus(ctx, checkHTTPTimeout, true))
	enc := json.NewEncoder(a.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(r); err != nil {
		fmt.Fprintf(a.Stderr, "monban status: %v\n", err)
		return 1
	}
	return 0
}

func (a *App) init(args []string) int {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	settingsPath := fs.String("settings", "", "settings.json のパス")
	project := fs.Bool("project", false, "./.claude/settings.json を対象にする")
	statusline := fs.Bool("statusline", false, "statusLine も設定する")
	force := fs.Bool("force", false, "既存の statusLine を上書きする")
	uninstall := fs.Bool("uninstall", false, "monban の設定を取り除く")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(a.Stderr, "monban init: unexpected arguments: %v\n", fs.Args())
		return 2
	}
	if *settingsPath != "" && *project {
		fmt.Fprintln(a.Stderr, "monban init: --settings と --project は同時に指定できません")
		return 2
	}

	path := *settingsPath
	switch {
	case *project:
		wd, err := a.Getwd()
		if err != nil {
			fmt.Fprintf(a.Stderr, "monban init: %v\n", err)
			return 1
		}
		path = filepath.Join(wd, ".claude", "settings.json")
	case path == "":
		home, err := a.HomeDir()
		if err != nil {
			fmt.Fprintf(a.Stderr, "monban init: %v\n", err)
			return 1
		}
		path = filepath.Join(home, ".claude", "settings.json")
	}

	exe, err := a.Executable()
	if err == nil {
		exe, err = filepath.Abs(exe)
	}
	if err != nil {
		fmt.Fprintf(a.Stderr, "monban init: executable path: %v\n", err)
		return 1
	}

	res, err := settings.InstallFile(path, settings.Options{
		Exe:         exe,
		PreTimeout:  hook.PreHookTimeout,
		PostTimeout: hook.PostHookTimeout,
		Statusline:  *statusline,
		Force:       *force,
		Uninstall:   *uninstall,
	})
	if err != nil {
		fmt.Fprintf(a.Stderr, "monban init: %v\n", err)
		return 1
	}
	for _, w := range res.Warnings {
		fmt.Fprintf(a.Stderr, "警告: %s\n", w)
	}
	if res.Created {
		fmt.Fprintf(a.Stdout, "%s を新規作成しました\n", path)
	} else if res.Changed {
		fmt.Fprintf(a.Stdout, "%s を更新しました（変更前の内容は %s.bak）\n", path, path)
	} else {
		fmt.Fprintf(a.Stdout, "%s は変更不要でした\n", path)
	}
	if *uninstall {
		return 0
	}

	cfgPath, err := a.configPath()
	if err != nil {
		fmt.Fprintf(a.Stderr, "monban init: config path: %v\n", err)
		return 1
	}
	if _, err := os.Stat(cfgPath); err == nil {
		fmt.Fprintf(a.Stdout, "設定ファイル: %s（既存のため変更していません）\n", cfgPath)
		return 0
	}
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		fmt.Fprintf(a.Stderr, "monban init: %v\n", err)
		return 1
	}
	if err := os.WriteFile(cfgPath, []byte(config.Sample), 0o600); err != nil {
		fmt.Fprintf(a.Stderr, "monban init: %v\n", err)
		return 1
	}
	fmt.Fprintf(a.Stdout, `サンプル設定を作成しました: %s

次の手順:
  1. 設定ファイルを編集し、[litellm] base_url を実際の LiteLLM の URL にする
     （予算・禁止時間帯・on_hard / on_window を必要に応じて調整）
  2. API キーを環境変数で渡す（設定ファイルには書かない）:
       export LITELLM_API_KEY=sk-...
  3. monban check で設定と spend の取得を確認する
`, cfgPath)
	return 0
}

// invalidConfigEffect は設定ファイルが不正なときに pre フックがどう動くかの説明。
func (a *App) invalidConfigEffect(err error) string {
	var invalid *config.InvalidError
	if errors.As(err, &invalid) && invalid.Closed {
		return "fail_mode=closed とみなし、フックはツール実行を拒否します"
	}
	return "fail_mode=open とみなし、フックは警告だけで止めません（予算も禁止時間帯も効きません）"
}

func (a *App) check(ctx context.Context) int {
	out := a.Stdout
	fmt.Fprintf(out, "monban %s\n", a.Version)
	cfgPath, err := a.configPath()
	if err != nil {
		fmt.Fprintf(out, "設定ファイル: パスを決定できません: %v\n", err)
		return 1
	}
	fmt.Fprintf(out, "設定ファイル: %s\n", cfgPath)
	cfg, err := config.Load(cfgPath)
	if errors.Is(err, config.ErrNotFound) {
		fmt.Fprintln(out, "  見つかりません（monban init で作成できます）。フックは何もしません。")
		return 1
	}
	if err != nil {
		fmt.Fprintf(out, "  設定が不正です: %v\n", err)
		fmt.Fprintf(out, "  → %s\n", a.invalidConfigEffect(err))
		return 1
	}
	fmt.Fprintln(out, "  OK")

	now := a.Now()
	fmt.Fprintf(out, "現在時刻: %s\n", now.Format("2006-01-02 15:04:05 MST (Mon)"))

	// バイパス・ガード
	off := offFile(cfgPath)
	_, offErr := os.Stat(off)
	fmt.Fprintf(out, "バイパス: MONBAN_OFF=%q, %s %s\n", a.Getenv("MONBAN_OFF"), off, map[bool]string{true: "あり", false: "なし"}[offErr == nil])
	if a.bypassed(cfgPath) {
		fmt.Fprintln(out, "  → バイパス中: フックは何もしません")
	}
	if cfg.Guard.RequireEnv == "" {
		fmt.Fprintln(out, "ガード: require_env 未設定（全セッションで有効）")
	} else {
		fmt.Fprintf(out, "ガード: %s=%q → %s\n", cfg.Guard.RequireEnv, a.Getenv(cfg.Guard.RequireEnv),
			map[bool]string{true: "有効", false: "無効（このシェルのセッションには適用されません）"}[a.guardActive(cfg)])
	}

	// 時間帯
	if len(cfg.Windows) == 0 {
		fmt.Fprintln(out, "禁止時間帯: なし")
	} else {
		fmt.Fprintln(out, "禁止時間帯:")
		for _, w := range cfg.Windows {
			days := "毎日"
			if len(w.Days) > 0 {
				days = fmt.Sprint(w.Days)
			}
			fmt.Fprintf(out, "  %s %s-%s on_window=%s\n", days, w.Start, w.End, w.OnWindow)
		}
		if ws := guard.CheckWindows(cfg.Windows, now); ws.Active {
			mode := "sleep（明けるまで待機）"
			if ws.Deny {
				mode = "deny"
			}
			fmt.Fprintf(out, "  → 現在は禁止時間帯内: %s まで / %s\n", guard.FormatClock(ws.Until, now), mode)
		} else {
			fmt.Fprintln(out, "  → 現在は禁止時間帯外")
		}
	}

	// 予算
	if !cfg.BudgetEnabled() {
		fmt.Fprintln(out, "予算: litellm.base_url 未設定のためチェックしません")
		return 0
	}
	fmt.Fprintf(out, "予算: base_url=%s on_hard=%s fail_mode=%s cache_ttl=%ds\n",
		cfg.LiteLLM.BaseURL, cfg.Budget.OnHard, cfg.Budget.FailMode, cfg.Budget.CacheTTLSeconds)
	if cfg.LiteLLM.PlaintextKey() {
		fmt.Fprintf(out, "  警告: %s\n", guard.PlaintextKeyWarning)
	}
	if cfg.Budget.HasWindow() {
		fmt.Fprintf(out, "  集計ウィンドウ: 毎日 %s（ローカル時刻）にリセット\n", cfg.Budget.WindowReset)
	}
	if a.Getenv(cfg.LiteLLM.APIKeyEnv) == "" {
		fmt.Fprintf(out, "  環境変数 %s が空です\n", cfg.LiteLLM.APIKeyEnv)
	} else {
		fmt.Fprintf(out, "  環境変数 %s: 設定あり\n", cfg.LiteLLM.APIKeyEnv)
	}
	info, err := a.source(cfg, checkHTTPTimeout).Get(ctx, true)
	if err != nil {
		fmt.Fprintf(out, "  予算を確認できません: %v\n", err)
		if guard.AllowOnFetchError(cfg.Budget) {
			fmt.Fprintln(out, "  → fail_mode=open: フックは許可します")
		} else {
			fmt.Fprintln(out, "  → fail_mode=closed: フックは deny します")
		}
		return 0
	}
	maxBudget := "なし"
	if info.MaxBudget != nil {
		maxBudget = guard.FormatUSD(*info.MaxBudget)
	}
	reset := "なし"
	if info.BudgetResetAt != nil {
		reset = info.BudgetResetAt.In(now.Location()).Format("2006-01-02 15:04 MST")
	}
	if w := info.Window; w != nil {
		fmt.Fprintf(out, "  %s=%s max_budget=%s budget_reset_at=%s\n", w.CounterName, guard.FormatUSD(w.Counter), maxBudget, reset)
		fmt.Fprintf(out, "  ウィンドウ: %s 開始、次回リセット %s、ベースライン %s\n",
			w.Start.In(now.Location()).Format("2006-01-02 15:04"), w.NextReset.In(now.Location()).Format("2006-01-02 15:04"), guard.FormatUSD(w.Baseline))
		fmt.Fprintf(out, "  ウィンドウ内 spend=%s\n", guard.FormatUSD(info.Spend))
	} else {
		fmt.Fprintf(out, "  spend=%s max_budget=%s budget_reset_at=%s\n", guard.FormatUSD(info.Spend), maxBudget, reset)
	}
	th := guard.ComputeThresholds(cfg.Budget, info)
	soft, hard := "なし", "なし"
	if th.HasSoft {
		soft = guard.FormatUSD(th.Soft)
	}
	if th.HasHard {
		hard = guard.FormatUSD(th.Hard)
	}
	fmt.Fprintf(out, "  ソフト閾値=%s ハード閾値=%s\n", soft, hard)
	switch {
	case th.OverHard(info.Spend):
		fmt.Fprintf(out, "  → ハードリミット到達: %s\n", cfg.Budget.OnHard)
	case th.OverSoft(info.Spend):
		fmt.Fprintln(out, "  → ソフトリミット到達: PostToolUse で警告します")
	case !th.HasHard:
		fmt.Fprintln(out, "  → max_budget も hard_usd も無いため予算ゲートはありません")
	default:
		fmt.Fprintln(out, "  → 予算内")
	}
	return 0
}
