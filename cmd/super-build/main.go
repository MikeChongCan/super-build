// Command super-build builds one Xcode project in many git worktrees with one compilation cache.
package main

import (
	"context"
	"os"

	"golang.org/x/sys/unix"

	"github.com/MikeChongCan/super-build/internal/cli"
	"github.com/MikeChongCan/super-build/internal/mcpserver"
	"github.com/MikeChongCan/super-build/internal/proc"
)

func main() {
	ctx, stop := proc.WithSignalContext(context.Background())
	defer stop()
	_, ttyErr := unix.IoctlGetTermios(int(os.Stdout.Fd()), terminalGetAttributes)
	self, _ := os.Executable() // empty: builds clean only when the disk is low
	os.Exit(cli.Execute(ctx, os.Args[1:], os.Stdout, os.Stderr, cli.Options{
		RunMCP:      mcpserver.ServeStdio,
		StdoutIsTTY: ttyErr == nil,
		Self:        self,
	}))
}
