#!/usr/bin/env bash
# ミューテーションテスト（gremlins）を、比較元との差分に乗ったミュータントだけに対して
# 走らせ、生き残りの数でゲートする。CI の mutation ワークフローと手元で同じものを実行する。
#
# 使い方:
#   bash scripts/mutation.sh origin/main   # 差分実行（CI と同じ）
#   bash scripts/mutation.sh --all         # 対象パッケージ全体（ベースラインの計測用）
#
# gremlins v0.6.0 の --diff は、実際の挙動で次の癖があるため、それぞれ回避している。
# - 差分が空だと全行を変更扱いにして全件実行になる。対象パッケージの非テスト .go に差分が
#   無ければ gremlins を呼ばずに終える
# - ミュータントのファイル名は「gremlins に渡したパスからの相対パス」で git diff の
#   リポジトリルート相対パスと照合されるため、パッケージを直接渡すと全件 SKIPPED になる。
#   モジュールルート（.）を渡し、対象外のディレクトリを --exclude-files で外す
# - hunk の変更範囲を「先頭の追加行から追加行数ぶん」とみなすため、前後 3 行の既定の
#   コンテキストでは 1 つの hunk に変更の塊が 2 つあると 2 つ目を取りこぼす。diff.context=0 を
#   環境変数経由の git 設定で渡し、変更の塊ごとに hunk を分ける
# - 各ミュータントのタイムアウトは「最初のカバレッジ計測の所要時間 × 係数（既定 3）」で、
#   テストのキャッシュが効くと所要時間が 1 秒ほどに縮み、遅いテストを持つパッケージを
#   対象に足したときに正常なテストまで TIMED OUT になる。TIMED OUT は生き残りに数えられず
#   生き残りを隠すので、GOFLAGS=-count=1 でキャッシュを使わせない
set -eu

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"

# 本体のロジックを持つ internal/ 以下の全パッケージを対象にする。cmd/monban は main() の配線
# （シグナル・終了コード・バージョン解決）だけでテストが無く、NOT COVERED 3 件が上限を歪めるだけ
# なので外す。パッケージを足すときは --all で測り直し、上限も見直す。
targets=(
  internal/cli
  internal/config
  internal/guard
  internal/hook
  internal/litellm
  internal/settings
  internal/skills
  internal/spend
  internal/state
)

# 生き残り（LIVED + NOT COVERED）の上限。NOT COVERED もテストが検出しないミュータントで、
# 数えないとテストの無いコードを足しても通ってしまう。
#
# 計測値（gremlins v0.6.0・Go 1.27.1・4 コア、--all、テストの穴を塞いだ後）:
#   パッケージ          KILLED / LIVED / NOT COVERED / TIMED OUT  単独実行の所要時間
#   internal/cli          57 / 0 / 4 / 0   54s
#   internal/config       70 / 0 / 0 / 0   37s
#   internal/guard        38 / 1 / 0 / 1   32s
#   internal/hook         32 / 0 / 10 / 0  29s
#   internal/litellm      25 / 0 / 0 / 0   21s
#   internal/settings     56 / 1 / 0 / 0   34s
#   internal/spend        24 / 1 / 0 / 0   20s
#   internal/state        10 / 0 / 0 / 0   11s
#   合計 KILLED 312 / LIVED 3 / NOT COVERED 14 / TIMED OUT 1、一括の --all は約 3 分 40 秒
#   TIMED OUT の 1 件は guard.go:51 のループ変数 back++ → back-- による無限ループで、検出できている
#
# 再計測（2026-12-22、gremlins v0.6.0・Go 1.27.1、--all。internal/skills を対象に足し、status --json・
# 禁止時間帯のアナウンスを入れた後）:
#   合計 KILLED 465 / LIVED 4 / NOT COVERED 12 / TIMED OUT 3、一括の --all は約 7 分
#   TIMED OUT の増えた 2 件は guard.go の NextWindowStart のループ変数 off++ → off-- と d+off → d-off による
#   無限ループで、検出できている
#
# 生き残りはすべて、テストを足しても殺せないもの。内訳（行番号は計測時点）:
# - NOT COVERED 12: gremlins がカバレッジを取れない位置にあり、テストの有無に関係なく残る
#   - パッケージレベルの const の算術 11（hook.go の WindowPollInterval / BudgetPollInterval /
#     BudgetResetMargin / DefaultMaxWait / warnedRetention、cli.go の *HTTPTimeout 3 つ）。
#     const はカバレッジの計測対象外
#   - タグ無し switch の case 式 1（cli.go の check）。Go のカバレッジブロックは case 式の行を含まない。
#     hook/status.go にあった 2 つは if に書き換えて無くなった。新しいコードでは、const の算術と
#     タグ無し switch の case 式を避ける
# - 等価ミュータント LIVED 4:
#   - skills.go の pruneEmptyDirs の並べ替え `depth(list[i]) > depth(list[j])` → `>=`: 同じ深さの
#     ディレクトリは互いに親子でないので、消す順が入れ替わっても結果は同じ
#   - guard.go:117 `untilReset < interval` → `<=`: 等しいときはどちらも同じ値を返す
#   - spend.go:51 `c.TTL > 0` → `>= 0`: TTL 0 では内側の `age < c.TTL` が常に偽でキャッシュを使わない
#   - settings.go:39 `runtime.GOOS == "windows"` の反転: Linux（CI）では filepath.ToSlash が
#     恒等変換なので結果が変わらない
# gremlins の除外はファイル単位と変異の種類単位しかなく、どちらも検出力ごと落とすため使わない。
# 差分実行では、差分に乗った行のミュータントだけが数えられる。
max_surviving=16

