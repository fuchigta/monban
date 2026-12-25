# monban

Claude Code のフックとして動く「門番」です。LiteLLM 経由の従量課金モデルで夜間の長い自動セッションを回すときに、次の 2 つを制御します。

1. **予算**: LiteLLM のキーの spend を見て、ソフトリミットで「締めに入ってください」と警告し、ハードリミットでツール実行を止める（予算リセットまで待つ、または拒否する）。
2. **禁止時間帯**: 動かしたくない時間帯（例: 平日の日中）はツール実行を止める（時間帯が明けるまで待つ、または拒否する）。

止めるだけでなく、エージェントが先回りして段取りできるように、状態を機械可読で返す `monban status --json`、
予算・禁止時間帯が迫ったときのアナウンス、その受け取り方を書いた同梱スキル（`monban skills install`）も備えます
（[エージェントによる段取り](#エージェントによる段取りスキルと-status---json)）。再開の予約そのものはエージェント側のスケジュール機構が行い、monban は予約しません。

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

# 5. （任意）エージェント用のスキルを ~/.claude/skills に入れる
monban skills install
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

init は冪等です。何度実行してもエントリは重複せず、バイナリの場所が変わっていれば更新されます。init と `--uninstall` が monban のフックとして扱うのは下記の exec form のエントリだけで、それ以外のエントリには触れません。settings.json の他のキーはそのまま保持し、既存のファイルに変更がある場合だけ書き込み前に `settings.json.bak` へバックアップします（新規作成のときは作りません）。

自分のエントリかどうかは、`command` のパスに `monban` を含むか、ファイル名が今実行しているバイナリと同じかで見分けます。バイナリを別名（例: `gate`）で置いても冪等ですが、**`monban` を含まない名前から別の名前に変えると、前のエントリを見分けられず重複します**。名前を変える前に、古い名前のバイナリで `init --uninstall` を実行してください。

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
| `monban status [--json]` | 残枠・リセット時刻・禁止時間帯・状態を表示。`--json` で機械可読（[後述](#monban-status---json)）。無しなら statusline と同じ 1 行 |
| `monban skills <list\|install\|update\|uninstall>` | 同梱のエージェント用スキルを `~/.claude/skills` に配置・更新・削除（[後述](#monban-skills)） |
| `monban init` | settings.json にフック設定を組み込む |
| `monban check` | 設定・spend・時間帯・ガード/バイパスの状態を表示（設定が無い・不正なら非ゼロ終了） |
| `monban version` | バージョン表示（`--version` も可） |

## 設定リファレンス

パス: `os.UserConfigDir()/monban/config.toml`（環境変数 `MONBAN_CONFIG` で上書き可）。
**設定ファイルが無い場合、フックは何もしません。** 未知のキーや不正な値はエラーになり（`monban check` で確認できます）、フックは `fail_mode` に沿って止めるか警告します（[後述](#設定ファイルが不正なとき)）。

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
fail_mode = "open"       # open | closed（予算を確認できないとき・この設定ファイルが不正なとき）
cache_ttl_seconds = 60
# window_reset = "00:00"  # monban 側の日毎集計（後述）

[[windows]]
days = ["mon", "tue", "wed", "thu", "fri"]
start = "09:00"
end = "18:00"
on_window = "sleep"      # sleep | deny

[guard]
# require_env = "MONBAN_GUARD"  # 設定時、その環境変数が "1" のセッションだけ有効

[notify]
window_lead_minutes = 30  # 禁止時間帯の開始の何分前から「迫っている」と知らせるか（0 で知らせない）
```

### `[litellm]`

| キー | 既定値 | 説明 |
|---|---|---|
| `base_url` | （なし） | LiteLLM プロキシの URL。**空なら予算チェックをしない**（時間帯だけ使う場合）。`http://` だと API キーが平文で流れるので、`localhost` とループバックアドレス以外では警告する |
| `api_key_env` | `LITELLM_API_KEY` | API キーを読む環境変数名。キー自体は設定ファイルに書きません |

予算情報は `GET {base_url}/key/info`（`Authorization: Bearer <キー>`）から `spend` / `max_budget` / `budget_reset_at` / `total_spend` を読みます（トップレベル・`info` オブジェクト内のどちらでも可）。`total_spend` は `window_reset` 設定時だけ使います。リダイレクトには、スキーム・ホスト・ポートがすべて同じときだけ従います（別のオリジンに API キーを送らないため。`http` から `https` への転送も取得失敗になり上限が効かなくなるので、`base_url` に転送先を書いてください）。

### `[budget]`

| キー | 既定値 | 説明 |
|---|---|---|
| `soft_ratio` | `0.8` | ソフト閾値 = `max_budget * soft_ratio` |
| `hard_ratio` | `1.0` | ハード閾値 = `max_budget * hard_ratio` |
| `soft_usd` | （なし） | ソフト閾値の絶対額（USD）。設定時は `soft_ratio` より優先 |
| `hard_usd` | （なし） | ハード閾値の絶対額（USD）。設定時は `hard_ratio` より優先 |
| `on_hard` | `sleep` | ハードリミット到達時。`sleep` = 予算リセットまで待って自動再開、`deny` = 理由付きで拒否 |
| `fail_mode` | `open` | 予算を確認できないとき（LiteLLM から取得できない、`window_reset` の新しいウィンドウのベースラインを保存できない）と、設定ファイルが不正なとき。`open` = 許可、`closed` = 理由付きで拒否（[後述](#fail-open)） |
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
- **`state.json` に書き込めないと、新しいウィンドウのベースラインを保存できず集計できません。** 予算を確認できないときと同じく `fail_mode` に従い、`closed` なら拒否、`open` ならユーザーに警告して許可します。今のウィンドウのベースラインが保存済みで読めるなら、次のリセット時刻まではそのまま集計します。LiteLLM 側のリセットでベースラインを 0 に戻す場合も、保存できなくても `spend` をそのまま実効 spend として判定します（ただし `spend` が保存済みの古いベースラインまで増えると、そこからは差し引かれて少なく数えます）。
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

### `[notify]`

| キー | 既定値 | 説明 |
|---|---|---|
| `window_lead_minutes` | `30` | 禁止時間帯の開始の何分前から、PostToolUse で「停止が迫っている」と知らせるか（`0`〜`1440`）。`0` にすると禁止時間帯のアナウンス（予告・突入）をしない。`monban status --json` の `window_soon` の判定にも使う |

予算が「近い」の判定は、新しい閾値を足さずに既存のソフト閾値（`soft_ratio` / `soft_usd`）を使います。

## エージェントによる段取り（スキルと status --json）

monban のフックは止める側です。これに加えて、エージェント（Claude Code）が止められる前に自分で区切りをつけ、
予算のリセットや禁止時間帯の終了に合わせて作業の再開を自分のスケジュールに組めるよう、次の 3 つを用意しています。

1. `monban status --json`: 今の状態と「今止めたらいつ再開すればよいか」（`resume_at`）を返す
2. PostToolUse のアナウンス: 予算のソフトリミット到達、禁止時間帯が迫った・入ったことを、リセット時刻・明ける時刻つきで知らせる
3. 同梱スキル `monban`: アナウンスを受けたときの手順、再開の予約の仕方、予算が近いときの作業の刻み方をエージェントに教える

### monban status --json

```sh
monban status --json
```

```json
{
  "schema_version": 2,
  "state": "window_soon",
  "resume_at": "2026-12-22T18:00:00+09:00",
  "now": "2026-12-22T08:40:00+09:00",
  "config": {"path": "/home/me/.config/monban/config.toml", "status": "ok"},
  "budget": {"status": "ok", "spend_usd": 3.2, "soft_limit_usd": 8, "hard_limit_usd": 10, "remaining_usd": 6.8,
             "reset_at": "2026-12-23T00:00:00+09:00", "window_start": null, "on_hard": "sleep", "fail_mode": "open"},
  "window": {"status": "soon", "mode": "sleep", "until": null,
             "next_start": "2026-12-22T09:00:00+09:00", "next_end": "2026-12-22T18:00:00+09:00", "lead_minutes": 30}
}
```

- `state` は `unconfigured` / `config_error` / `bypassed` / `inactive` / `window_active` / `budget_exhausted` / `budget_near` / `window_soon` / `budget_unavailable` / `normal` のどれか 1 つ（複数当てはまるときはこの順で先のもの）。
- `resume_at` は止める理由（禁止時間帯・ハードリミット、または迫っている禁止時間帯・ソフトリミット）がすべて解ける時刻。分からなければ `null`。
- 設定が無い・不正・LiteLLM に繋がらないときも JSON を返し、終了コードは 0 です。`bypassed` / `inactive` のときも予算と時間帯は実際の値を返します（statusline と違い、取得もします）。
- 予算の計算（閾値・ウィンドウ集計）と時間帯の判定は statusline・`monban check`・フックと同じものを使います。spend の取得はキャッシュ（`cache_ttl_seconds`）を使います。
- 隙間なく続く禁止時間帯（例: 18:00-20:00 と 20:00-22:00）は 1 つにつないで、最後の終了を `until` / `next_end` にします。8 日以内に明けない場合は `null` です。

各項目の意味は、スキルに同梱している [status-json.md](internal/skills/bundled/monban/status-json.md) にまとめています。

### monban skills

```sh
monban skills list                 # 同梱スキルと配置状態
monban skills install              # 同梱の全スキルを ~/.claude/skills に置く
monban skills update               # monban が入れたスキルを同梱版に更新する
monban skills uninstall            # monban が入れたファイルを取り除く
monban skills install --project    # ./.claude/skills に置く
monban skills install --dir <path> # 任意のディレクトリに置く
```

- スキルはバイナリに埋め込まれていて、monban を更新したら `monban skills update` で配置先も更新します。
- 冪等です。同梱版と同じなら何も書きません。
- 配置先のスキルディレクトリに `.monban-manifest.json`（配置したファイルと sha256）を置きます。ファイルが前回入れた内容から変わっている（編集された）、または monban が入れていないファイルが同じ場所にあるときは、**何も書かずに止まります**。上書き・削除してよければ `--force` を付けます。
- `uninstall` はマニフェストに記録したファイルだけを消します。自分で足したファイルは残り、空になったディレクトリだけが消えます。
- 名前を指定すると、そのスキルだけを対象にします（例: `monban skills install monban`）。

同梱スキル `monban` の中身は [SKILL.md](internal/skills/bundled/monban/SKILL.md) です。
エージェントには、monban を自分で解除しない（`MONBAN_OFF` や `off` ファイル、設定の変更は人間の判断）ことも指示しています。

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

- 既定の `fail_mode = "open"` では、LiteLLM に繋がらない・API キーが無い・レスポンスが読めない・`window_reset` の新しいウィンドウのベースラインを `state.json` に保存できないときに**許可**します。厳密に止めたい場合は `closed` にしてください。
- 設定ファイルが無い場合もフックは何もしません（Claude Code を壊さないため）。

### 設定ファイルが不正なとき

予算も禁止時間帯も判定できないので、pre フックは設定ファイルの文面から `fail_mode` の意図を読み取って決めます。

| 設定ファイル | pre フック |
|---|---|
| `fail_mode` の値が `open` と読み取れない（`"closed"`、`"close"` など。テーブル名の書き間違いや構文エラーがあっても） | 理由付きで拒否 |
| `fail_mode` が無く、コメント以外のどこかに `closed` と書いてある（キー名の書き間違いなど） | 理由付きで拒否 |
| 読み取り権限が無い、UTF-16 で保存されているなど、中身が分からない | 理由付きで拒否 |
| 上のどれでもない（`open` と書いてある、`fail_mode` を書いていない） | セッションごとに一度、ユーザーに警告して許可 |

- `guard.require_env` を読み取れれば、その条件を満たさないセッションでは何もしません。
- 拒否されている間はエージェントも設定を直せません。人が直すか、[`off` ファイル](#バイパス手動解除)で解除してください。
- `monban check` は理由とフックの動きを表示して非ゼロで終了し、statusline には `monban config error` と表示されます。

### 出力とログ

- pre は、次のときに `systemMessage` でユーザーに警告します（エージェントへの判定は変わりません）。設定ファイルが不正で許可した、集計のベースラインを保存できないか別のオリジンに転送されて予算を確認できず許可した、`base_url` が `http://` で API キーが平文で流れる。どれもセッションごとに一度で、直ったことを pre が確かめた後に再び起きれば、また警告します。`state.json` に書けない環境では毎回出ます。
- LiteLLM のエラーは、HTTP ステータスか通信エラーの種類だけを伝えます。応答の本文は表示もログにも出しません。
- フックはどの経路でも exit 0 で終わり、stdout には Claude Code の公式スキーマに沿った JSON オブジェクトを 1 つだけ出します。止めないときは、pre は `{"hookSpecificOutput":{"hookEventName":"PreToolUse"}}`、post は `{"hookSpecificOutput":{"hookEventName":"PostToolUse"}}` を出します（設定ファイルが無い・無効化中の場合も同じ）。
- pre は `permissionDecision: "allow"` を返しません。`allow` は権限プロンプトを飛ばしてツールを自動承認してしまうためです。monban は止めるだけで、承認は通常の権限フロー（settings の allow/ask/deny ルールやユーザーの確認）に任せます。
- 判定中に予期しない内部エラー（panic）が起きても、フックは異常終了しません。pre は `fail_mode` に従い（`open` なら判定なし、`closed` なら deny）、post は何もしない応答を返します。エラー内容は stderr に出ます。
- ログは `MONBAN_DEBUG=1` のときだけ stderr に出ます。

### アナウンス（ソフトリミット・禁止時間帯）

PostToolUse で、次のときに `additionalContext` で知らせます。両方当てはまれば 1 つの応答にまとめます。

- **予算**: spend がソフト閾値以上になると、そのセッション（`session_id`）に一度だけ「締めに入ってください」と警告します（リセット予定の時刻つき）。spend が閾値を下回ると（予算リセット後など）警告済みフラグは消え、再び到達したときにまた警告します。
- **禁止時間帯**: 開始の `window_lead_minutes` 分前（ちょうどを含む）から開始まで「迫っている」、時間帯の中では「入っている」と、明ける時刻つきで知らせます。同じ時間帯（明ける時刻が同じ）については、セッションごとに予告と突入を合わせて一度だけです。記録は `state.json` の `announced` に持ち、7 日で掃除します。

どちらの文面も、`monban status --json` で状態を確かめ、再開を予約してから止まるよう促します。

### statusline

`monban $3.20/$10.00 32%` の形式で、分母はハード閾値です（`window_reset` 設定時の分子はウィンドウ内の実効 spend）。ソフト到達で `⚠`、ハード到達で `⛔`、禁止時間帯内なら `⏸ until 18:00` が付きます（隙間なく続く時間帯は最後の終了時刻。8 日以内に明けなければ `⏸ until ?`）。バイパス中は `monban OFF`、`require_env` が不成立のセッションでは `monban idle`、予算を確認できないときは `monban $?`、設定ファイルが無ければ空行です。HTTP タイムアウトは 2 秒で、キャッシュを使います。

### Windows

フックは exec form なので、Git Bash の有無に関係なく `monban.exe` が直接起動されます。`command` には `C:\Users\...\monban.exe` のようなネイティブパスがそのまま入り、パスに空白があっても問題ありません。

statusLine だけはシェル経由（Git Bash、無ければ PowerShell）で実行される文字列なので、init はパスの `\` を `/` に変換し、空白を含む場合はダブルクォートで囲んで書き込みます。Git Bash が無い環境で、パスに空白を含むと、PowerShell がクォート文字列をコマンドとして実行せず、statusline が表示されない可能性があります（未検証）。その場合は空白を含まない場所にバイナリを置いてください。

## ライセンス

MIT
