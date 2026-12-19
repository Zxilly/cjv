package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"charm.land/huh/v2"
	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/component"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/dist"
	"github.com/Zxilly/cjv/internal/i18n"
	"github.com/Zxilly/cjv/internal/lifecycle"
	"github.com/Zxilly/cjv/internal/sdktools"
	"github.com/Zxilly/cjv/internal/selfupdate"
	"github.com/Zxilly/cjv/internal/toolchain"
	"github.com/charmbracelet/x/ansi"
	"github.com/fatih/color"
	"github.com/mattn/go-isatty"
	"github.com/spf13/cobra"
)

const (
	menuProceed   = "proceed"
	menuCustomize = "customize"
	menuCancel    = "cancel"
)

// initAvailableChannels discovers native host builds from the configured
// manifests (including split nightly.json and cjcj.json) in canonical order
// (lts, sts, nightly, cjcj). Cross SDKs do not make a channel host-compatible.
func initAvailableChannels(ctx context.Context, source *dist.Source, tuple string, stopAtFirst bool) ([]string, error) {
	var channels []string
	var failures []error
	for _, channel := range toolchain.AllChannels() {
		_, err := source.LatestAvailableVersion(ctx, channel, tuple)
		if err == nil {
			channels = append(channels, channel.String())
			if stopAtFirst {
				break
			}
			continue
		}
		var unavailable *cjverr.VersionNotAvailableError
		if errors.As(err, &unavailable) || errors.Is(err, dist.ErrManifestChannelMissing) {
			continue
		}
		failures = append(failures, fmt.Errorf("%s: %w", channel, err))
		if ctx.Err() != nil {
			break
		}
	}
	return channels, errors.Join(failures...)
}

func initPreferredToolchain(channels []string) string {
	if len(channels) > 0 {
		return channels[0]
	}
	return "none"
}

func initToolchainOptions(opts *initCustomizeOptions) []huh.Option[string] {
	options := make([]huh.Option[string], 0, len(opts.channels)+2)
	for _, channel := range opts.channels {
		options = append(options, huh.NewOption(channel, channel))
	}
	// Preserve an explicitly requested concrete version or custom toolchain in the form.
	if opts.toolchain != "none" && !slices.Contains(opts.channels, opts.toolchain) {
		switch opts.toolchain {
		case "auto", "lts", "sts", "nightly", "cjcj":
			opts.toolchain = initPreferredToolchain(opts.channels)
		default:
			options = append(options, huh.NewOption(opts.toolchain, opts.toolchain))
		}
	}
	return append(options, huh.NewOption(i18n.T("InitToolchainNone", nil), "none"))
}

type initConsole struct {
	out io.Writer
	err io.Writer
}

func newInitConsole(cmd *cobra.Command) initConsole {
	return initConsole{out: cmd.OutOrStdout(), err: cmd.ErrOrStderr()}
}

func (c initConsole) println(a ...any) {
	_, _ = fmt.Fprintln(c.out, a...)
}

func (c initConsole) printf(format string, a ...any) {
	_, _ = fmt.Fprintf(c.out, format, a...)
}

func (c initConsole) paragraph(text string) {
	_, _ = io.WriteString(c.out, renderInitText(text, writerIsTerminal(c.out)))
}

func renderInitText(text string, terminal bool) string {
	codeStyle := color.New(color.FgCyan)
	if !terminal {
		codeStyle.DisableColor()
	}
	var rendered strings.Builder
	for {
		prefix, rest, found := strings.Cut(text, "`")
		rendered.WriteString(prefix)
		if !found {
			break
		}
		code, suffix, closed := strings.Cut(rest, "`")
		if !closed {
			rendered.WriteByte('`')
			rendered.WriteString(rest)
			break
		}
		rendered.WriteString(codeStyle.Sprint(code))
		text = suffix
	}
	wrapped := ansi.Wrap(rendered.String(), 96, "")
	return "\n  " + strings.ReplaceAll(wrapped, "\n", "\n  ") + "\n\n"
}

func writerIsTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fd := f.Fd()
	return isatty.IsTerminal(fd) || isatty.IsCygwinTerminal(fd)
}

func yesNoStr(b bool) string {
	if b {
		return i18n.T("Yes", nil)
	}
	return i18n.T("No", nil)
}

func initComponentsStr(values []string) string {
	components, err := component.NormalizeList(values)
	if err != nil {
		return strings.Join(values, ", ")
	}
	if len(components) == 0 {
		return i18n.T("InitComponentsNone", nil)
	}
	parts := make([]string, 0, len(components))
	for _, c := range components {
		parts = append(parts, string(c))
	}
	return strings.Join(parts, ", ")
}

func initComponentOptionsForToolchain(tc string) []huh.Option[string] {
	if tc == "none" {
		return nil
	}
	var ch toolchain.Channel
	if parsed, err := toolchain.ParseToolchainName(tc); err == nil {
		if parsed.IsCustom() {
			return nil
		}
		ch = parsed.Channel
	}
	known := component.KnownComponents()
	options := make([]huh.Option[string], 0, len(known))
	for _, c := range known {
		if ch != toolchain.UnknownChannel {
			if spec, err := component.SpecFor(c); err == nil && !spec.SupportsChannel(ch) {
				continue
			}
		}
		name := string(c)
		options = append(options, huh.NewOption(name, name))
	}
	return options
}

func filterInitComponentsForToolchain(tc string, selected []string) []string {
	if len(selected) == 0 {
		return nil
	}
	allowed := initComponentOptionsForToolchain(tc)
	if len(allowed) == 0 {
		return nil
	}
	var kept []string
	for _, raw := range selected {
		for part := range strings.SplitSeq(raw, ",") {
			part = strings.TrimSpace(part)
			if slices.ContainsFunc(allowed, func(opt huh.Option[string]) bool {
				return opt.Value == part
			}) {
				kept = append(kept, part)
			}
		}
	}
	return kept
}

func validateInitComponents(selectedTC string, rawComponents []string) error {
	if selectedTC == "none" {
		if len(rawComponents) > 0 {
			return errors.New(i18n.T("InitComponentsRequireToolchain", nil))
		}
		return nil
	}
	if len(rawComponents) == 0 {
		return nil
	}
	parsedComponents, err := component.NormalizeList(rawComponents)
	if err != nil {
		return err
	}
	if len(parsedComponents) == 0 {
		return nil
	}
	tcName, err := toolchain.ParseToolchainName(selectedTC)
	if err != nil {
		return err
	}
	if tcName.IsCustom() {
		return &cjverr.ComponentRequiresHostError{Component: string(parsedComponents[0])}
	}
	if tcName.Channel != toolchain.UnknownChannel {
		for _, compName := range parsedComponents {
			spec, err := component.SpecFor(compName)
			if err != nil {
				return err
			}
			if !spec.SupportsChannel(tcName.Channel) {
				return &cjverr.ComponentNotAvailableForChannelError{
					Component: string(spec.Name),
					Channel:   tcName.Channel.String(),
				}
			}
		}
	}
	return nil
}

func normalizeInitHomePath(input string) (string, error) {
	path := strings.TrimSpace(input)
	if path == "" {
		return "", errors.New(i18n.T("InitHomePathEmpty", nil))
	}
	if strings.ContainsRune(path, 0) {
		return "", errors.New(i18n.T("InitHomePathInvalid", i18n.MsgData{"Path": path}))
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", i18n.T("InitHomePathInvalid", i18n.MsgData{"Path": path}), err)
	}
	abs = filepath.Clean(abs)
	if info, err := os.Stat(abs); err == nil {
		if !info.IsDir() {
			return "", errors.New(i18n.T("InitHomePathNotDir", i18n.MsgData{"Path": abs}))
		}
		return abs, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("%s: %w", i18n.T("InitHomePathInvalid", i18n.MsgData{"Path": abs}), err)
	}
	return abs, nil
}

