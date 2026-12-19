package cli

import (
	"errors"
	"strings"

	"charm.land/huh/v2"
	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/i18n"
	"github.com/Zxilly/cjv/internal/lifecycle"
	"github.com/fatih/color"
	"github.com/spf13/cobra"
)

type installResult struct {
	Toolchain   string   `json:"toolchain"`
	Targets     []string `json:"targets"`
	Components  []string `json:"components"`
	Forced      bool     `json:"forced"`
	Reinstalled bool     `json:"reinstalled,omitempty"`
}

type installBatchResult struct {
	Installations []installResult `json:"installations"`
}

type installCmd struct {
	app            *app
	force          bool
	targets        []string
	components     []string
	noUpdate       bool
	allowDowngrade bool
	reinstall      bool
}

func newInstallCmd(a *app) *installCmd {
	return &installCmd{app: a}
}

func (c *installCmd) lifecycleOptions() lifecycle.Options {
	opts := c.app.lifecycleOptions()
	opts.AllowMissing = c.force
	opts.AllowDowngrade = c.allowDowngrade
	return opts
}

func (c *installCmd) run(cmd *cobra.Command, args []string) error {
	checkSudoSafety()
	if len(args) == 0 {
		name, err := c.app.selectedToolchain("")
		if err != nil {
			return err
		}
		args = []string{name}
	}
	var errs []error
	var results []installResult
	for _, input := range args {
		err := lifecycle.Install(cmd.Context(), lifecycle.InstallRequest{
			Toolchain:  input,
			Targets:    c.targets,
			Components: c.components,
			NoUpdate:   !c.reinstall,
			Reinstall:  c.reinstall,
		}, c.lifecycleOptions())
		if err != nil {
			errs = append(errs, err)
		} else {
			results = append(results, installResult{
				Toolchain:   input,
				Targets:     c.targets,
				Components:  c.components,
				Forced:      c.force,
				Reinstalled: c.reinstall,
			})
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	if len(args) > 1 {
		return c.app.output.renderJSON(cmdOut(cmd), installBatchResult{Installations: results})
	}
	return c.app.output.renderJSON(cmdOut(cmd), installResult{
		Toolchain:   args[0],
		Targets:     c.targets,
		Components:  c.components,
		Forced:      c.force,
		Reinstalled: c.reinstall,
	})
}

func (c *installCmd) command() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "install [toolchain]...",
		Short: i18n.T("InstallCmdShort", nil),
		Long:  i18n.T("InstallCmdLong", nil),
		Args:  cobra.ArbitraryArgs,
		RunE:  c.run,
	}
	cmd.Flags().BoolVar(&c.force, "allow-missing", false, i18n.T("AllowMissingFlag", nil))
	cmd.Flags().BoolVar(&c.force, "force", false, i18n.T("AllowMissingFlag", nil))
	_ = cmd.Flags().MarkDeprecated("force", i18n.T("LegacyAllowMissingFlag", nil))
	cmd.MarkFlagsMutuallyExclusive("force", "allow-missing")
	cmd.Flags().StringSliceVarP(&c.targets, "target", "t", nil, i18n.T("InstallFlagTarget", nil))
	cmd.Flags().StringSliceVarP(&c.components, "component", "c", nil, i18n.T("InstallFlagComponent", nil))
	cmd.Flags().BoolVar(&c.noUpdate, "no-update", false, i18n.T("InstallFlagNoUpdate", nil))
	_ = cmd.Flags().MarkDeprecated("no-update", i18n.T("LegacyNoUpdateFlag", nil))
	cmd.Flags().BoolVar(&c.reinstall, "reinstall", false, i18n.T("InstallFlagReinstall", nil))
	cmd.Flags().BoolVar(&c.allowDowngrade, "allow-downgrade", false, i18n.T("InstallFlagAllowDowngrade", nil))
	cmd.MarkFlagsMutuallyExclusive("reinstall", "no-update")
	return cmd
}

type uninstallCmd struct {
	app *app
	yes bool
}

func newUninstallCmd(a *app) *uninstallCmd {
	return &uninstallCmd{app: a}
}

func (c *uninstallCmd) run(cmd *cobra.Command, args []string) error {
	var errs []error
	var removed []uninstallResult
	for _, name := range args {
		result, err := c.runOne(name)
		if err != nil {
			errs = append(errs, err)
		} else if result != nil {
			removed = append(removed, *result)
		}
	}
	if len(args) == 1 && len(removed) == 1 {
		return c.app.output.renderOutcome(cmdOut(cmd), removed[0], errors.Join(errs...))
	}
	return c.app.output.renderOutcome(cmdOut(cmd), uninstallBatchResult{Removed: removed}, errors.Join(errs...))
}

func (c *uninstallCmd) runOne(name string) (*uninstallResult, error) {
	if err := lifecycle.PrepareToolchainRemoval(name); err != nil {
		return nil, err
	}
	if !c.yes && c.app.output.isJSON() {
		return nil, &cjverr.UnsupportedForJSONError{Command: "uninstall (without --yes)"}
	}
	if !c.yes && !stdinIsTerminal() {
		return nil, errors.New(i18n.T("UninstallRequiresYes", nil))
	}
	if !c.yes {
		confirm := false
		if err := huh.NewConfirm().
			Title(i18n.T("ToolchainUninstallConfirm", i18n.MsgData{"Name": name})).
			Value(&confirm).
			Run(); err != nil {
			return nil, err
		}
		if !confirm {
			return nil, nil
		}
	}
	if err := lifecycle.RemoveToolchain(name); err != nil {
		return nil, err
	}
	return &uninstallResult{Name: name}, nil
}

type uninstallBatchResult struct {
	Removed []uninstallResult `json:"removed"`
}

func (r uninstallBatchResult) Text() string {
	var b strings.Builder
	for _, result := range r.Removed {
		b.WriteString(result.Text())
		b.WriteByte('\n')
	}
	return b.String()
}

type uninstallResult struct {
	Name string `json:"name"`
}

func (r uninstallResult) Text() string {
	return color.GreenString(i18n.T("ToolchainUninstalled", i18n.MsgData{"Name": r.Name}))
}

func (c *uninstallCmd) command(use, short string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   use,
		Short: short,
		Args:  cobra.MinimumNArgs(1),
		RunE:  c.run,
	}
	cmd.Flags().BoolVarP(&c.yes, "yes", "y", false, i18n.T("FlagSkipConfirm", nil))
	return cmd
}
