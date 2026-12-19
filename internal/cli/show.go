package cli

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/component"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/dist"
	"github.com/Zxilly/cjv/internal/i18n"
	"github.com/Zxilly/cjv/internal/lifecycle"
	"github.com/Zxilly/cjv/internal/selfupdate"
	"github.com/Zxilly/cjv/internal/toolchain"
	"github.com/fatih/color"
	"github.com/spf13/cobra"
)

type showCmd struct {
	app          *app
	docPath      bool
	docToolchain string
	openURL      func(string) error
}

func newShowCmd(a *app) *showCmd {
	return &showCmd{app: a, openURL: openURL}
}

type showHomeResult struct {
	Home   string            `json:"home"`
	Source config.HomeSource `json:"source"`
}

func (r showHomeResult) Text() string {
	return i18n.T("ShowHomeResult", i18n.MsgData{"Home": r.Home, "Source": localizedSource(r.Source.String())})
}

type activeResult struct {
	Name      string `json:"name"`
	Source    string `json:"source"`
	Installed bool   `json:"installed"`
}

func (r activeResult) Text() string {
	name := r.Name
	if !r.Installed {
		name += " " + i18n.T("ToolchainNotInstalledLabel", nil)
	}
	return i18n.T("ActiveToolchain", i18n.MsgData{
		"Name":   name,
		"Source": localizedSource(r.Source),
	})
}

func localizedSource(source string) string {
	var key string
	switch source {
	case "environment (CJV_TOOLCHAIN)":
		key = "SelectionSourceEnv"
	case "directory override":
		key = "SelectionSourceOverride"
	case "default toolchain":
		key = "SelectionSourceDefault"
	case "command line":
		key = "SelectionSourceCommandLine"
	case "env":
		key = "HomeSourceEnv"
	case "persisted":
		key = "HomeSourcePersisted"
	case "default":
		key = "HomeSourceDefault"
	case "unknown":
		key = "SelectionSourceUnknown"
	default:
		return source
	}
	return i18n.T(key, nil)
}

type installedEntry struct {
	Name       string   `json:"name"`
	Release    string   `json:"release,omitempty"`
	Kind       string   `json:"kind,omitempty"`
	Components []string `json:"components"`
}

type installedResult struct {
	Toolchains []installedEntry `json:"toolchains"`
}

func (r installedResult) Text() string {
	if len(r.Toolchains) == 0 {
		return i18n.T("NoToolchainsInstalled", nil)
	}
	var b strings.Builder
	b.WriteString(i18n.TP("InstalledToolchains", i18n.MsgData{
		"Count": strconv.Itoa(len(r.Toolchains)),
	}, len(r.Toolchains)))
	b.WriteByte('\n')
	for _, e := range r.Toolchains {
		name := e.Name
		if e.Release != "" && e.Release != e.Name {
			name += " → " + e.Release
		}
		if key := map[string]string{"tracking": "ToolchainKindTracking", "pinned": "ToolchainKindPinned", "custom": "ToolchainKindCustom"}[e.Kind]; key != "" {
			name += " (" + i18n.T(key, nil) + ")"
		}
		fmt.Fprintf(&b, "  %s\n", name)
		if len(e.Components) > 0 {
			fmt.Fprintf(&b, "    %s %s\n",
				i18n.TP("InstalledComponents",
					i18n.MsgData{"Count": strconv.Itoa(len(e.Components))},
					len(e.Components)),
				strings.Join(e.Components, ", "))
		}
	}
	return b.String()
}

type showDefaultResult struct {
	Active      *activeResult   `json:"active,omitempty"`
	DefaultHost *string         `json:"default_host,omitempty"`
	Installed   installedResult `json:"installed"`
}

