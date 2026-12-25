---
name: verify
description: monban リポジトリの変更を自分で検証する手順。PR を出す前、フック・設定・init・status --json などの挙動を変えた後、作業の指示から「verify で自己検証」と参照されたときに使う。変更の種類に応じた検査の選び方、不変条件の確かめ方、実環境を汚さない手動スモーク、結果の報告の形を扱う。
---

# monban の変更を検証する

monban 本体を変更するエージェント向けの手順。monban の下で作業するときの段取りは、配布用の同梱スキル（[monban/SKILL.md](../../../internal/skills/bundled/monban/SKILL.md)）が扱う別の話。

コマンドと不変条件の正は [AGENTS.md](../../../AGENTS.md)、仕様の正は [README.md](../../../README.md)、守りの範囲と既知の弱点は [docs/SECURITY.md](../../../docs/SECURITY.md)。

## 1. 検査を選ぶ

`go vet ./...` と `go test ./...` は毎回回す。残りは、変更の種類で選ぶ（複数当てはまれば合わせる）。

| 変更 | 足す検査 |
|---|---|
| 文書だけ | 重複、相対リンクの実在 |
| `internal/` の本番コード | カバレッジ、差分ミューテーション、重複、手動スモーク |
| フックの判定パス（`internal/hook`・`internal/guard`、`cli.go` の `hookPre` / `hookPost` から呼ばれる処理） | 上の行に加えてベンチマーク |
| テストだけ | カバレッジ |
| `go.mod` の Go の版 | カバレッジ（`.testcoverage.yml` のコメントに測り直しの決まりがある）、ベンチマーク |
| ワークフロー・スクリプト | 変えたスクリプトそのもの、重複 |

| 検査 | コマンド | 時間の目安 |
|---|---|---|
| カバレッジ | `bash scripts/coverage.sh` | 数秒 |
| 差分ミューテーション | `bash scripts/mutation.sh origin/main` | 差分の量による。対象の差分が無ければ即終了、`--all` は約 7 分 |
| ベンチマーク | `bash scripts/bench.sh` | 約 20 秒 |
| 重複 | `npx --yes jscpd@5.4.3 --no-tips --no-colors .` | 数秒 |

- 時間は 4 コアの Linux での値。初回は依存やツールの取得が加わる。
- ベンチマークは他の検査と同時に走らせない（ns/op が揺れる）。ほかは並行してよい。
- 重複の検査に `--ignore` を渡さない。`.jscpd.json` の ignore に足されず置き換わり、CI と値がずれる。
- 差分ミューテーションの前に `git fetch origin` する。新規ファイルは `git add` しておかないと差分に入らない。
- 複雑度（cccc）は CI で確かめる。対象は Go だけ。
- 落ちたときに閾値・上限・下限を緩めない。テストやコードで直せなければ、止まって報告する。

## 2. 不変条件を確かめる

変更が触れる項目を確かめる。既存のテストが通るだけでなく、変更で増えた経路がテストに入っているかを見る。

| 不変条件 | 確かめ方 |
|---|---|
| pre フックは、止めないとき `permissionDecision` を含まない応答を返す（`"allow"` は自動承認になる） | `go test ./internal/hook ./internal/cli`。スモークの 1・4・5・6 で出力を見る。応答を書く経路を足したら `WriteDecision` を通っているか読む |
| フックは panic しても異常終了しない | `go test ./internal/cli -run Panic`。足した判定の処理が `preDecision` / `postContext` の `recover` の内側にあるか読む。別の goroutine の panic は拾えないので、判定中に goroutine を起こしていないかも見る |
| `monban init` は自分の exec form エントリだけを触り、冪等で、変更があるときだけバックアップする | `go test ./internal/settings` と `go test ./internal/cli -run Init`。スモークの 7 |
| API キーを設定ファイル・`state.json`・ログに書かない | `APIKey` / `apiKey` を `internal/` で検索し、渡し先が HTTP ヘッダーと `CacheKeyFor` のハッシュだけかを見る。エラー文やログに足した値にキーが混ざらないかも読む |
| `monban status --json` の項目を変えたら文書と版を揃える | `internal/hook/report.go` の json タグの差分を、[status-json.md](../../../internal/skills/bundled/monban/status-json.md) と README の例に突き合わせる。意味の変更・削除なら `ReportSchemaVersion` が上がっているか見る |

## 3. 手動スモーク

守ること:

- 本物の `~/.claude/settings.json`、実際の設定ファイル、実際の API キーに触れない。`init` には必ず `--settings` を付ける。
- 実際の LiteLLM に接続しない。`base_url` は空にするか、ローカルのスタブだけに向ける。

`MONBAN_CONFIG` だけでは足りない。`state.json` は設定ファイルと別の、ユーザーのキャッシュディレクトリに置かれる。そこで下の `m` は `HOME` と `XDG_CACHE_HOME` も一時ディレクトリに向け、親シェルの `MONBAN_OFF` と `LITELLM_API_KEY` を外す。

