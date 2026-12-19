//go:build windows

package proxy

import (
	"context"
	"os"
	"os/exec"
)

// The console delivers Ctrl+C to the whole process group, including the child.
// The parent only needs to avoid exiting before the child does.
var terminationSignals = []os.Signal{os.Interrupt}

// execTool runs the tool as a child process and propagates the exit code via
// ExitCodeError so that deferred cleanup functions can still run.
func execTool(ctx context.Context, binary string, args []string, env []string) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	cmd := exec.Command(binary, args...)
	cmd.Env = env
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	return RunCmd(ctx, cmd)
}

func forwardSignal(_ *os.Process, _ os.Signal, _ <-chan struct{}) {}
