package cli

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/component"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/i18n"
	"github.com/Zxilly/cjv/internal/lifecycle"
	sdktarget "github.com/Zxilly/cjv/internal/target"
	"github.com/Zxilly/cjv/internal/toolchain"
	"github.com/fatih/color"
	"github.com/spf13/cobra"
)

type componentCmd struct {
	app               *app
	toolchain         string
	target            string
	addForce          bool
	linkForce         bool
	listInstalledOnly bool
	listQuiet         bool
}

func newComponentCmd(a *app) *componentCmd {
	return &componentCmd{app: a}
}

func (c *componentCmd) command() *cobra.Command {
	compCmd := &cobra.Command{
		Use:   "component",
		Short: i18n.T("ComponentSubcmdShort", nil),
		Args:  cobra.NoArgs,
	}
	add := &cobra.Command{
		Use:   "add <name>...",
		Short: i18n.T("ComponentAddShort", nil),
		Args:  cobra.MinimumNArgs(1),
		RunE:  c.runAdd,
	}
	remove := &cobra.Command{
		Use:     "remove <name>...",
		Aliases: []string{"uninstall", "rm", "delete", "del"},
		Short:   i18n.T("ComponentRemoveShort", nil),
		Args:    cobra.MinimumNArgs(1),
		RunE:    c.runRemove,
	}
	list := &cobra.Command{
		Use:   "list",
		Short: i18n.T("ComponentListShort", nil),
		Args:  cobra.NoArgs,
		RunE:  c.runList,
	}
	link := &cobra.Command{
		Use:   "link <name> <path>",
		Short: i18n.T("ComponentLinkShort", nil),
		Args:  cobra.ExactArgs(2),
		RunE:  c.runLink,
	}

	compCmd.PersistentFlags().StringVar(&c.toolchain, "toolchain", "", i18n.T("ComponentFlagToolchain", nil))
	compCmd.PersistentFlags().StringVar(&c.target, "target", "", i18n.T("ComponentFlagTarget", nil))
	add.Flags().BoolVar(&c.addForce, "reinstall", false, i18n.T("ComponentFlagReinstall", nil))
	add.Flags().BoolVar(&c.addForce, "force", false, i18n.T("ComponentFlagReinstall", nil))
	_ = add.Flags().MarkHidden("force")
	add.MarkFlagsMutuallyExclusive("reinstall", "force")
	list.Flags().BoolVar(&c.listInstalledOnly, "installed", false, i18n.T("ComponentFlagInstalled", nil))
	list.Flags().BoolVar(&c.listQuiet, "names-only", false, i18n.T("ComponentFlagNamesOnly", nil))
	link.Flags().BoolVar(&c.linkForce, "replace", false, i18n.T("ComponentFlagReplace", nil))
	link.Flags().BoolVar(&c.linkForce, "force", false, i18n.T("ComponentFlagReplace", nil))
	_ = link.Flags().MarkHidden("force")
	link.MarkFlagsMutuallyExclusive("replace", "force")

	compCmd.AddCommand(add, remove, list, link)
	return compCmd
}

type componentEntry struct {
	Name      string `json:"name"`
	Installed bool   `json:"installed"`
}

type componentListResult struct {
	Toolchain  string           `json:"toolchain"`
	Components []componentEntry `json:"components"`
}

func formatComponentList(res componentListResult, namesOnly, installedOnly bool) string {
	if namesOnly {
		var b strings.Builder
		for _, c := range res.Components {
			b.WriteString(c.Name)
			b.WriteByte('\n')
		}
		return b.String()
	}
	if len(res.Components) == 0 && installedOnly {
		return i18n.T("NoComponentsInstalled", nil)
	}
	var b strings.Builder
	for _, c := range res.Components {
		label := i18n.T("AvailableComponents", nil)
		if c.Installed {
			label = i18n.T("StatusInstalled", nil)
		}
		fmt.Fprintf(&b, "%s (%s)\n", c.Name, label)
	}
	return b.String()
}

type componentRemovedEntry struct {
	Toolchain string `json:"toolchain"`
	Component string `json:"component"`
}

type componentRemoveResult struct {
	Removed []componentRemovedEntry `json:"removed"`
}

type componentAddResult struct {
	Toolchain  string           `json:"toolchain"`
	Components []component.Name `json:"components"`
	Forced     bool             `json:"forced"`
}

func (r componentRemoveResult) Text() string {
	var b strings.Builder
	for _, e := range r.Removed {
		b.WriteString(color.GreenString(i18n.T("ComponentRemoved", i18n.MsgData{
			"Toolchain": e.Toolchain,
			"Component": e.Component,
		})))
		b.WriteByte('\n')
	}
	return b.String()
}

type componentLinkResult struct {
	Toolchain string `json:"toolchain"`
	Component string `json:"component"`
	Path      string `json:"path"`
}

func (r componentLinkResult) Text() string {
	return color.GreenString(i18n.T("ComponentLinked", i18n.MsgData{
		"Component": r.Component,
		"Path":      r.Path,
		"Toolchain": r.Toolchain,
	}))
}