func ensureInitHomePath(path string) error {
	if err := os.MkdirAll(path, 0o755); err != nil {
		return errors.New(i18n.T("InitHomePathCreateFailed", i18n.MsgData{
			"Path": path,
			"Err":  err.Error(),
		}))
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("%s: %w", i18n.T("InitHomePathInvalid", i18n.MsgData{"Path": path}), err)
	}
	if !info.IsDir() {
		return errors.New(i18n.T("InitHomePathNotDir", i18n.MsgData{"Path": path}))
	}
	return nil
}

func activateInitHomePath(path string) error {
	if err := ensureInitHomePath(path); err != nil {
		return err
	}
	sf, err := config.DefaultSettingsFile()
	if err != nil {
		return err
	}
	if _, err := sf.Update(config.SettingsUpdate{Home: &path}); err != nil {
		return err
	}
	return os.Setenv(config.EnvHome, path)
}

type initCustomizeOptions struct {
	home       string
	toolchain  string
	components []string
	modifyPath bool
	channels   []string
}

func newInitCustomizeForm(opts *initCustomizeOptions) *huh.Form {
	return huh.NewForm(
		huh.NewGroup(
			huh.NewInput().
				Title(i18n.T("InitInstallPathQuestion", nil)).
				Description(i18n.T("InitInstallPathDescription", nil)).
				Value(&opts.home).
				Validate(func(value string) error {
					_, err := normalizeInitHomePath(value)
					return err
				}),
		),
		huh.NewGroup(
			huh.NewSelect[string]().
				Title(i18n.T("InitToolchainQuestion", nil)).
				Options(initToolchainOptions(opts)...).
				Value(&opts.toolchain),
		),
		huh.NewGroup(
			huh.NewMultiSelect[string]().
				Title(i18n.T("InitComponentsQuestion", nil)).
				OptionsFunc(func() []huh.Option[string] {
					return initComponentOptionsForToolchain(opts.toolchain)
				}, &opts.toolchain).
				Value(&opts.components),
		).WithHideFunc(func() bool {
			opts.components = filterInitComponentsForToolchain(opts.toolchain, opts.components)
			return len(initComponentOptionsForToolchain(opts.toolchain)) == 0
		}),
		huh.NewGroup(
			huh.NewConfirm().
				Title(i18n.T("InitModifyPathQuestion", nil)).
				Value(&opts.modifyPath),
		),
	)
}

func runInitCustomizePrompt(opts *initCustomizeOptions) error {
	if err := newInitCustomizeForm(opts).Run(); err != nil {
		return err
	}
	normalizedHome, err := normalizeInitHomePath(opts.home)
	if err != nil {
		return err
	}
	opts.home = normalizedHome
	opts.components = filterInitComponentsForToolchain(opts.toolchain, opts.components)
	return nil
}

type initCmd struct {
	app              *app
	yes              bool
	defaultToolchain string
	components       []string
	noModifyPath     bool
}

func newInitCmd(a *app) *initCmd {
	return &initCmd{app: a}
}

func (c *initCmd) command() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "init",
		Short: i18n.T("InitCmdShort", nil),
		Long:  i18n.T("InitCmdLong", nil),
		RunE:  c.run,
	}
	cmd.Flags().BoolVarP(&c.yes, "yes", "y", false, i18n.T("FlagSkipConfirm", nil))
	cmd.Flags().StringVar(&c.defaultToolchain, "default-toolchain", "auto", i18n.T("InitFlagDefaultToolchain", nil))
	cmd.Flags().StringSliceVarP(&c.components, "component", "c", nil, i18n.T("InstallFlagComponent", nil))
	cmd.Flags().BoolVar(&c.noModifyPath, "no-modify-path", false, i18n.T("InitFlagNoModifyPath", nil))
	return cmd
}