func (r showDefaultResult) Text() string {
	var b strings.Builder
	if r.Active != nil {
		b.WriteString(r.Active.Text())
		b.WriteByte('\n')
	}
	if r.DefaultHost != nil {
		host := *r.DefaultHost
		if host == "" {
			host = i18n.T("ShowDefaultHostAuto", nil)
		}
		b.WriteString(i18n.T("ShowDefaultHost", i18n.MsgData{"Host": host}))
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	b.WriteString(r.Installed.Text())
	return b.String()
}

func gatherActive(ctx context.Context, selector string) (*activeResult, error) {
	_, name, source, err := toolchain.InspectActive(ctx, selector)
	provenance := source.String()
	if selector != "" {
		provenance = "command line"
	}
	if err != nil {
		if notInstalled, ok := errors.AsType[*cjverr.ToolchainNotInstalledError](err); ok {
			return &activeResult{
				Name:   notInstalled.Name,
				Source: provenance,
			}, nil
		}
		return nil, err
	}
	return &activeResult{Name: name, Source: provenance, Installed: true}, nil
}

func gatherInstalled() (installedResult, error) {
	if err := toolchain.RecoverHome(); err != nil {
		return installedResult{}, err
	}
	installed, err := toolchain.ListInstalled()
	if err != nil {
		return installedResult{}, err
	}
	if len(installed) == 0 {
		return installedResult{Toolchains: []installedEntry{}}, nil
	}
	tcRoot, err := config.ToolchainsDir()
	if err != nil {
		return installedResult{}, err
	}
	entries := make([]installedEntry, 0, len(installed))
	for _, name := range installed {
		entry := installedEntry{Name: name, Components: []string{}}
		if parsed, err := toolchain.ParseToolchainName(name); err == nil {
			switch {
			case parsed.IsCustom():
				entry.Kind = "custom"
			case parsed.Version == "":
				entry.Kind = "tracking"
			default:
				entry.Kind = "pinned"
			}
		}
		if record, err := toolchain.ReadInstallation(filepath.Join(tcRoot, name)); err == nil {
			entry.Release = record.Release
		}
		if comps, err := component.ListInstalled(filepath.Join(tcRoot, name)); err == nil && len(comps) > 0 {
			parts := make([]string, len(comps))
			for i, c := range comps {
				parts[i] = string(c)
			}
			entry.Components = parts
		}
		entries = append(entries, entry)
	}
	return installedResult{Toolchains: entries}, nil
}

func (c *showCmd) runShowDefault(cmd *cobra.Command, _ []string) error {
	active, activeErr := gatherActive(cmd.Context(), c.app.selector)
	if activeErr != nil {
		if _, ok := errors.AsType[*cjverr.NoToolchainConfiguredError](activeErr); ok {
			c.app.output.note(cmd.ErrOrStderr(), activeErr.Error())
			active = nil
		} else {
			return activeErr
		}
	}

	var defaultHost *string
	if sf, err := config.DefaultSettingsFile(); err == nil {
		if settings, err := sf.Load(); err == nil && settings != nil {
			host := settings.DefaultHost
			defaultHost = &host
		}
	}

	installed, err := gatherInstalled()
	if err != nil {
		return err
	}

	return c.app.output.renderTo(cmdOut(cmd), showDefaultResult{
		Active:      active,
		DefaultHost: defaultHost,
		Installed:   installed,
	})
}

func (c *showCmd) runShowActive(cmd *cobra.Command, _ []string) error {
	active, err := gatherActive(cmd.Context(), c.app.selector)
	if err != nil {
		return err
	}
	return c.app.output.renderTo(cmdOut(cmd), *active)
}

func (c *showCmd) runShowInstalled(cmd *cobra.Command) error {
	r, err := gatherInstalled()
	if err != nil {
		return err
	}
	return c.app.output.renderTo(cmdOut(cmd), r)
}

func (c *showCmd) showCommand() *cobra.Command {
	show := &cobra.Command{
		Use:   "show",
		Short: i18n.T("ShowCmdShort", nil),
		RunE:  c.runShowDefault,
	}
	active := &cobra.Command{
		Use:   "active",
		Short: i18n.T("ShowActiveShort", nil),
		RunE:  c.runShowActive,
	}
	installed := &cobra.Command{
		Use:    "installed",
		Hidden: true,
		Short:  i18n.T("ShowInstalledShort", nil),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return c.runShowInstalled(cmd)
		},
	}
	home := &cobra.Command{
		Use:   "home",
		Short: i18n.T("ShowHomeShort", nil),
		RunE: func(cmd *cobra.Command, _ []string) error {
			home, src, err := config.ResolveHomeWithSource()
			if err != nil {
				return err
			}
			return c.app.output.renderTo(cmdOut(cmd), showHomeResult{Home: home, Source: src})
		},
	}
	show.AddCommand(active, installed, home)
	return show
}