func (c *componentCmd) resolveToolchain() (string, toolchain.ToolchainName, error) {
	installed, err := resolveToolchainArg(c.app.toolchain(c.toolchain))
	if err != nil {
		return "", toolchain.ToolchainName{}, err
	}
	dir, release := installed.Dir, installed.Release
	managed, err := config.ToolchainDirFor(installed.Identity)
	if err != nil {
		return "", release, err
	}
	if config.NormalizePath(managed) != config.NormalizePath(dir) {
		return "", release, fmt.Errorf(i18n.T("ComponentExternalOwner", nil), dir)
	}
	if c.target == "" {
		return dir, release, nil
	}
	host, err := toolchain.ReadHostTargets(dir)
	if err != nil {
		return "", release, err
	}
	return host.FindTarget(c.target)
}

func (c *componentCmd) runAdd(cmd *cobra.Command, args []string) error {
	tcDir, tcName, err := c.resolveToolchain()
	if err != nil {
		return err
	}
	if tcName.IsCustom() {
		return &cjverr.ComponentRequiresHostError{Component: args[0]}
	}
	if err := lifecycle.InstallComponents(cmd.Context(), filepath.Base(tcDir), args, c.addForce, c.app.lifecycleOptions()); err != nil {
		return err
	}
	components, err := component.NormalizeList(args)
	if err != nil {
		return err
	}
	return c.app.output.renderJSON(cmdOut(cmd), componentAddResult{
		Toolchain:  filepath.Base(tcDir),
		Components: components,
		Forced:     c.addForce,
	})
}

func (c *componentCmd) runRemove(cmd *cobra.Command, args []string) error {
	parsed, parseErrs := parseComponentRemoveArgs(args)
	if len(parsed) == 0 {
		if len(parseErrs) == 0 {
			return &cjverr.UnknownComponentError{Name: ""}
		}
		return errors.Join(parseErrs...)
	}

	tcDir, _, err := c.resolveToolchain()
	if err != nil {
		return err
	}
	toolchainName := filepath.Base(tcDir)

	removed, err := lifecycle.RemoveComponents(cmd.Context(), toolchainName, parsed, c.app.lifecycleOptions())
	if removed == nil {
		return err
	}
	result := componentRemoveResult{}
	for _, name := range removed.Removed {
		result.Removed = append(result.Removed, componentRemovedEntry{Toolchain: toolchainName, Component: string(name)})
	}
	return c.app.output.renderOutcome(cmdOut(cmd), result, errors.Join(append(parseErrs, err)...))
}

func (c *componentCmd) runLink(cmd *cobra.Command, args []string) error {
	name, err := component.ParseName(args[0])
	if err != nil {
		return err
	}

	tcDir, _, err := c.resolveToolchain()
	if err != nil {
		return err
	}
	toolchainName := filepath.Base(tcDir)

	absPath, err := lifecycle.LinkComponent(cmd.Context(), toolchainName, name, args[1], c.linkForce, c.app.lifecycleOptions())
	if err != nil {
		return err
	}

	return c.app.output.renderTo(cmdOut(cmd), componentLinkResult{
		Toolchain: toolchainName,
		Component: string(name),
		Path:      absPath,
	})
}

func (c *componentCmd) runList(cmd *cobra.Command, _ []string) error {
	tcDir, tcName, err := c.resolveToolchain()
	if err != nil {
		return err
	}

	installed, err := component.ListInstalled(tcDir)
	if err != nil {
		return err
	}

	var available []component.Name
	if !tcName.IsCustom() {
		tuple := tcName.Target
		if tuple == "" {
			record, err := toolchain.ReadInstallation(tcDir)
			if err != nil {
				return err
			}
			tuple = record.Tuple
		}
		if tuple == "" {
			_, settings, err := config.LoadDefaultSettings()
			if err != nil {
				return err
			}
			tuple, err = sdktarget.CurrentHostTuple(settings.DefaultHost)
			if err != nil {
				return err
			}
		}
		available = component.AvailableComponents(tcName, tuple)
	}

	result := componentListResult{Toolchain: filepath.Base(tcDir), Components: []componentEntry{}}
	for _, n := range installed {
		result.Components = append(result.Components, componentEntry{Name: string(n), Installed: true})
	}
	if !c.listInstalledOnly {
		for _, n := range available {
			if slices.Contains(installed, n) {
				continue
			}
			result.Components = append(result.Components, componentEntry{Name: string(n), Installed: false})
		}
	}
	if c.app.output.isJSON() {
		return c.app.output.encodeJSON(cmdOut(cmd), result)
	}
	return c.app.output.renderText(cmdOut(cmd), formatComponentList(result, c.listQuiet, c.listInstalledOnly))
}

func parseComponentRemoveArgs(args []string) ([]component.Name, []error) {
	var out []component.Name
	var errs []error
	seen := make(map[component.Name]bool)
	seenUnknown := make(map[string]bool)
	for _, raw := range args {
		for part := range strings.SplitSeq(raw, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			n, err := component.ParseName(part)
			if err != nil {
				if !seenUnknown[part] {
					seenUnknown[part] = true
					errs = append(errs, err)
				}
				continue
			}
			if !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
	}
	return out, errs
}
