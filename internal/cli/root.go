// Package cli implements cjv's command-line interface in a single flat package.
// Each Execute call builds a fresh, isolated app and Cobra command tree with
// zero mutable package-level command state.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/dist"
	"github.com/Zxilly/cjv/internal/i18n"
	"github.com/Zxilly/cjv/internal/lifecycle"
	"github.com/Zxilly/cjv/internal/progress"
	"github.com/Zxilly/cjv/internal/resolve"
	"github.com/Zxilly/cjv/internal/toolchain"
	"github.com/fatih/color"
	"github.com/mattn/go-isatty"
	"github.com/spf13/cobra"
)

// app owns the state and Cobra command tree for a single CLI invocation.
type app struct {
	output        renderer
	root          *cobra.Command
	version       string
	updateURL     string
	selector      string
	offline       bool
	configFile    string
	noAutoInstall bool
	quiet         bool
	verbose       bool
	environment   map[string]*string
}

func newBaseApp(ver, updURL string) *app {
	return &app{
		root:      &cobra.Command{},
		version:   ver,
		updateURL: updURL,
	}
}

func newApp(ver, updURL string) *app {
	a := newBaseApp(ver, updURL)
	show := newShowCmd(a)
	root := a.newRootCommand(show)
	a.configureRoot(root)

	root.AddCommand(
		a.newCacheCommand(),
		show.showCommand(),
		show.checkCommand(),
		show.docCommand(),
		newComponentCmd(a).command(),
		newRunCmd(a).runCommand(),
		newRunCmd(a).execCommand(),
		newRunCmd(a).whichCommand(),
		newRunCmd(a).envsetupCommand(),
		newInitCmd(a).command(),
		a.newPinCommand(),
		a.newDoctorCommand(),
		newInstallCmd(a).command(),
		newUninstallCmd(a).command("uninstall <toolchain>...", i18n.T("UninstallCmdShort", nil)),
		newUpdateCmd(a).command(),
		a.newToolchainCommand(show),
		a.newTargetCommand(),
		a.newSetCommand(),
		a.newDefaultCommand(),
		a.newOverrideCommand(),
		a.newSelfCommand(),
	)
	configureCobraHelp(root)
	configureCommandContracts(root)
	return a
}

// Execute runs a fresh command tree against os.Args[1:] and renders its error once.
func Execute(ver, updURL string) error {
	return newApp(ver, updURL).execute(os.Args[1:])
}

func (a *app) newRootCommand(show *showCmd) *cobra.Command {
	root := &cobra.Command{
		Use:           "cjv",
		Short:         i18n.T("RootCmdShort", nil),
		Long:          i18n.T("RootCmdLong", nil),
		Version:       a.version,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE:          show.runShowDefault,
	}
	root.SetVersionTemplate(color.CyanString("cjv {{.Version}}") + "\n")
	return root
}

func configureCommandContracts(root *cobra.Command) {
	// Commands with positional arguments declare their own validator. All other
	// runnable commands reject stray tokens before any operation can take place.
	var validate func(*cobra.Command)
	validate = func(cmd *cobra.Command) {
		if cmd.Args == nil && cmd.Runnable() {
			cmd.Args = cobra.NoArgs
		}
		for _, child := range cmd.Commands() {
			validate(child)
		}
	}
	validate(root)
	for _, group := range []struct{ id, key string }{
		{"toolchains", "HelpGroupToolchains"},
		{"project", "HelpGroupProject"},
		{"execute", "HelpGroupExecute"},
		{"inspect", "HelpGroupInspect"},
		{"manage", "HelpGroupManage"},
	} {
		root.AddGroup(&cobra.Group{ID: group.id, Title: i18n.T(group.key, nil)})
	}
	for _, cmd := range root.Commands() {
		switch cmd.Name() {
		case "install", "update", "uninstall", "toolchain", "component", "target":
			cmd.GroupID = "toolchains"
		case "default", "override", "pin":
			cmd.GroupID = "project"
		case "exec", "run", "which", "envsetup":
			cmd.GroupID = "execute"
		case "show", "check", "doctor", "doc", "help":
			cmd.GroupID = "inspect"
		default:
			cmd.GroupID = "manage"
		}
	}
	root.SetHelpCommandGroupID("inspect")
	root.SetCompletionCommandGroupID("manage")
}