type checkEntry struct {
	Name            string   `json:"name"`
	Latest          string   `json:"latest,omitempty"`
	UpdateAvailable bool     `json:"update_available"`
	NotForTarget    bool     `json:"not_for_target,omitempty"`
	Target          string   `json:"target,omitempty"`
	Error           string   `json:"error,omitempty"`
	Current         string   `json:"current,omitempty"`
	Selected        string   `json:"selected,omitempty"`
	Status          string   `json:"status,omitempty"`
	Blockers        []string `json:"blockers,omitempty"`
}

type checkResult struct {
	LatestCjvVersion string       `json:"latest_cjv_version,omitempty"`
	SelfUpdateError  string       `json:"self_update_error,omitempty"`
	Toolchains       []checkEntry `json:"toolchains"`
	CjvVersion       string       `json:"cjv_version"`
	HasUpdates       bool         `json:"has_updates"`
	NoneInstalled    bool         `json:"none_installed,omitempty"`
}

func (r checkResult) Text() string {
	if r.NoneInstalled && r.LatestCjvVersion == "" && r.SelfUpdateError == "" {
		return i18n.T("NoToolchainsInstalled", nil)
	}
	var b strings.Builder
	for _, e := range r.Toolchains {
		switch {
		case e.Error != "":
			fmt.Fprintf(&b, "  %s: %s\n", e.Name, e.Error)
		case len(e.Blockers) > 0:
			fmt.Fprintf(&b, i18n.T("CheckSelectedVersion", nil), e.Name, e.Selected, e.Latest)
			for _, blocker := range e.Blockers {
				fmt.Fprintf(&b, "    %s\n", blocker)
			}
		case e.NotForTarget:
			fmt.Fprintf(&b, "  %s: %s\n", e.Name, i18n.T("UpdateAvailableButNotForTarget", i18n.MsgData{
				"Current": e.Name,
				"Latest":  e.Latest,
				"Target":  e.Target,
			}))
		case e.UpdateAvailable:
			b.WriteString(color.YellowString("  %s → %s", e.Name, e.Latest))
			b.WriteByte('\n')
		default:
			b.WriteString(color.GreenString("  %s ✓", e.Name))
			b.WriteByte('\n')
		}
	}
	fmt.Fprintf(&b, "\n  cjv %s\n", r.CjvVersion)
	if r.LatestCjvVersion != "" && r.LatestCjvVersion != r.CjvVersion {
		fmt.Fprintf(&b, "  cjv %s → %s\n", r.CjvVersion, r.LatestCjvVersion)
	}
	if r.SelfUpdateError != "" {
		fmt.Fprintf(&b, "  cjv: %s\n", r.SelfUpdateError)
	}
	if !r.HasUpdates && r.SelfUpdateError == "" && !slices.ContainsFunc(r.Toolchains, func(e checkEntry) bool { return e.Error != "" || e.NotForTarget || len(e.Blockers) > 0 }) {
		b.WriteString(color.GreenString(i18n.T("AllUpToDate", nil)))
		b.WriteByte('\n')
	}
	return b.String()
}

