package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/i18n"
	"github.com/Zxilly/cjv/internal/lifecycle"
	sdktarget "github.com/Zxilly/cjv/internal/target"
	"github.com/Zxilly/cjv/internal/toolchain"
	"github.com/fatih/color"
	"github.com/spf13/cobra"
)

func isURLPath(s string) bool {
	l := strings.ToLower(s)
	return strings.HasPrefix(l, "http://") || strings.HasPrefix(l, "https://")
}

type toolchainLinkResult struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

func (r toolchainLinkResult) Text() string {
	return color.GreenString(i18n.T("ToolchainLinked", i18n.MsgData{
		"Name": r.Name,
		"Path": r.Path,
	}))
}

type linkCmd struct {
	app        *app
	sha256     string
	force      bool
	noStdx     bool
	importOnly bool
}

func (c *linkCmd) renderMaterialized(cmd *cobra.Command, name string) error {
	tcDir, err := config.ToolchainsDir()
	if err != nil {
		return err
	}
	return c.app.output.renderJSON(cmdOut(cmd), toolchainLinkResult{Name: name, Path: filepath.Join(tcDir, name)})
}

func (c *linkCmd) run(cmd *cobra.Command, args []string) error {
	name := args[0]
	targetPath := args[1]

	parsed, err := toolchain.ParseToolchainName(name)
	if err != nil {
		return err
	}
	if !parsed.IsCustom() {
		return errors.New(i18n.T("LinkReservedName", i18n.MsgData{"Name": name}))
	}

	name = parsed.String()

	if isURLPath(targetPath) {
		c.noteLegacyImport(cmd)
		if err := lifecycle.InstallToolchainFromURL(cmd.Context(), name, targetPath, c.sha256, c.force, c.noStdx, c.app.lifecycleOptions()); err != nil {
			return err
		}
		return c.renderMaterialized(cmd, name)
	}

	absPath, err := filepath.Abs(targetPath)
	if err != nil {
		return fmt.Errorf("%s: %w", i18n.T("LinkInvalidPath", nil), err)
	}
	info, err := os.Stat(absPath)
	if err != nil {
		return errors.New(i18n.T("LinkPathNotExist", i18n.MsgData{"Path": absPath}))
	}

	if !info.IsDir() {
		c.noteLegacyImport(cmd)
		if err := lifecycle.InstallToolchainFromZip(cmd.Context(), name, absPath, c.sha256, c.force, c.noStdx, c.app.lifecycleOptions()); err != nil {
			return err
		}
		return c.renderMaterialized(cmd, name)
	}
	if c.importOnly {
		return errors.New(i18n.T("ToolchainImportUseArchive", nil))
	}

	for _, f := range []string{"sha256", "force", "no-stdx"} {
		if cmd.Flags().Changed(f) {
			return errors.New(i18n.T("LinkFlagURLOnly", i18n.MsgData{"Flag": f}))
		}
	}

	if err := lifecycle.LinkToolchainDir(cmd.Context(), name, absPath); err != nil {
		return err
	}
	return c.app.output.renderTo(cmdOut(cmd), toolchainLinkResult{Name: name, Path: absPath})
}

func (c *linkCmd) noteLegacyImport(cmd *cobra.Command) {
	if !c.importOnly {
		c.app.output.note(cmd.ErrOrStderr(), i18n.T("LegacyLinkImport", nil))
	}
}

func (c *linkCmd) importCommand() *cobra.Command {
	c.importOnly = true
	cmd := &cobra.Command{
		Use:   "import <name> <archive|url>",
		Short: i18n.T("ToolchainImportShort", nil),
		Args:  cobra.ExactArgs(2),
		RunE:  c.run,
	}
	cmd.Flags().StringVar(&c.sha256, "sha256", "", i18n.T("LinkFlagSHA256", nil))
	cmd.Flags().BoolVar(&c.force, "replace", false, i18n.T("ImportFlagReplace", nil))
	cmd.Flags().BoolVar(&c.noStdx, "no-stdx", false, i18n.T("LinkFlagNoStdx", nil))
	return cmd
}