func (a *app) configureRoot(root *cobra.Command) {
	a.root = root
	root.PersistentFlags().BoolVar(&a.output.json, "json", false, i18n.T("RootFlagJSON", nil))
	root.PersistentFlags().BoolVarP(&a.quiet, "quiet", "q", false, i18n.T("RootFlagQuiet", nil))
	root.PersistentFlags().BoolVar(&a.verbose, "verbose", false, i18n.T("RootFlagVerbose", nil))
	root.PersistentFlags().BoolVar(&a.offline, "offline", false, i18n.T("RootFlagOffline", nil))
	root.PersistentFlags().StringVar(&a.configFile, "config", "", i18n.T("RootFlagConfig", nil))
	root.PersistentFlags().BoolVar(&a.noAutoInstall, "no-auto-install", false, i18n.T("RootFlagNoAutoInstall", nil))
	root.MarkFlagsMutuallyExclusive("quiet", "verbose")
	root.PersistentPreRunE = func(cmd *cobra.Command, _ []string) error {
		// run/exec parse a global prefix themselves and must finish parsing
		// before applying policies or validating environment overrides.
		if cmd.DisableFlagParsing {
			return nil
		}
		return a.applyInvocation(cmd)
	}
}

func (a *app) applyInvocation(cmd *cobra.Command) error {
	if a.quiet && a.verbose {
		return errors.New(i18n.T("RootConflictingOutputFlags", nil))
	}
	a.output.quiet = a.quiet
	if a.output.isJSON() && cmd.Annotations["cjv.native-output"] == "true" {
		return &cjverr.UnsupportedForJSONError{Command: cmd.CommandPath()}
	}
	if os.Getenv(config.EnvLog) == "" && a.verbose {
		slog.SetDefault(slog.New(slog.NewTextHandler(cmd.ErrOrStderr(), &slog.HandlerOptions{Level: slog.LevelDebug})))
	}
	if a.configFile != "" {
		path, err := filepath.Abs(a.configFile)
		if err != nil {
			return err
		}
		if err := a.setEnvironment(config.EnvConfigFile, path); err != nil {
			return err
		}
	} else if flag := a.root.PersistentFlags().Lookup("config"); flag != nil && flag.Changed {
		return errors.New(i18n.T("RootConfigEmpty", nil))
	}
	if a.noAutoInstall {
		if err := a.setEnvironment(config.EnvAutoInstall, "0"); err != nil {
			return err
		}
	}
	if a.offline {
		if err := a.setEnvironment("CJV_OFFLINE", "1"); err != nil {
			return err
		}
	}
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	ctx = dist.WithOffline(ctx, a.offline)
	cmd.SetContext(resolve.WithProgress(ctx, a.output.progressTo(cmd.ErrOrStderr(), cmd.ErrOrStderr())))
	return nil
}

func (a *app) setEnvironment(key, value string) error {
	if a.environment == nil {
		a.environment = make(map[string]*string)
	}
	if _, saved := a.environment[key]; !saved {
		if old, present := os.LookupEnv(key); present {
			a.environment[key] = &old
		} else {
			a.environment[key] = nil
		}
	}
	return os.Setenv(key, value)
}

func (a *app) restoreEnvironment() {
	for key, value := range a.environment {
		if value == nil {
			_ = os.Unsetenv(key)
		} else {
			_ = os.Setenv(key, *value)
		}
	}
	clear(a.environment)
}

func (a *app) execute(args []string) error {
	previousLogger := slog.Default()
	defer slog.SetDefault(previousLogger)
	defer a.restoreEnvironment()
	for len(args) > 0 {
		if selector, rest, present := toolchain.SplitPlusSelector(args); present {
			if a.selector != "" {
				return a.output.renderErrorTo(a.root.OutOrStdout(), a.root.ErrOrStderr(), errors.New(i18n.T("RootMultipleSelectors", nil)))
			}
			if selector == "" {
				return a.output.renderErrorTo(a.root.OutOrStdout(), a.root.ErrOrStderr(), errors.New(i18n.T("RootEmptySelector", nil)))
			}
			a.selector = selector
			args = rest
			continue
		}
		// Unknown commands fail before Cobra parses flags. Consume only the
		// root prefix; run/exec stop parsing at their own positional boundary.
		consumed, err := a.applyGlobalFlag(args)
		if err != nil {
			return a.output.renderErrorTo(a.root.OutOrStdout(), a.root.ErrOrStderr(), err)
		}
		if consumed == 0 {
			break
		}
		args = args[consumed:]
	}
	a.root.SetArgs(args)
	err := a.root.Execute()
	return a.output.renderErrorTo(a.root.OutOrStdout(), a.root.ErrOrStderr(), err)
}