if [ $# -ne 1 ]; then
  echo "使い方: bash scripts/mutation.sh <比較元の ref> | --all" >&2
  exit 2
fi
base="$1"

diff_args=()
if [ "$base" != "--all" ]; then
  changed=$(git diff --name-only --diff-filter=AMR --merge-base "$base" -- "${targets[@]}" \
    | grep -E '\.go$' | grep -v -E '_test\.go$' || true)
  if [ -z "$changed" ]; then
    echo "scripts/mutation.sh: 対象（${targets[*]}）の非テスト .go に $base からの差分が無いため省略します"
    exit 0
  fi
  echo "差分のあるファイル:"
  echo "$changed" | sed 's/^/  /'
  diff_args=(--diff "$base")
fi

exclude_args=()
while IFS= read -r dir; do
  for t in "${targets[@]}"; do
    if [ "$dir" = "$t" ]; then
      continue 2
    fi
  done
  exclude_args+=(--exclude-files "^${dir//./\\.}/[^/]+\$")
done < <(git ls-files '*.go' | grep -v -E '_test\.go$' | xargs -n1 dirname | sort -u)

report="$(mktemp)"
trap 'rm -f "$report"' EXIT

GOFLAGS=-count=1 \
  GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=diff.context GIT_CONFIG_VALUE_0=0 \
  bash scripts/tool.sh gremlins unleash \
  --output-statuses lct \
  --output "$report" \
  ${diff_args[@]+"${diff_args[@]}"} "${exclude_args[@]}" .

killed=$(jq '.mutants_killed' "$report")
lived=$(jq '.mutants_lived' "$report")
not_covered=$(jq '.mutants_not_covered' "$report")
timed_out=$(jq '[.files[].mutations[] | select(.status == "TIMED OUT")] | length' "$report")
surviving=$((lived + not_covered))

echo
echo "KILLED $killed / LIVED $lived / NOT COVERED $not_covered / TIMED OUT $timed_out"
echo "生き残り（LIVED + NOT COVERED）: $surviving（上限 $max_surviving）"
if [ "$timed_out" -gt 0 ]; then
  echo "TIMED OUT は生き残りに数えない。無限ループ以外で出ているならタイムアウトが短すぎるので --timeout-coefficient で係数を上げる"
fi
if [ "$surviving" -gt "$max_surviving" ]; then
  echo "scripts/mutation.sh: 生き残りが上限を超えています。上の LIVED / NOT COVERED を殺すテストを足してください" >&2
  exit 1
fi