func (c *linkCmd) command() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "link <name> <path>",
		Short: i18n.T("ToolchainLinkDirectoryShort", nil),
		Args:  cobra.ExactArgs(2),
		RunE:  c.run,
	}
	cmd.Flags().StringVar(&c.sha256, "sha256", "", i18n.T("LinkFlagSHA256", nil))
	cmd.Flags().BoolVar(&c.force, "force", false, i18n.T("LinkFlagForce", nil))
	cmd.Flags().BoolVar(&c.noStdx, "no-stdx", false, i18n.T("LinkFlagNoStdx", nil))
	for _, name := range []string{"sha256", "force", "no-stdx"} {
		_ = cmd.Flags().MarkDeprecated(name, i18n.T("LegacyImportFlag", nil))
	}
	return cmd
}

func (a *app) newToolchainCommand(show *showCmd) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "toolchain",
		Short: i18n.T("ToolchainCmdShort", nil),
	}
	list := &cobra.Command{
		Use:   "list",
		Short: i18n.T("ToolchainListShort", nil),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return show.runShowInstalled(cmd)
		},
	}
	legacyUninstall := newUninstallCmd(a).command("uninstall <name>...", i18n.T("ToolchainUninstallShort", nil))
	legacyUninstall.Hidden = true
	cmd.AddCommand(
		list,
		(&linkCmd{app: a}).command(),
		(&linkCmd{app: a}).importCommand(),
		legacyUninstall,
		(&listRemoteCmd{app: a}).command(),
		a.historyCommand(),
		a.rollbackCommand(),
	)
	return cmd
}

type historyListResult struct {
	SchemaVersion int `json:"schema_version"`
	lifecycle.HistoryReport
}

func (r historyListResult) Text() string {
	if len(r.Snapshots) == 0 && len(r.Invalid) == 0 {
		return i18n.T("HistoryEmpty", nil)
	}
	var lines []string
	for _, snapshot := range r.Snapshots {
		lines = append(lines, fmt.Sprintf(i18n.T("HistorySnapshot", nil), snapshot.Toolchain, snapshot.ID, snapshot.Members[0].Release, len(snapshot.Members)))
	}
	for _, invalid := range r.Invalid {
		lines = append(lines, fmt.Sprintf(i18n.T("HistoryInvalid", nil), invalid.Toolchain, invalid.ID, invalid.Error))
	}
	if len(r.Invalid) > 0 {
		lines = append(lines, i18n.T("HistoryPruneHint", nil))
	}
	return strings.Join(lines, "\n")
}

type historyPruneResult struct {
	SchemaVersion int `json:"schema_version"`
	Removed       int `json:"removed"`
	Keep          int `json:"keep"`
}

func (r historyPruneResult) Text() string {
	return fmt.Sprintf(i18n.T("HistoryPruned", nil), r.Removed, r.Keep)
}

type historyRollbackResult struct{ lifecycle.RollbackResult }

func (r historyRollbackResult) Text() string {
	return fmt.Sprintf(i18n.T("HistoryRestored", nil), r.Toolchain, r.Snapshot, len(r.Members))
}

func (a *app) historyCommand() *cobra.Command {
	runList := func(cmd *cobra.Command, args []string) error {
		name := a.selector
		if len(args) > 0 {
			name = args[0]
		}
		report, err := lifecycle.InspectHistory(cmd.Context(), name)
		if err != nil {
			return err
		}
		return a.output.renderTo(cmdOut(cmd), historyListResult{SchemaVersion: 1, HistoryReport: report})
	}
	cmd := &cobra.Command{Use: "history [toolchain]", Short: i18n.T("HistoryListShort", nil), Args: cobra.MaximumNArgs(1), RunE: runList}
	cmd.AddCommand(&cobra.Command{Use: "list [toolchain]", Short: i18n.T("HistoryListShort", nil), Args: cobra.MaximumNArgs(1), RunE: runList})
	keep := lifecycle.DefaultHistoryRetention
	prune := &cobra.Command{Use: "prune [toolchain]", Short: i18n.T("HistoryPruneShort", nil), Args: cobra.MaximumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		name := a.selector
		if len(args) > 0 {
			name = args[0]
		}
		removed, err := lifecycle.PruneHistory(cmd.Context(), name, keep)
		if err != nil {
			return err
		}
		return a.output.renderTo(cmdOut(cmd), historyPruneResult{SchemaVersion: 1, Removed: removed, Keep: keep})
	}}
	prune.Flags().IntVar(&keep, "keep", lifecycle.DefaultHistoryRetention, i18n.T("HistoryFlagKeep", nil))
	cmd.AddCommand(prune)
	return cmd
}

