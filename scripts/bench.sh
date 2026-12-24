#!/usr/bin/env bash
# フックの判定パスのベンチマークを繰り返し測り、中央値が上限を超えたら不合格にする。
# CI の bench ジョブと手元で同じものを実行する。
#
# フックはツール呼び出しのたびに起動するので、判定が遅くなるとすべてのツール実行に効く。
#
# 使い方: bash scripts/bench.sh
set -eu

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"

# 1 回の値はノイズが大きいので、ベンチマークごとに count 回測った中央値で判定する。
count=10
benchtime=200ms

# 上限（ラチェット）。改善したら同じ PR で下げる。ベンチマークを足したらここにも行を足す
# （行の無いベンチマークと、結果の無い行はどちらも不合格にする）。
#
# allocs/op は実行環境で揺れないので、厳しく見る。
# - 自前のコードだけの経路は実測値ちょうど（余裕 0）。go1.23.12・1.27.1・1.27.5 で各 10 回測って
#   すべて同じ値だったので、1 回でも増えたらコードの変化とみなせる
# - ReadInput は実測 10 に 2 を足す。割り当ては io.ReadAll と encoding/json の内部で起き、
#   Go の版で変わる（go1.23.12 では 16）。CI は stable を使うので、小さな変化では落とさない
# ns/op は CPU と相乗りの負荷で揺れるので、桁違いの悪化だけを捕まえる緩い上限にする。
# 実測の中央値の 2 倍を目安に切り上げる。BudgetThresholds は数 ns しかなく、わずかな差が
# 大きな比率になるので約 3 倍にしている。
#
# 実測の中央値（2026-12-24、go1.27.5、4 コアの Linux、10 回）と、10 回の最小〜最大:
#   CheckWindows          437 ns（417〜503）         0 allocs
#   BudgetThresholds      6.3 ns（6.1〜8.5）         0 allocs
#   ReadInput             18569 ns（17445〜31696）  10 allocs
#   PreAllow              53.1 ns（49.7〜63.4）      0 allocs
#   PostNoop              27.9 ns（26.2〜44.8）      0 allocs
#   PostNoopWindowClear   1997 ns（1741〜2486）      2 allocs
#
# 名前 allocs/op の上限 ns/op の上限
limits='
CheckWindows          0    900
BudgetThresholds      0     20
ReadInput            12  40000
PreAllow              0    110
PostNoop              0     60
PostNoopWindowClear   2   4000
'

out="$(mktemp)"
trap 'rm -f "$out"' EXIT

go version
# パイプにすると go test の失敗を取りこぼすので、いったんファイルに受ける。
if ! go test -run '^$' -bench . -benchtime "$benchtime" -count "$count" \
  ./internal/guard ./internal/hook >"$out" 2>&1; then
  cat "$out"
  echo "scripts/bench.sh: ベンチマークの実行に失敗しました" >&2
  exit 1
fi
cat "$out"
echo

LIMITS="$limits" awk -v count="$count" '
  function median(name, metric,    n, i, j, v, a) {
    n = samples[name]
    for (i = 1; i <= n; i++) {
      v = value[name, metric, i]
      for (j = i - 1; j >= 1 && a[j] > v; j--) a[j + 1] = a[j]
      a[j + 1] = v
    }
    return n % 2 ? a[(n + 1) / 2] : (a[n / 2] + a[n / 2 + 1]) / 2
  }
  function fail(msg) { print "NG: " msg; failed = 1 }

  /^Benchmark/ && / ns\/op/ {
    name = $1
    sub(/^Benchmark/, "", name)
    sub(/-[0-9]+$/, "", name) # GOMAXPROCS の接尾辞
    if (!(name in samples)) order[++names] = name
    i = ++samples[name]
    for (f = 3; f < NF; f++)
      if ($(f + 1) == "ns/op" || $(f + 1) == "allocs/op") value[name, $(f + 1), i] = $f + 0
    if (!((name, "allocs/op", i) in value)) noallocs[name] = 1
  }

  END {
    rows = split(ENVIRON["LIMITS"], line, "\n")
    for (r = 1; r <= rows; r++)
      if (split(line[r], c, " ") == 3) {
        max_allocs[c[1]] = c[2] + 0
        max_ns[c[1]] = c[3] + 0
        if (!(c[1] in samples)) fail(c[1] " の結果がありません")
      }
    printf "%-22s %10s %6s %12s %8s\n", "中央値", "allocs/op", "max", "ns/op", "max"
    for (k = 1; k <= names; k++) {
      name = order[k]
      if (!(name in max_ns)) { fail(name " の上限が scripts/bench.sh にありません"); continue }
      if (samples[name] != count) fail(name " の結果が " samples[name] " 回分しかありません（" count " 回必要）")
      if (name in noallocs) fail(name " が allocs/op を出していません（b.ReportAllocs を呼んでください）")
      allocs = median(name, "allocs/op")
      ns = median(name, "ns/op")
      printf "%-22s %10g %6d %12.1f %8d\n", name, allocs, max_allocs[name], ns, max_ns[name]
      if (allocs > max_allocs[name]) fail(name " の allocs/op " allocs " が上限 " max_allocs[name] " を超えています")
      if (ns > max_ns[name]) fail(name " の ns/op " ns " が上限 " max_ns[name] " を超えています")
    }
    if (failed) exit 1
    print "OK: すべて上限以内です"
  }
' "$out"
