package config

import (
	"flag"
	"fmt"
	"os"
	"testing"
)

// rapidChecks はプロパティテスト（rapid）1 件あたりのケース数。rapid の既定（100）より絞って
// CI の実行時間を抑える。-rapid.checks フラグか RAPID_CHECKS 環境変数を明示したときはそちらを優先する。
const rapidChecks = "64"

func TestMain(m *testing.M) {
	flag.Parse()
	explicit := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "rapid.checks" {
			explicit = true
		}
	})
	if _, ok := os.LookupEnv("RAPID_CHECKS"); !ok && !explicit {
		if err := flag.Set("rapid.checks", rapidChecks); err != nil {
			fmt.Fprintf(os.Stderr, "config: rapid.checks の設定に失敗しました: %v\n", err)
			os.Exit(2)
		}
	}
	os.Exit(m.Run())
}
