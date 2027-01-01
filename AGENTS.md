# AGENTS.md

Claude Code のフックとして動く Go のシングルバイナリです。利用者向けの仕様（設定、サブコマンド、挙動）は [README.md](README.md) が正です。
ここにはコードから見えにくいことだけを書きます。閾値・下限・対象範囲とその根拠は、各設定ファイルとスクリプトのコメントが正です。

- 変更を検証する手順（検査の選び方、不変条件の確かめ方、手動スモーク、報告の形）: [verify スキル](.claude/skills/verify/SKILL.md)。PR を出す前に使います。
- 何を守り、何を守らないか（信頼境界、バイパス経路、非目標）: [docs/SECURITY.md](docs/SECURITY.md)

## コマンド

- 静的検査とテスト: `go vet ./...` と `go test ./...`
- カバレッジの下限: `bash scripts/coverage.sh`
- ミューテーション: `bash scripts/mutation.sh origin/main`（main との差分だけを試す）
- ベンチマークの上限: `bash scripts/bench.sh`
- 重複の検査: `npx --yes jscpd@5.4.3 --no-tips --no-colors .`

`go.mod` の `go 1.23` は動作を保証する最低バージョンです。CI は 1.23 と stable の両方で、Linux と Windows でテストするので、1.23 に無い標準ライブラリの API は使えません。

## 不変条件

- pre フックは、止めないときに `permissionDecision` を含まない応答を返す。`"allow"` を返すと権限プロンプトを飛ばして自動承認になる（`internal/hook/hook.go` の `WritePreNoDecision`）。
- フックは panic しても異常終了させない。Go の panic は終了コード 2 になり、PreToolUse ではブロック扱いになる。判定の処理は `internal/cli/cli.go` の `preDecision` / `postContext` の `recover` の内側に置く。
- `monban init` は settings.json のフックのうち自分の exec form のエントリだけを触る。別の statusLine は `--force` 無しでは上書きしない。冪等で、変更があるときだけバックアップする（README の「クイックスタート」、`internal/settings/settings.go`）。
- API キーは環境変数から読み、設定ファイル・`state.json`・ログに書かない。
- `monban status --json` の項目を変えたら、同梱スキルの `internal/skills/bundled/monban/status-json.md` と README も直す。意味の変更や削除では `internal/hook/report.go` の `ReportSchemaVersion` を上げる。

## テストと品質ゲート

- 性質テスト（rapid、主に `*_prop_test.go`）では、境界の瞬間（リセット時刻や時間帯の開始ちょうど）を生成任せにしない。引く確率が低く壊れていても通るので、生成した値から境界を導いて毎ケース確かめる。
- カバレッジの数え方は Go の版で変わるので、`go test -cover` の値ではなく `scripts/coverage.sh` の値で比べる。下限は `.testcoverage.yml`。
- ミューテーションの上限と、生き残りの内訳は `scripts/mutation.sh` にある。上限は上げず、テストを足すか、等価ミュータントが出ない書き方にする。
- 複雑度（cccc）は `cccc.toml`、重複（jscpd）は `.jscpd.json` と `.github/workflows/jscpd.yml`。重複の閾値は行の重複率と比べられ、超えたときだけ落ちる。手元で `--ignore` を渡すと設定の ignore が置き換わり、値がずれる。
- フックの判定パスの性能（allocs/op と ns/op）の上限は `scripts/bench.sh`。ベンチマークを足したら、そこに上限の行も足す。
- これらの値はラチェット。改善したら同じ PR で、複雑度・重複・生き残り・ベンチマークの上限は下げ、カバレッジの下限は上げる。
- 開発用ツールは本体の `go.mod` に入れず、`tools/<ツール名>/go.mod` で版を固定して `bash scripts/tool.sh <ツール名>` で実行する。

## コミット

Conventional Commits 形式で、要約は日本語です。形式と type は [spotter](https://github.com/fuchigta/spotter) が検査し、CI（`.github/workflows/spotter.yml`）で落ちます。要約が日本語であることは検査しておらず、慣習です（Dependabot のコミットは英語のままです）。

spotter は、入れてはいけないファイル、文書のリンク切れ、差分に足した行（スキップしたテスト、個数・実測値・今の状態を書いたコメントなど）も見ます。対象と理由は `.spotter.yml` が正です。

手元で同じ検査を回すには、[リリース](https://github.com/fuchigta/spotter/releases)から `.spotter.yml` の `required_version` と同じ版のバイナリを取得し、添付の `.sha256` で確かめて、`spotter` の名前で PATH に置きます。

- コミットと push のたびに検査する: `spotter hooks install`（リポジトリにフックは入れていないので、クローンごとに実行する。`.githooks/` に作られ、`core.hooksPath` が設定される）
- PR の範囲をまとめて検査する: `spotter check --range origin/main..HEAD`

コミットごとに見る検査は、後のコミットで直しても通りません。違反したコミット自体を直します。