func (c *initCmd) run(cmd *cobra.Command, _ []string) error {
	if c.app.output.isJSON() {
		return &cjverr.UnsupportedForJSONError{Command: "init"}
	}
	checkSudoSafety()
	con := newInitConsole(cmd)
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}

	home, err := config.Home()
	if err != nil {
		return err
	}
	initialHome := home
	binDir, err := config.BinDir()
	if err != nil {
		return err
	}

	selectedTC := c.defaultToolchain
	components := append([]string(nil), c.components...)
	modifyPath := !c.noModifyPath

	con.println()
	_, _ = color.New(color.FgCyan).Fprintln(con.out, i18n.T("InitWelcome", nil))
	con.println()
	con.paragraph(i18n.T("InitDescription", nil))

	con.println(i18n.T("InitDataDir", nil))
	con.println()
	con.printf("    %s\n", home)
	con.println()
	con.paragraph(i18n.T("InitDataDirEnvHint", nil))

	con.paragraph(i18n.T("InitCommandsAvailable", nil))
	con.printf("    %s\n", binDir)
	con.println()

	if !modifyPath {
		con.println(i18n.T("InitPathNeedManual", nil))
	} else if runtime.GOOS == "windows" {
		con.println(i18n.T("InitRegistryPath", nil))
	} else {
		con.println(i18n.T("InitShellConfigs", nil))
		con.println()
		posix, fish := selfupdate.ShellConfigPaths()
		for _, rc := range posix {
			con.printf("    %s\n", rc)
		}
		if fish != "" {
			con.printf("    %s\n", fish)
		}
	}
	con.println()

	con.paragraph(i18n.T("InitUninstallHint", nil))

	interactive := !c.yes && stdinIsTerminal()
	if !c.yes && !interactive {
		con.println()
		con.println(i18n.T("InitNonInteractive", nil))
	}

	var channels []string
	if interactive || selectedTC == "auto" {
		d, err := lifecycle.OpenDistribution(c.app.lifecycleOptions())
		if err != nil {
			return err
		}
		stopAtFirst := !interactive && selectedTC == "auto"
		channels, err = initAvailableChannels(ctx, d.Source, d.HostTuple, stopAtFirst)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if selectedTC == "auto" && len(channels) == 0 {
			message := i18n.T("InitNoAvailableChannel", i18n.MsgData{"Target": d.HostTuple})
			if err != nil {
				return fmt.Errorf("%s: %w", message, err)
			}
			return errors.New(message)
		}
		if err != nil {
			_, _ = fmt.Fprintln(con.err, i18n.T("InitChannelCheckFailed", i18n.MsgData{"Err": err.Error()}))
		}
		if selectedTC == "auto" {
			selectedTC = initPreferredToolchain(channels)
		}
	}

	if interactive {
		customized := false
	menuLoop:
		for {
			con.println()
			con.println(i18n.T("InitCurrentOptions", nil))
			con.println()
			con.printf("   %s %s\n", i18n.T("InitOptInstallPath", nil), home)
			con.printf("   %s %s\n", i18n.T("InitOptToolchain", nil), selectedTC)
			con.printf("   %s %s\n", i18n.T("InitOptComponents", nil), initComponentsStr(components))
			con.printf("   %s %s\n", i18n.T("InitOptModifyPath", nil), yesNoStr(modifyPath))
			con.println()

			proceedLabel := i18n.T("InitProceedStandard", nil)
			if customized {
				proceedLabel = i18n.T("InitProceedSelected", nil)
			}

			var choice string
			if err := huh.NewSelect[string]().
				Options(
					huh.NewOption(proceedLabel, menuProceed),
					huh.NewOption(i18n.T("InitCustomize", nil), menuCustomize),
					huh.NewOption(i18n.T("InitCancelInstall", nil), menuCancel),
				).
				Value(&choice).
				Run(); err != nil {
				return err
			}

			switch choice {
			case menuCancel:
				return nil
			case menuProceed:
				break menuLoop
			case menuCustomize:
				customized = true

				opts := initCustomizeOptions{
					home:       home,
					toolchain:  selectedTC,
					components: components,
					modifyPath: modifyPath,
					channels:   channels,
				}
				if err := runInitCustomizePrompt(&opts); err != nil {
					return err
				}
				home = opts.home
				binDir = filepath.Join(home, "bin")
				selectedTC = opts.toolchain
				components = opts.components
				modifyPath = opts.modifyPath
			}
		}
	}

	if err := validateInitComponents(selectedTC, components); err != nil {
		return err
	}

	managedPath := filepath.Join(binDir, sdktools.CjvBinaryName())
	if _, err := os.Stat(managedPath); err == nil {
		con.println(i18n.T("InitAlreadyInstalled", i18n.MsgData{"Path": managedPath}))

		if interactive {
			confirm := false
			if err := huh.NewConfirm().
				Title(i18n.T("InitReinstallConfirm", nil)).
				Value(&confirm).
				Run(); err != nil {
				return err
			}
			if !confirm {
				return nil
			}
		}
	}

	return c.install(ctx, con, initialHome, initCustomizeOptions{
		home:       home,
		toolchain:  selectedTC,
		components: components,
		modifyPath: modifyPath,
	})
}