func (a *app) applyGlobalFlag(args []string) (int, error) {
	if len(args) == 0 {
		return 0, nil
	}
	name, value, hasValue := strings.Cut(args[0], "=")
	if name == "-q" {
		name = "--quiet"
	}
	if name == "--config" {
		count := 1
		if !hasValue {
			if len(args) < 2 {
				return 0, errors.New(i18n.T("RootConfigMissing", nil))
			}
			value, count = args[1], 2
		}
		if strings.TrimSpace(value) == "" {
			return 0, errors.New(i18n.T("RootConfigEmpty", nil))
		}
		a.configFile = value
		return count, a.setGlobalFlag("config", value)
	}
	var target *bool
	switch name {
	case "--json":
		target = &a.output.json
	case "--quiet":
		target = &a.quiet
	case "--verbose":
		target = &a.verbose
	case "--offline":
		target = &a.offline
	case "--no-auto-install":
		target = &a.noAutoInstall
	default:
		return 0, nil
	}
	if !hasValue {
		value = "true"
	}
	enabled, err := strconv.ParseBool(value)
	if err != nil {
		return 0, fmt.Errorf(i18n.T("RootInvalidFlagValue", nil), name, value)
	}
	*target = enabled
	return 1, a.setGlobalFlag(strings.TrimPrefix(name, "--"), value)
}

func (a *app) setGlobalFlag(name, value string) error {
	if a.root.PersistentFlags().Lookup(name) == nil {
		return nil
	}
	return a.root.PersistentFlags().Set(name, value)
}

func (a *app) stripGlobalFlagPrefix(args []string, allowPlusToolchain bool) (selected string, rest []string, err error) {
	for len(args) > 0 {
		arg := args[0]
		if arg == "--" {
			rest = append(rest, args[1:]...)
			return selected, rest, nil
		}
		consumed, ferr := a.applyGlobalFlag(args)
		if ferr != nil {
			return "", nil, ferr
		}
		if consumed > 0 {
			args = args[consumed:]
			continue
		}
		if allowPlusToolchain && selected == "" && strings.HasPrefix(arg, "+") && len(arg) > 1 {
			selected = arg[1:]
			args = args[1:]
			continue
		}
		rest = append(rest, args...)
		return selected, rest, nil
	}
	return selected, rest, nil
}

func (a *app) progress() progress.Sink {
	return a.output.progressTo(a.root.OutOrStdout(), a.root.ErrOrStderr())
}

func (a *app) lifecycleOptions() lifecycle.Options {
	return lifecycle.Options{
		Progress:      a.progress(),
		ConfigurePath: true,
	}
}

func (a *app) toolchain(flag string) string {
	if flag != "" {
		return flag
	}
	return a.selector
}

func (a *app) selectedToolchain(flag string) (string, error) {
	if err := toolchain.RecoverHome(); err != nil {
		return "", err
	}
	if name := a.toolchain(flag); name != "" {
		return name, nil
	}
	_, name, _, err := toolchain.ResolveActiveToolchain()
	if name != "" {
		return name, nil
	}
	return "", err
}

type installedToolchain struct {
	Dir      string
	Identity string
	Release  toolchain.ToolchainName
}

func resolveToolchainArg(flagValue string) (*installedToolchain, error) {
	if err := toolchain.RecoverHome(); err != nil {
		return nil, err
	}
	var dir string
	var err error
	if flagValue != "" {
		parsed, err := toolchain.ParseToolchainName(flagValue)
		if err != nil {
			return nil, err
		}
		dir, err = toolchain.FindInstalled(parsed)
		if err != nil {
			return nil, err
		}
	} else {
		dir, _, _, err = toolchain.ResolveActiveToolchain()
		if err != nil {
			return nil, err
		}
	}
	release, err := toolchain.InstalledRelease(dir)
	if err != nil {
		return nil, err
	}
	return &installedToolchain{Dir: dir, Identity: filepath.Base(dir), Release: release}, nil
}

func extractPlusToolchain(args []string) (string, []string) {
	if tc, rest, present := toolchain.SplitPlusSelector(args); present && tc != "" {
		return tc, rest
	}
	return "", args
}

func stdinIsTerminal() bool {
	fd := os.Stdin.Fd()
	return isatty.IsTerminal(fd) || isatty.IsCygwinTerminal(fd)
}

func cmdOut(cmd *cobra.Command) io.Writer {
	if cmd == nil {
		return os.Stdout
	}
	return cmd.OutOrStdout()
}
