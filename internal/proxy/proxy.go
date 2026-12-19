// Package proxy runs SDK tools (cjc, cjpm, ...) through cjv and executes
// managed child commands while preserving exit codes and forwarding
// termination signals.
package proxy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/resolve"
	"github.com/Zxilly/cjv/internal/sdktools"
	"github.com/Zxilly/cjv/internal/toolchain"
)

const maxRecursion = 20

// ExitCodeError aliases cjverr.ExitCodeError so callers in cmd/cjv and cli can
// unwrap child exit statuses consistently.
type ExitCodeError = cjverr.ExitCodeError

// ExtractToolName extracts the tool name from argv[0], stripping directory and .exe suffix.
func ExtractToolName(argv0 string) string {
	name := filepath.Base(argv0)
	if runtime.GOOS == "windows" {
		ext := filepath.Ext(name)
		if strings.EqualFold(ext, ".exe") {
			name = strings.TrimSuffix(name, ext)
		}
	}
	return name
}

func extractPlusToolchain(args []string) (string, []string, error) {
	tc, rest, present := toolchain.SplitPlusSelector(args)
	if present && tc == "" {
		return "", args, fmt.Errorf("toolchain name cannot be empty after '+'")
	}
	return tc, rest, nil
}

func checkRecursion(count int) error {
	if count >= maxRecursion {
		return &cjverr.RecursionLimitError{Max: maxRecursion}
	}
	return nil
}

// GetRecursionCount reads the recursion counter from the environment. A value
// that fails to parse fails safe to the recursion limit so corrupted values
// cannot defeat the loop guard.
func GetRecursionCount() int {
	s := os.Getenv(config.EnvRecursionCount)
	if s == "" {
		return 0
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		slog.Warn("invalid recursion counter; treating as recursion limit", "value", s)
		return maxRecursion
	}
	if n < 0 {
		return 0
	}
	return n
}

// Run is the top-level entry point for proxy mode, called when argv[0] is a known tool name.
func Run(ctx context.Context, toolName string, args []string) error {
	count := GetRecursionCount()
	if err := checkRecursion(count); err != nil {
		return err
	}

	tcOverride, remainingArgs, err := extractPlusToolchain(args)
	if err != nil {
		return err
	}

	rt, err := resolve.ActiveRuntime(ctx, tcOverride)
	if err != nil {
		return err
	}

	binary, err := sdktools.ResolveInstalledToolBinary(rt.Active.Dir, toolName)
	if err != nil {
		return err
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}

	proxyEnv := rt.ProxyEnv(os.Environ(), count)

	return execTool(ctx, binary, remainingArgs, proxyEnv)
}

// RunCmd starts an unstarted command, relays termination signals to it, and
// waits for completion. Nonzero child exits are returned as *ExitCodeError;
// start and other wait errors are preserved.
func RunCmd(ctx context.Context, cmd *exec.Cmd) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	forwarder := newTerminationForwarder()
	defer forwarder.stop()
	if err := cmd.Start(); err != nil {
		return err
	}
	forwarder.attach(cmd.Process)

	if err := cmd.Wait(); err != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			return &cjverr.ExitCodeError{Code: exitErr.ExitCode()}
		}
		return err
	}
	return nil
}

// terminationForwarder keeps the parent alive long enough to collect the
// child's exit status and relays termination signals to the child.
// Interception starts before the child is spawned, so signals arriving before
// attach are buffered and replayed once the process handle is available.
type terminationForwarder struct {
	sigCh  chan os.Signal
	procCh chan *os.Process
	done   chan struct{}
}

func newTerminationForwarder() *terminationForwarder {
	f := &terminationForwarder{
		sigCh:  make(chan os.Signal, 1),
		procCh: make(chan *os.Process, 1),
		done:   make(chan struct{}),
	}
	signal.Notify(f.sigCh, terminationSignals...)
	go f.run()
	return f
}

func (f *terminationForwarder) run() {
	var proc *os.Process
	var pending []os.Signal
	for {
		select {
		case proc = <-f.procCh:
			for _, sig := range pending {
				forwardSignal(proc, sig, f.done)
			}
			pending = nil
		case sig := <-f.sigCh:
			if proc == nil {
				pending = append(pending, sig)
				continue
			}
			forwardSignal(proc, sig, f.done)
		case <-f.done:
			return
		}
	}
}

func (f *terminationForwarder) attach(proc *os.Process) {
	f.procCh <- proc
}

func (f *terminationForwarder) stop() {
	close(f.done)
	signal.Stop(f.sigCh)
}
