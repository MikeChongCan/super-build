package logparse

import (
	"context"
	"io"

	"github.com/MikeChongCan/super-build/internal/proc"
)

// Run starts a child process, writes its complete output to rawLog and feeds it to the parser.
// A log write error does not stop the child: logErr reports it after the child ended.
func Run(ctx context.Context, p *Parser, rawLog io.Writer, opts proc.RunOptions) (res proc.RunResult, runErr, logErr error) {
	pr, pw := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = p.ParseReader(pr)
		_, _ = io.Copy(io.Discard, pr) // after a line that is too long to parse
	}()
	tee := proc.NewLogTeeWriter(rawLog, pw)
	opts.Stdout, opts.Stderr = tee, tee
	res, runErr = proc.Run(ctx, opts)
	if res.StartFailed {
		_, _ = io.WriteString(tee, runErr.Error()+"\n")
	}
	_ = pw.Close()
	<-done
	return res, runErr, tee.Err()
}
