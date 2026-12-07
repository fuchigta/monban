# monban

Claude Code のフックとして動く「門番」です。LiteLLM 経由の従量課金モデルで夜間の長い自動セッションを回すときに、次の 2 つを制御します。

1. **予算**: LiteLLM のキーの spend を見て、ソフトリミットで「締めに入ってください」と警告し、ハードリミットでツール実行を止める（予算リセットまで待つ、または拒否する）。
2. **禁止時間帯**: 動かしたくない時間帯（例: 平日の日中）はツール実行を止める（時間帯が明けるまで待つ、または拒否する）。

Go のシングルバイナリで、対象エージェントは当面 Claude Code のみです。

## インストール

### go install

```sh
go install github.com/fuchigta/monban/cmd/monban@latest
```

### Releases

[Releases](https://github.com/fuchigta/monban/releases) から OS / アーキテクチャに合ったバイナリ
（`monban_<version>_<os>_<arch>`）をダウンロードし、`monban`（Windows は `monban.exe`）にリネームして PATH の通った場所に置きます。`SHA256SUMS` でチェックサムを確認できます。

対応: linux / darwin の amd64・arm64、windows の amd64。

## クイックスタート

```sh
# 1. Claude Code の設定にフックを組み込む（~/.claude/settings.json）
#    初回はサンプル設定ファイルも作られる
monban init --statusline

# 2. 設定ファイルを編集する（パスは init の出力に表示される）
#    Linux:   ~/.config/monban/config.toml
#    macOS:   ~/Library/Application Support/monban/config.toml
#    Windows: %AppData%\monban\config.toml
$EDITOR ~/.config/monban/config.toml

# 3. API キーを環境変数で渡す（設定ファイルには書かない）
export LITELLM_API_KEY=sk-...

# 4. 確認
monban check
```

`monban init` のオプション:

| オプション | 意味 |
|---|---|
| （なし） | `~/.claude/settings.json` を対象にする |
| `--project` | `./.claude/settings.json` を対象にする |
| `--settings <path>` | 任意の settings.json を対象にする |
| `--statusline` | `statusLine` も monban に設定する（既に別の statusLine があれば警告してスキップ） |
| `--force` | `--statusline` で既存の別の statusLine を上書きする |
| `--uninstall` | monban のフックと（monban を指していれば）statusLine を取り除く |

init は冪等です。何度実行してもエントリは重複せず、バイナリの場所が変わっていれば更新されます。v0.1.x までの init が書いた shell form のエントリ（`"<path> hook pre"` という 1 本の文字列）も monban のフックとして認識し、再実行で下記の exec form に置き換えます。`--uninstall` はどちらの形式も取り除きます。settings.json の他のキーはそのまま保持し、変更がある場合だけ書き込み前に `settings.json.bak` へバックアップします。

組み込まれるフック（matcher `*`）。シェルを介さずバイナリを直接起動する exec form（`args` 付き）で書き込みます:

```json
{"type": "command", "command": "<monban の絶対パス>", "args": ["hook", "pre"], "timeout": 43200}
{"type": "command", "command": "<monban の絶対パス>", "args": ["hook", "post"], "timeout": 60}
```

上が `PreToolUse`、下が `PostToolUse` です。`command` は OS ネイティブの絶対パスそのままで、クォートや区切り文字の変換はしません。

## サブコマンド

| コマンド | 内容 |
|---|---|
| `monban hook pre` | PreToolUse フック。止めないときは判定なしの `{"hookSpecificOutput":{"hookEventName":"PreToolUse"}}` を出して exit 0（承認はしないので、通常の権限確認はそのまま働く）。禁止時間帯・ハードリミットでは設定に応じて待機（自動再開）か deny |
| `monban hook post` | PostToolUse フック。ソフトリミット到達時にセッションごとに一度だけ警告を注入（注入しないときは `{"hookSpecificOutput":{"hookEventName":"PostToolUse"}}` を出力） |
| `monban statusline` | statusline 用に 1 行出力（例: `monban $3.20/$10.00 32%`） |
| `monban init` | settings.json にフック設定を組み込む |
| `monban check` | 設定・spend・時間帯・ガード/バイパスの状態を表示（設定が無い・不正なら非ゼロ終了） |
| `monban version` | バージョン表示（`--version` も可） |

## 設定リファレンス

パス: `os.UserConfigDir()/monban/config.toml`（環境変数 `MONBAN_CONFIG` で上書き可）。
**設定ファイルが無い場合、フックは何もしません。** 未知のキーや不正な値はエラーになります（`monban check` で確認できます）。

```toml
[litellm]
base_url = "https://litellm.example.com"
api_key_env = "LITELLM_API_KEY"

[budget]
soft_ratio = 0.8
hard_ratio = 1.0
# soft_usd = 8.0    # 絶対額。設定時は ratio より優先
# hard_usd = 10.0
on_hard = "sleep"        # sleep | deny
fail_mode = "open"       # open | closed（LiteLLM に繋がらないとき）
cache_ttl_seconds = 60
# window_reset = "00:00"  # monban 側の日毎集計（後述）

[[windows]]
days = ["mon", "tue", "wed", "thu", "fri"]
start = "09:00"
end = "18:00"
on_window = "sleep"      # sleep | deny

[guard]
# require_env = "MONBAN_GUARD"  # 設定時、その環境変数が "1" のセッションだけ有効
```

### `[litellm]`

| キー | 既定値 | 説明 |
|---|---|---|
| `base_url` | （なし） | LiteLLM プロキシの URL。**空なら予算チェックをしない**（時間帯だけ使う場合） |
| `api_key_env` | `LITELLM_API_KEY` | API キーを読む環境変数名。キー自体は設定ファイルに書きません |

予算情報は `GET {base_url}/key/info`（`Authorization: Bearer <キー>`）から `spend` / `max_budget` / `budget_reset_at` / `total_spend` を読みます（トップレベル・`info` オブジェクト内のどちらでも可）。`total_spend` は `window_reset` 設定時だけ使います。

### `[budget]`

| キー | 既定値 | 説明 |
|---|---|---|
| `soft_ratio` | `0.8` | ソフト閾値 = `max_budget * soft_ratio` |
| `hard_ratio` | `1.0` | ハード閾値 = `max_budget * hard_ratio` |
| `soft_usd` | （なし） | ソフト閾値の絶対額（USD）。設定時は `soft_ratio` より優先 |
| `hard_usd` | （なし） | ハード閾値の絶対額（USD）。設定時は `hard_ratio` より優先 |
| `on_hard` | `sleep` | ハードリミット到達時。`sleep` = 予算リセットまで待って自動再開、`deny` = 理由付きで拒否 |
| `fail_mode` | `open` | LiteLLM から取得できないとき。`open` = 許可、`closed` = 理由付きで拒否 |
| `cache_ttl_seconds` | `60` | spend のキャッシュ有効期間（秒）。`0` でキャッシュしない |
| `window_reset` | （なし） | monban 側の集計ウィンドウのリセット時刻 `HH:MM`（ローカル時刻、`00:00`〜`23:59`）。設定すると毎日この時刻から spend を数え直す（[後述](#monban-側の日毎集計window_reset)） |

- `max_budget` が null / 0 で `hard_usd` も無ければ、予算によるゲートはありません（ソフトも同様）。
- 判定は `spend >= 閾値` です。
- キャッシュは `os.UserCacheDir()/monban/state.json` に保存されます。

### monban 側の日毎集計（`window_reset`）

LiteLLM のキーに予算（`max_budget` / `budget_duration`）を設定できない場合、`/key/info` の `spend` はリセットされない累計になります。
このままだと `hard_usd` は「生涯上限」になり、日毎の上限として回りません。`budget_reset_at` も無いので、`sleep` モードが翌日に自動再開することもありません。

`window_reset` を設定すると、monban 側で日毎に集計します。

```toml
[budget]
soft_usd = 8.0
hard_usd = 10.0
window_reset = "00:00"   # 毎日このローカル時刻に集計をリセット
on_hard = "sleep"        # 上限に達したら次の 00:00 まで待って自動再開
```

- ウィンドウ開始時点の累計（ベースライン）を `state.json` に記録し、**実効 spend = 現在の累計 − ベースライン** で判定します。ソフト/ハード閾値・statusline・`monban check`・警告文面はすべて実効 spend を使います。
- 累計には `/key/info` の `total_spend` を使い、無ければ（古い LiteLLM など）`spend` を使います。`spend` がベースラインより小さくなった場合は LiteLLM 側でリセットされたとみなし、ベースラインを 0 に戻して実効 spend = `spend` とします。
- リセット時刻を過ぎて最初に spend を見たとき、その時点の累計を新しいベースラインにします。初回（ベースライン未記録）は、その時点から数え始めます。
- `on_hard = "sleep"` では、次の `window_reset` 時刻まで待って自動再開します（LiteLLM の `budget_reset_at` もあれば早い方まで）。待機中の再確認間隔やバイパスの効き方は通常の予算待機と同じです。
- 閾値は `soft_usd` / `hard_usd` で指定するのが基本です。`max_budget` があるキーなら従来どおり `ratio × max_budget` も使えます（実効 spend と比較）。どちらも無ければ予算ゲートはありません（`monban check` に表示されます）。
- `window_reset` を設定しなければ、挙動は従来と変わりません。

注意:

- ベースラインはローカルの `state.json` に持つため、**`state.json` を消すとそのウィンドウは消した時点から数え直し**になります（それまでの分は数えません）。
- spend は LiteLLM のキー単位なので、**同じキーを他のマシンや他のツールで使った分も合算されます**。逆に、他のマシンの monban とはベースラインを共有しません（各マシンが自分の初回時点から数えます）。
- ベースラインは `base_url` と API キーのハッシュごとに記録します（キー自体は保存しません）。キーを切り替えると、そのキーのウィンドウは初回扱いになります。

### `[[windows]]`（禁止時間帯、複数可）

| キー | 既定値 | 説明 |
|---|---|---|
| `days` | 毎日 | `mon` `tue` `wed` `thu` `fri` `sat` `sun`。**開始時刻側の曜日**で判定 |
| `start` | （必須） | 開始時刻 `HH:MM`（ローカル時刻、この時刻を含む） |
| `end` | （必須） | 終了時刻 `HH:MM`（この時刻を含まない）。`24:00` 可 |
| `on_window` | `sleep` | `sleep` = 明けるまで待って自動再開、`deny` = 理由（終了時刻）付きで拒否 |

`end` が `start` 以前なら日を跨ぐ時間帯です。例えば `days = ["fri"]`, `start = "22:00"`, `end = "06:00"` は金曜 22:00 から土曜 06:00 まで。
終日を指定するには `start = "00:00"`, `end = "24:00"` とします。

### `[guard]`

| キー | 説明 |
|---|---|
| `require_env` | 設定すると、その環境変数が `"1"` のセッションでだけ monban が有効になります。夜間バッチ用のシェルだけで `export MONBAN_GUARD=1` する、といった使い方ができます |

## 挙動の注意

### バイパス（手動解除）

次のどちらかで monban のフックは無効（即許可）になります。待機（sleep）中のフックも、30〜60 秒以内にこれを検知して処理を再開します。

- 環境変数 `MONBAN_OFF=1`
- 設定ディレクトリ（`config.toml` と同じディレクトリ）にファイル `off` を置く

```sh
touch ~/.config/monban/off   # 解除
rm ~/.config/monban/off      # 戻す
```

Claude Code 起動後に環境変数は変えられないので、**実行中のセッションを解除するには `off` ファイルを使ってください**。

### 待機（sleep）とフック timeout

- `sleep` モードの PreToolUse フックは、ツール呼び出しをブロックしたまま待ちます。禁止時間帯は 30 秒ごと、予算は 60 秒ごと（リセット時刻 + 30 秒が近ければそこまで。リセット時刻は `budget_reset_at` と `window_reset` の早い方）に起きて、バイパスと状態を再確認します。予算は待機中に毎回 LiteLLM から取り直すので、管理者が上限を引き上げた場合にも追随します。
- init は PreToolUse の timeout を 43200 秒（12 時間）に設定します。Claude Code はフックが timeout すると**ツールを実行してしまう**ため、monban は 11 時間 55 分待っても解除されなければ自分から deny します。週末全体のような 12 時間を超える禁止時間帯は、待機ではなく deny になる点に注意してください。
- 待機中に Claude Code 側で中断（Esc 等）してフックが止められた場合は deny を返します。

### fail-open

- 既定の `fail_mode = "open"` では、LiteLLM に繋がらない・API キーが無い・レスポンスが読めないときに**許可**します。厳密に止めたい場合は `closed` にしてください。
- 設定ファイルが無い、または不正な場合もフックは何もしません（Claude Code を壊さないため）。不正な設定は `monban check` で非ゼロ終了し、statusline には `monban config error` と表示されます。

### 出力とログ

- フックはどの経路でも exit 0 で終わり、stdout には Claude Code の公式スキーマに沿った JSON オブジェクトを 1 つだけ出します。止めないときは、pre は `{"hookSpecificOutput":{"hookEventName":"PreToolUse"}}`、post は `{"hookSpecificOutput":{"hookEventName":"PostToolUse"}}` を出します（設定ファイルが無い・不正・無効化中の場合も同じ）。
- pre は `permissionDecision: "allow"` を返しません。`allow` は権限プロンプトを飛ばしてツールを自動承認してしまうためです。monban は止めるだけで、承認は通常の権限フロー（settings の allow/ask/deny ルールやユーザーの確認）に任せます。
- 判定中に予期しない内部エラー（panic）が起きても、フックは異常終了しません。pre は `fail_mode` に従い（`open` なら判定なし、`closed` なら deny）、post は何もしない応答を返します。エラー内容は stderr に出ます。
- ログは `MONBAN_DEBUG=1` のときだけ stderr に出ます。

### ソフトリミットの警告

PostToolUse で spend がソフト閾値以上になると、そのセッション（`session_id`）に一度だけ `additionalContext` で「締めに入ってください」という警告を注入します。spend が閾値を下回ると（予算リセット後など）警告済みフラグは消え、再び到達したときにまた警告します。

### statusline

`monban $3.20/$10.00 32%` の形式で、分母はハード閾値です（`window_reset` 設定時の分子はウィンドウ内の実効 spend）。ソフト到達で `⚠`、ハード到達で `⛔`、禁止時間帯内なら `⏸ until 18:00` が付きます。バイパス中は `monban OFF`、`require_env` が不成立のセッションでは `monban idle`、取得失敗時は `monban $?`、設定ファイルが無ければ空行です。HTTP タイムアウトは 2 秒で、キャッシュを使います。

### Windows

フックは exec form なので、Git Bash の有無に関係なく `monban.exe` が直接起動されます。`command` には `C:\Users\...\monban.exe` のようなネイティブパスがそのまま入り、パスに空白があっても問題ありません。

statusLine だけはシェル経由（Git Bash、無ければ PowerShell）で実行される文字列なので、init はパスの `\` を `/` に変換し、空白を含む場合はダブルクォートで囲んで書き込みます。Git Bash が無い環境で、パスに空白を含むと、フックの shell form と同じく PowerShell がクォート文字列をコマンドとして実行せず、statusline が表示されない可能性があります（未検証）。その場合は空白を含まない場所にバイナリを置いてください。

## ライセンス

MIT