リポジトリのルートで、全体を 1 つの bash で実行する（変数と関数を使い回すため）。Linux で確認した手順で、macOS と Windows では未確認。

```bash
tmp="$(mktemp -d)"
go build -o "$tmp/monban" ./cmd/monban
mkdir "$tmp/home"
m() {
  env -u MONBAN_OFF -u LITELLM_API_KEY HOME="$tmp/home" XDG_CACHE_HOME="$tmp/cache" \
    MONBAN_CONFIG="$tmp/config.toml" "$tmp/monban" "$@"
}
pre() {
  echo '{"session_id":"smoke","hook_event_name":"PreToolUse","tool_name":"Bash"}' | m hook pre
  echo "exit=$?"
}

echo '## 1. 設定が無い: 判定なし'
pre

echo '## 2. 予算も時間帯も無い設定: check は exit 0、state は normal'
printf '[litellm]\nbase_url = ""\n' >"$tmp/config.toml"
m check; echo "exit=$?"
m status --json; echo "exit=$?"

echo '## 3. 終日の禁止時間帯（deny）: permissionDecision は deny'
printf '[[windows]]\nstart = "00:00"\nend = "24:00"\non_window = "deny"\n' >"$tmp/config.toml"
pre

echo '## 4. off ファイルでバイパス: 判定なし'
touch "$tmp/off"
pre
rm "$tmp/off"

echo '## 5. 取得失敗: open は判定なし、closed は deny（キーが空なので接続する前に失敗する）'
for mode in open closed; do
  printf '[litellm]\nbase_url = "http://127.0.0.1:9"\n[budget]\nfail_mode = "%s"\n' "$mode" >"$tmp/config.toml"
  pre
done

echo '## 6. 不正な設定: closed の意図が無ければ systemMessage で警告して判定なし（2 回目は警告も無し）、closed なら deny'
printf 'unknown_key = 1\n' >"$tmp/config.toml"
pre; pre
printf 'unknown_key = 1\n[budget]\nfail_mode = "closed"\n' >"$tmp/config.toml"
pre

echo '## 7. init: 他の設定を残し、2 回目は変更なし、--uninstall で元に戻る'
s="$tmp/settings.json"
cat >"$s" <<'JSON'
{
  "model": "opus",
  "hooks": {"PreToolUse": [{"matcher": "Bash", "hooks": [{"type": "command", "command": "other-hook"}]}]},
  "statusLine": {"type": "command", "command": "other-status"}
}
JSON
cp "$s" "$tmp/original.json"
m init --settings "$s" --statusline # 別の statusLine があるので警告が出る
cp "$s" "$tmp/first.json"
m init --settings "$s" --statusline # 「変更不要でした」
cmp "$s" "$tmp/first.json" && echo 'OK: 2 回目で変わらない'
cmp "$s.bak" "$tmp/original.json" && echo 'OK: バックアップは最初の内容のまま'
jq -c '.hooks, .statusLine' "$s"
m init --settings "$s" --uninstall
diff <(jq -S . "$s") <(jq -S . "$tmp/original.json") && echo 'OK: uninstall で元の内容に戻る'

rm -rf "$tmp"
```

見るところ:

- 「判定なし」は `{"hookSpecificOutput":{"hookEventName":"PreToolUse"}}` ちょうど。警告があるときは前に `systemMessage` が付く。`permissionDecision` の文字があれば不合格。
- `pre` の終了コードは deny でも 0。
- 7 の `jq` の出力で、`other-hook` と `other-status` が残り、monban のエントリが PreToolUse と PostToolUse に 1 つずつある。

変更した挙動がこの中に無ければ、同じ `m` を使って手順を足す。予算の判定を見るときは、`/key/info` に固定の JSON を返すスタブを `127.0.0.1` に立て、キーにはダミーの文字列を渡す。
`on_hard` / `on_window` の既定は `sleep` で、そのままだと最長で約 12 時間待つ。スモークでは `deny` にするか、`timeout` を付ける。

## 4. 後片付け

`git status` で、意図しないファイルが増えていないか見る。性質テスト（rapid）を落とすと再現用のファイルが作業ツリーに残る。検出力を見るために本番コードを壊したなら、戻したことを `git diff` で確かめる。

## 5. 報告する

次の 3 つを分けて書く。

1. **回したもの**: コマンド、結果、所要時間。数値が出るものは値を残す（カバレッジの合計と変わったパッケージ、ミューテーションの KILLED / LIVED / NOT COVERED / TIMED OUT、ベンチマークの allocs/op と ns/op、重複の行とトークンの率）。検証で見つけて直した不具合も書く。
2. **回さなかったもの**: 検査の名前と理由。差分が無くて省略されたミューテーションはここに入れる。
3. **未確認の範囲**: 手元で確かめられないもの（ほかの OS、Go 1.23 と stable の両方、実際の LiteLLM、Claude Code に組み込んだときの動きなど）。CI で確かめる分と、誰も確かめていない分を区別する。

失敗は出力ごと残す。「通った」だけの報告にしない。