func (c *showCmd) runCheck(cmd *cobra.Command, _ []string) error {
	ctx := dist.WithCacheReadOnly(cmd.Context())
	var selected []string
	if c.app.selector != "" {
		selected = []string{c.app.selector}
	}
	planned, planErr := lifecycle.PlanUpdates(ctx, selected, c.app.lifecycleOptions())
	if planErr != nil && len(planned.Toolchains) == 0 {
		return planErr
	}
	result := checkResult{CjvVersion: c.app.version, NoneInstalled: planned.NoneInstalled}
	checked, checkErr := selfupdate.Check(ctx, c.app.updateURL, c.app.version)
	if checkErr != nil {
		result.SelfUpdateError = checkErr.Error()
	} else if checked.Status == selfupdate.StatusAvailable || checked.Status == selfupdate.StatusUpToDate {
		result.LatestCjvVersion = checked.Version
		result.HasUpdates = checked.Status == selfupdate.StatusAvailable
	}
	for _, plan := range planned.Toolchains {
		if plan.Status == "skipped" {
			continue
		}
		result.Toolchains = append(result.Toolchains, checkEntry{
			Name: plan.Name, Current: plan.Current, Latest: plan.Latest, Selected: plan.Selected,
			Status: plan.Status, UpdateAvailable: plan.UpdateAvailable, Blockers: plan.Blockers, Error: plan.Error,
		})
		result.HasUpdates = result.HasUpdates || plan.UpdateAvailable
		for _, member := range plan.Members[min(1, len(plan.Members)):] {
			result.Toolchains = append(result.Toolchains, checkEntry{
				Name: member.Name, Current: member.Current, Latest: member.Selected, Selected: member.Selected,
				Status: plan.Status, UpdateAvailable: member.Removed || member.Selected != member.Current,
			})
		}
	}
	return c.app.output.renderTo(cmdOut(cmd), result)
}

func (c *showCmd) checkCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "check",
		Short: i18n.T("CheckCmdShort", nil),
		RunE:  c.runCheck,
	}
}

type docResult struct {
	Toolchain string `json:"toolchain"`
	Topic     string `json:"topic,omitempty"`
	Path      string `json:"path"`
	Opened    bool   `json:"opened"`
}

func (r docResult) Text() string {
	if !r.Opened {
		return r.Path
	}
	return ""
}

func (c *showCmd) runDoc(cmd *cobra.Command, args []string) error {
	topic := ""
	if len(args) > 0 {
		topic = args[0]
	}

	installed, err := resolveToolchainArg(c.app.toolchain(c.docToolchain))
	if err != nil {
		return err
	}
	tcName := installed.Identity

	roots, err := component.RootsFor(tcName)
	if err != nil {
		return err
	}
	docFile, err := component.ResolveDocPath(roots, topic)
	if err != nil {
		return err
	}

	if c.docPath || c.app.output.isJSON() {
		return c.app.output.renderTo(cmdOut(cmd), docResult{Toolchain: tcName, Topic: topic, Path: docFile, Opened: false})
	}

	if err := c.openURL(fileURL(docFile)); err != nil {
		c.app.output.note(cmd.ErrOrStderr(), i18n.T("OpeningDocsBrowserFailed", i18n.MsgData{"Path": docFile}))
		return err
	}
	c.app.output.note(cmd.ErrOrStderr(), i18n.T("OpeningDocs", nil))
	return c.app.output.renderTo(cmdOut(cmd), docResult{Toolchain: tcName, Topic: topic, Path: docFile, Opened: true})
}

func fileURL(absPath string) string {
	clean := filepath.ToSlash(absPath)
	if len(clean) > 0 && clean[0] != '/' {
		clean = "/" + clean
	}
	return (&url.URL{Scheme: "file", Path: clean}).String()
}

func openURL(u string) error {
	switch runtime.GOOS {
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", u).Start()
	case "darwin":
		return exec.Command("open", u).Start()
	default:
		for _, launcher := range []string{"xdg-open", "wslview", "sensible-browser"} {
			if _, err := exec.LookPath(launcher); err != nil {
				continue
			}
			return exec.Command(launcher, u).Start()
		}
		return errors.New(i18n.T("DocNoBrowser", nil))
	}
}

func (c *showCmd) docCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "doc [topic]",
		Aliases: []string{"docs"},
		Short:   i18n.T("DocCmdShort", nil),
		Args:    cobra.MaximumNArgs(1),
		RunE:    c.runDoc,
	}
	cmd.Flags().BoolVar(&c.docPath, "path", false, i18n.T("DocFlagPath", nil))
	cmd.Flags().StringVar(&c.docToolchain, "toolchain", "", i18n.T("DocFlagToolchain", nil))
	return cmd
}
