package hook

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// 計測対象の結果をパッケージ変数に入れ、コンパイラに呼び出しごと消されないようにする。
var (
	sinkInput    Input
	sinkDecision Decision
	sinkText     string
)

// hookPayload は Claude Code が渡すフック JSON を模したもの。ReadInput が使わない tool_input が
// 大半を占め、Edit で数十行を書き換えるときの大きさ（約 4 KB）にしてある。
func hookPayload(b *testing.B) string {
	b.Helper()
	code := strings.Repeat("\tif err != nil {\n\t\treturn fmt.Errorf(\"read %q: %w\", path, err)\n\t}\n", 28)
	data, err := json.Marshal(map[string]any{
		"session_id":      "0b6f3c1e-5a0d-4c57-9d0e-2f1f4a7f9a10",
		"transcript_path": "/home/user/.claude/projects/-home-user-src-app/0b6f3c1e-5a0d-4c57-9d0e-2f1f4a7f9a10.jsonl",
		"cwd":             "/home/user/src/app",
		"permission_mode": "default",
		"hook_event_name": "PreToolUse",
		"tool_name":       "Edit",
		"tool_use_id":     "toolu_01A2B3C4D5E6F7G8H9J0K1L2",
		"tool_input": map[string]any{
			"file_path":  "/home/user/src/app/internal/app/app.go",
			"old_string": code[:len(code)/2],
			"new_string": code,
		},
	})
	if err != nil {
		b.Fatal(err)
	}
	return string(data)
}

func BenchmarkReadInput(b *testing.B) {
	payload := hookPayload(b)
	r := strings.NewReader(payload)
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r.Reset(payload)
		in, err := ReadInput(r)
		if err != nil || in.ToolName != "Edit" {
			b.Fatalf("in = %+v, err = %v", in, err)
		}
		sinkInput = in
	}
}

// BenchmarkPreAllow は時間帯も予算も設定していないときの許可を測る。
func BenchmarkPreAllow(b *testing.B) {
	p := newPre(mustConfig(b, ""), &fakeClock{now: monday10}, nil)
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		sinkDecision = p.Run(ctx)
	}
	if !sinkDecision.Allow {
		b.Fatalf("許可の経路を測るはずが %+v", sinkDecision)
	}
}

// benchmarkPostNoop は何も注入しない Post を測る。この経路は state.json を読み書きしない。
func benchmarkPostNoop(b *testing.B, toml string) {
	now := monday10
	p := newWindowPost(b, mustConfig(b, toml), &now)
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		sinkText = p.Run(ctx, "session")
	}
	if sinkText != "" {
		b.Fatalf("何もしない経路を測るはずが %q", sinkText)
	}
}

// BenchmarkPostNoop は時間帯も予算も設定していないとき。
func BenchmarkPostNoop(b *testing.B) { benchmarkPostNoop(b, "") }

// BenchmarkPostNoopWindowClear は時間帯を設定していて、開始がまだ先のとき。次の開始と明ける時刻を
// 求めてから何もしないと決めるので、設定が無いときより計算が多い。
func BenchmarkPostNoopWindowClear(b *testing.B) { benchmarkPostNoop(b, weekdayWindows) }
