// Command monban は Claude Code のフックとして予算と禁止時間帯を制御する。
package main

import (
	"context"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"

	"github.com/fuchigta/monban/internal/cli"
)

// version はリリースビルドで -ldflags "-X main.version=..." により埋め込まれる。
var version = ""

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := cli.NewApp(resolveVersion()).Run(ctx, os.Args[1:])
	stop()
	os.Exit(code)
}

func resolveVersion() string {
	if version != "" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return "dev"
}