func (c *initCmd) install(ctx context.Context, con initConsole, initialHome string, opts initCustomizeOptions) (retErr error) {
	home := opts.home
	binDir := filepath.Join(home, "bin")
	if home != initialHome {
		previousHome, hadHome := os.LookupEnv(config.EnvHome)
		defer func() {
			var err error
			if hadHome {
				err = os.Setenv(config.EnvHome, previousHome)
			} else {
				err = os.Unsetenv(config.EnvHome)
			}
			if err != nil {
				retErr = errors.Join(retErr, fmt.Errorf("restore %s after init: %w", config.EnvHome, err))
			}
		}()
		if err := activateInitHomePath(home); err != nil {
			return err
		}
		var err error
		home, err = config.Home()
		if err != nil {
			return err
		}
		binDir, err = config.BinDir()
		if err != nil {
			return err
		}
	}

	if ctx == nil {
		ctx = context.Background()
	}

	if err := config.EnsureDirs(); err != nil {
		return err
	}
	if err := selfupdate.Ensure(ctx, selfupdate.Policy{
		ForceManagedBinary: true,
		EnvScripts:         true,
		ConfigurePath:      opts.modifyPath,
	}); err != nil {
		return err
	}

	if opts.toolchain != "none" {
		installOpts := c.app.lifecycleOptions()
		installOpts.ConfigurePath = false
		if err := lifecycle.Install(ctx, lifecycle.InstallRequest{Toolchain: opts.toolchain, Components: opts.components}, installOpts); err != nil {
			return fmt.Errorf("%s: %w\n\n%s", i18n.T("InitToolchainFailed", i18n.MsgData{"Name": opts.toolchain}), err, initRecoveryHint(opts))
		}
	}

	con.println()
	_, _ = color.New(color.FgGreen).Fprintln(con.out, i18n.T("InitComplete", nil))
	con.println()
	con.paragraph(i18n.T("InitSourceHint", nil))
	con.paragraph(i18n.T("InitSourceHintRun", nil))
	if runtime.GOOS != "windows" {
		envPath := filepath.Join(home, "env")
		con.printf("    source \"%s\"\n", envPath)
	} else {
		ps1Path := filepath.Join(home, "env.ps1")
		batPath := filepath.Join(home, "env.bat")
		con.printf("    PowerShell: . \"%s\"\n", ps1Path)
		con.printf("    CMD:        \"%s\"\n", batPath)
	}
	con.println()

	if opts.toolchain == "none" {
		con.paragraph(i18n.T("InitInstallHint", nil))
		con.println("    cjv install <toolchain>")
		con.println()
	}
	if !opts.modifyPath {
		con.println(i18n.T("InitNoModifyPath", i18n.MsgData{"BinDir": binDir}))
	}

	return nil
}

func initRecoveryHint(opts initCustomizeOptions) string {
	quote := shellQuote
	command := quote(filepath.Join(opts.home, "bin", sdktools.CjvBinaryName()))
	if runtime.GOOS == "windows" {
		command = "& " + command
	}
	retry := command + " install " + quote(opts.toolchain)
	for _, comp := range opts.components {
		retry += " --component " + quote(comp)
	}
	return i18n.T("InitRecoveryHint", i18n.MsgData{
		"Retry": retry,
		"List":  command + " toolchain list-remote",
	})
}
