package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/Git-on-my-level/agent-condom/internal/app"
	"github.com/Git-on-my-level/agent-condom/internal/cli"
)

// Overridden by the release build's linker flags.
var version = "dev"

func main() {
	ctx := context.Background()
	stop := func() {}
	if len(os.Args) > 1 && (os.Args[1] == "serve" || (len(os.Args) > 2 && os.Args[1] == "mcp" && os.Args[2] == "serve")) {
		ctx, stop = signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	}
	code := cli.Run(ctx, os.Args[1:], cli.Deps{Version: version, Runtime: app.Runtime{Version: version}})
	stop()
	os.Exit(code)
}
