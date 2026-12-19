package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/env"
	"github.com/Zxilly/cjv/internal/i18n"
	"github.com/Zxilly/cjv/internal/proxy"
	"github.com/Zxilly/cjv/internal/resolve"
	"github.com/Zxilly/cjv/internal/sdktools"
	"github.com/Zxilly/cjv/internal/toolchain"
	"github.com/spf13/cobra"
)

type runCmd struct {
	app            *app
	whichToolchain string
}

func newRunCmd(a *app) *runCmd {
	return &runCmd{app: a}
}

func (c *runCmd) runCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:                "run [--install] <toolchain> <command> [args...]",
		Short:              i18n.T("RunCmdShort", nil),
		Long:               i18n.T("RunCmdLong", nil),
		Args:               cobra.ArbitraryArgs,
		RunE:               c.runRun,
		DisableFlagParsing: true,
	}
	cmd.Flags().Bool("install", false, i18n.T("RunFlagInstall", nil))
	return cmd
}

func (c *runCmd) execCommand() *cobra.Command {
	return &cobra.Command{
		Use:                "exec [+toolchain] <command> [args...]",
		Short:              i18n.T("ExecCmdShort", nil),
		Long:               i18n.T("ExecCmdLong", nil),
		Args:               cobra.ArbitraryArgs,
		RunE:               c.execRun,
		DisableFlagParsing: true,
	}
}

func (c *runCmd) whichCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "which [command]",
		Short: i18n.T("WhichCmdShort", nil),
		Long:  i18n.T("WhichCmdLong", nil),
		Args:  cobra.MaximumNArgs(1),
		RunE:  c.runWhich,
	}
	cmd.Flags().StringVar(&c.whichToolchain, "toolchain", "", i18n.T("WhichFlagToolchain", nil))
	return cmd
}

func (c *runCmd) execRun(cmd *cobra.Command, args []string) error {
	defer c.app.restoreEnvironment()
	tcOverride, remaining, err := c.app.stripGlobalFlagPrefix(args, true)
	if err != nil {
		return err
	}
	if tcOverride != "" && c.app.selector != "" {
		return errors.New(i18n.T("RootMultipleSelectors", nil))
	}
	if tcOverride == "" {
		tcOverride = c.app.selector
	}
	if err := c.app.applyInvocation(cmd); err != nil {
		return err
	}
	if c.app.output.isJSON() {
		return &cjverr.UnsupportedForJSONError{Command: "exec"}
	}
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	if len(remaining) > 0 && (remaining[0] == "--help" || remaining[0] == "-h") {
		return cmd.Help()
	}
	if len(remaining) == 0 {
		_ = cmd.Help()
		return errors.New(i18n.T("ExecMissingCommand", nil))
	}
	return runRuntimeCommand(ctx, tcOverride, remaining[0], remaining[1:])
}

func (c *runCmd) runRun(cmd *cobra.Command, args []string) error {
	defer c.app.restoreEnvironment()

	install := false
	installSpecified := false
flagLoop:
	for len(args) > 0 {
		consumed, err := c.app.applyGlobalFlag(args)
		if err != nil {
			return err
		}
		if consumed > 0 {
			args = args[consumed:]
			continue
		}
		if value, found := strings.CutPrefix(args[0], "--install="); found {
			enabled, err := strconv.ParseBool(value)
			if err != nil {
				return fmt.Errorf(i18n.T("RootInvalidFlagValue", nil), "--install", value)
			}
			install = enabled
			installSpecified = true
			args = args[1:]
			continue
		}
		switch args[0] {
		case "--install":
			install = true
			installSpecified = true
			args = args[1:]
		case "--help", "-h":
			return cmd.Help()
		case "--":
			args = args[1:]
			break flagLoop
		default:
			break flagLoop
		}
	}
	if install && c.app.noAutoInstall {
		return errors.New(i18n.T("RunInstallConflict", nil))
	}
	if err := c.app.applyInvocation(cmd); err != nil {
		return err
	}
	ctx := cmd.Context()
	if installSpecified {
		ctx = resolve.WithAutoInstall(ctx, install)
	}
	if c.app.output.isJSON() {
		return &cjverr.UnsupportedForJSONError{Command: "run"}
	}
	if len(args) < 2 {
		_ = cmd.Help()
		return errors.New(i18n.T("RunMissingCommand", nil))
	}
	return runRuntimeCommand(ctx, args[0], args[1], args[2:])
}

func runRuntimeCommand(ctx context.Context, tcOverride, command string, commandArgs []string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	rt, err := resolve.ActiveRuntime(ctx, tcOverride)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	runtimeEnv := rt.ProxyEnv(os.Environ(), proxy.GetRecursionCount())
	if resolved, ok := env.LookPathInEnv(command, runtimeEnv); ok {
		command = resolved
	}

	child := exec.CommandContext(ctx, command, commandArgs...)
	child.Env = runtimeEnv
	child.Stdin = os.Stdin
	child.Stdout = os.Stdout
	child.Stderr = os.Stderr
	return proxy.RunCmd(ctx, child)
}

func resolveToolchainToolPath(tcDir, command string) (string, bool) {
	return env.ResolveToolPath(tcDir, command)
}

type whichResult struct {
	Tool      string `json:"tool,omitempty"`
	Path      string `json:"path"`
	Toolchain string `json:"toolchain"`
}

func (r whichResult) Text() string { return r.Path }

func (c *runCmd) runWhich(cmd *cobra.Command, args []string) error {
	dir, name, _, err := toolchain.InspectActive(cmd.Context(), c.app.toolchain(c.whichToolchain))
	if err != nil {
		return queryInstallError(err)
	}
	if len(args) == 0 {
		return c.app.output.renderTo(cmdOut(cmd), whichResult{Path: dir, Toolchain: name})
	}
	toolPath, found := resolveToolchainToolPath(dir, args[0])
	if !found {
		if sdktools.IsProxyTool(args[0]) {
			binary, _ := sdktools.ResolveToolBinary(dir, args[0])
			return &cjverr.ToolNotInToolchainError{Tool: args[0], Path: binary}
		}
		return &cjverr.UnknownToolError{Name: args[0]}
	}
	return c.app.output.renderTo(cmdOut(cmd), whichResult{Tool: args[0], Path: toolPath, Toolchain: name})
}
