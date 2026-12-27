// Command super-build builds one Xcode project in many git worktrees with one compilation cache.
package main

import (
	"context"
	"os"

	"golang.org/x/sys/unix"

	"github.com/MikeChongCan/super-build/internal/cli"
	"github.com/MikeChongCan/super-build/internal/mcpserver"
	"github.com/MikeChongCan/super-build/internal/slots"
)

func main() {
	slots.Exec(os.Args[1:]) // before the signal handlers: the build must get the signals
	_, ttyErr := unix.IoctlGetTermios(int(os.Stdout.Fd()), terminalGetAttributes)
	self, _ := os.Executable() // empty: builds clean only when the disk is low
	os.Exit(cli.Execute(context.Background(), os.Args[1:], os.Stdout, os.Stderr, cli.Options{
		RunMCP:      mcpserver.ServeStdio,
		StdoutIsTTY: ttyErr == nil,
		Self:        self,
	}))
}
