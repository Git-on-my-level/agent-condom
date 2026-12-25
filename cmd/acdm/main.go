package main

import (
	"context"
	"os"
	"os/signal"
	"runtime/debug"
	"slices"
	"syscall"

	"github.com/Git-on-my-level/agent-condom/internal/app"
	"github.com/Git-on-my-level/agent-condom/internal/cli"
)

// Overridden by the release build's linker flags.
var version = "dev"

func main() {
	info, ok := debug.ReadBuildInfo()
	version := resolveVersion(version, info, ok)
	ctx := context.Background()
	stop := func() {}
	if slices.Contains(os.Args[1:], "serve") {
		ctx, stop = signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	}
	code := cli.Run(ctx, os.Args[1:], cli.Deps{Version: version, Runtime: app.Runtime{Version: version}})
	stop()
	os.Exit(code)
}