func (a *app) rollbackCommand() *cobra.Command {
	return &cobra.Command{Use: "rollback <toolchain> [snapshot]", Short: i18n.T("RollbackCmdShort", nil), Args: cobra.RangeArgs(1, 2), RunE: func(cmd *cobra.Command, args []string) error {
		id := ""
		if len(args) > 1 {
			id = args[1]
		}
		result, err := lifecycle.RollbackHistory(cmd.Context(), args[0], id, a.lifecycleOptions())
		if err != nil {
			return err
		}
		return a.output.renderTo(cmdOut(cmd), historyRollbackResult{result})
	}}
}

type targetEntry struct {
	Name      string `json:"name"`
	Installed bool   `json:"installed"`
}

type targetListResult struct {
	Toolchain string        `json:"toolchain"`
	Targets   []targetEntry `json:"targets"`
}

func (r targetListResult) Text() string {
	var b strings.Builder
	for _, target := range r.Targets {
		label := ""
		if target.Installed {
			label = i18n.T("TargetInstalledLabel", nil)
		}
		fmt.Fprintf(&b, "%s%s\n", target.Name, label)
	}
	return b.String()
}

func (a *app) newTargetCommand() *cobra.Command {
	var selected string
	var installedOnly bool
	command := &cobra.Command{Use: "target", Short: i18n.T("TargetCmdShort", nil), Args: cobra.NoArgs}
	command.PersistentFlags().StringVar(&selected, "toolchain", "", i18n.T("TargetFlagToolchain", nil))
	resolveHost := func() (toolchain.HostTargets, error) {
		input, err := a.selectedToolchain(selected)
		if err != nil {
			return toolchain.HostTargets{}, err
		}
		dir, _, identity, err := toolchain.FindActiveDir(input)
		if err != nil {
			return toolchain.HostTargets{}, err
		}
		if identity.IsCustom() {
			return toolchain.HostTargets{}, fmt.Errorf(i18n.T("TargetCustomUnavailable", nil), input)
		}
		return toolchain.ReadHostTargets(dir)
	}
	list := &cobra.Command{Use: "list", Short: i18n.T("TargetListShort", nil), Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		host, err := resolveHost()
		if err != nil {
			return err
		}
		installed, err := host.Installed()
		if err != nil {
			return err
		}
		found := map[string]bool{}
		for _, name := range installed {
			found[name] = true
		}
		if !installedOnly {
			d, err := lifecycle.OpenDistribution(a.lifecycleOptions())
			if err != nil {
				return err
			}
			names, err := d.Source.AvailableTargets(cmd.Context(), host.Release.Channel, host.Release.Version, host.Tuple)
			if err != nil {
				return err
			}
			for _, name := range names {
				if _, ok := found[name]; !ok {
					found[name] = false
				}
			}
		}
		result := targetListResult{Toolchain: filepath.Base(host.Dir), Targets: []targetEntry{}}
		var names []string
		for name := range found {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			result.Targets = append(result.Targets, targetEntry{Name: name, Installed: found[name]})
		}
		return a.output.renderTo(cmdOut(cmd), result)
	}}
	list.Flags().BoolVar(&installedOnly, "installed", false, i18n.T("TargetFlagInstalled", nil))
	add := &cobra.Command{Use: "add <target>...", Short: i18n.T("TargetAddShort", nil), Args: cobra.MinimumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		host, err := resolveHost()
		if err != nil {
			return err
		}
		if err := lifecycle.Install(cmd.Context(), lifecycle.InstallRequest{Toolchain: filepath.Base(host.Dir), Targets: args, NoUpdate: true}, a.lifecycleOptions()); err != nil {
			return err
		}
		return a.output.renderJSON(cmdOut(cmd), installResult{Toolchain: filepath.Base(host.Dir), Targets: args})
	}}
	remove := &cobra.Command{Use: "remove <target>...", Aliases: []string{"uninstall"}, Short: i18n.T("TargetRemoveShort", nil), Args: cobra.MinimumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		host, err := resolveHost()
		if err != nil {
			return err
		}
		targets, err := sdktarget.NormalizeList(args)
		if err != nil {
			return err
		}
		var errs []error
		var removed []uninstallResult
		for _, target := range targets {
			name, err := host.TargetName(target)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if err := lifecycle.RemoveToolchain(name.String()); err != nil {
				errs = append(errs, err)
				continue
			}
			removed = append(removed, uninstallResult{Name: name.String()})
		}
		return a.output.renderOutcome(cmdOut(cmd), uninstallBatchResult{Removed: removed}, errors.Join(errs...))
	}}
	command.AddCommand(list, add, remove)
	return command
}
