// Command cjv is the Cangjie toolchain manager. The binary dispatches on the
// name it was invoked as: SDK tool names (cjc, cjpm, ...) run the proxy,
// cjv-init and cjv-setup prefixes run the installer, and anything else runs
// the CLI.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/cli"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/dist"
	"github.com/Zxilly/cjv/internal/proxy"
	"github.com/Zxilly/cjv/internal/sdktools"
	"github.com/spf13/cobra"
)

var (
	version   = "dev"
	updateURL string
)

func main() {
	if code := run(); code != 0 {
		os.Exit(code)
	}
}

func run() int {
	initLogging()

	dist.AppVersion = version

	toolName := proxy.ExtractToolName(os.Args[0])

	if sdktools.IsProxyTool(toolName) {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()

		if err := proxy.Run(ctx, toolName, os.Args[1:]); err != nil {
			if exitErr, ok := errors.AsType[*cjverr.ExitCodeError](err); ok {
				return exitErr.Code
			}
			fmt.Fprintln(os.Stderr, "cjv:", err)
			return 1
		}
		return 0
	}

	// cjv prints UTF-8 (Chinese) output below; switch the console to UTF-8 so it
	// renders in legacy conhost. Deferred before the pause hook so the restore
	// runs after it — the "press Enter" prompt still needs UTF-8 to display.
	// Not done on the proxy path above: that only passes external tools through
	// and must not change the shared console's code page out from under them.
	restoreConsole := enableConsoleUTF8()
	defer restoreConsole()

	if isInitInvocation(toolName) {
		// cjv-init is designed to be double-clicked from Explorer, so disable
		// cobra's mousetrap that would otherwise abort with a "use cmd.exe" notice.
		cobra.MousetrapHelpText = ""
		os.Args = append([]string{os.Args[0], "init"}, os.Args[1:]...)
		defer pauseIfStandaloneConsole()
	}

	if err := cli.Execute(version, updateURL); err != nil {
		if exitErr, ok := errors.AsType[*cjverr.ExitCodeError](err); ok {
			return exitErr.Code
		}

		return 1
	}
	return 0
}

// isInitInvocation makes the binary double as an installer when launched by name.
// Prefix match tolerates browser-renamed duplicates such as "cjv-init(1)" or "cjv-init-2".
func isInitInvocation(toolName string) bool {
	return strings.HasPrefix(toolName, "cjv-init") || strings.HasPrefix(toolName, "cjv-setup")
}

// initLogging configures the global slog logger from CJV_LOG (debug, info, warn, error; default warn).
func initLogging() {
	level := parseLogLevel(os.Getenv(config.EnvLog))
	handler := slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})
	slog.SetDefault(slog.New(handler))
}

func parseLogLevel(s string) slog.Level {
	switch strings.ToLower(s) {
	case "debug":
		return slog.LevelDebug
	case "info":
		return slog.LevelInfo
	case "error":
		return slog.LevelError
	default:
		return slog.LevelWarn
	}
}
