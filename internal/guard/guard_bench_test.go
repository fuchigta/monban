package guard

import (
	"testing"

	"github.com/fuchigta/monban/internal/config"
	"github.com/fuchigta/monban/internal/litellm"
)

// 計測対象の結果をパッケージ変数に入れ、コンパイラに呼び出しごと消されないようにする。
var (
	sinkWindow     WindowStatus
	sinkThresholds Thresholds
	sinkBool       bool
)

// BenchmarkCheckWindows は平日の日中・平日の夜間（日跨ぎ）・週末の 3 つの時間帯を、どれにも
// 当たらない時刻で判定する。時間帯の外にいるのが普段の呼び出しで、全時間帯を今日と昨日の
// 両方について調べるため、最も計算の多い経路でもある。
func BenchmarkCheckWindows(b *testing.B) {
	ws := mustWindows(b, `
[[windows]]
days = ["mon", "tue", "wed", "thu", "fri"]
start = "09:00"
end = "12:00"

[[windows]]
days = ["mon", "tue", "wed", "thu", "fri"]
start = "22:00"
end = "07:00"
on_window = "deny"

[[windows]]
days = ["sat", "sun"]
start = "00:00"
end = "24:00"
`)
	now := at(8, 15, 0) // 火曜日。昨日（月曜日）開始の出現も曜日で省かれずに調べられる
	if CheckWindows(ws, now).Active {
		b.Fatal("時間帯の外の経路を測るはずが Active になっている")
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		sinkWindow = CheckWindows(ws, now)
	}
}

// BenchmarkBudgetThresholds は max_budget と比率から閾値を求め、spend と比べるまでを測る。
func BenchmarkBudgetThresholds(b *testing.B) {
	cfg := config.Default().Budget
	info := litellm.KeyInfo{Spend: 5, MaxBudget: fp(10)}
	if th := ComputeThresholds(cfg, info); !th.HasHard || !th.HasSoft || th.OverHard(info.Spend) {
		b.Fatalf("上限未満の経路を測るはずが th = %+v", th)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		sinkThresholds = ComputeThresholds(cfg, info)
		sinkBool = sinkThresholds.OverHard(info.Spend) || sinkThresholds.OverSoft(info.Spend)
	}
}
