package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/i18n"
	"github.com/Zxilly/cjv/internal/lifecycle"
	sdktarget "github.com/Zxilly/cjv/internal/target"
	"github.com/Zxilly/cjv/internal/toolchain"
	"github.com/spf13/cobra"
)

type settingResult struct {
	Key     string `json:"key"`
	Value   any    `json:"value"`
	Changed bool   `json:"changed"`
	display string
}

func (r settingResult) Text() string {
	if !r.Changed {
		return ""
	}
	return i18n.T("SettingUpdated", i18n.MsgData{"Key": r.Key, "Value": r.display})
}

func (a *app) updateSetting(w io.Writer, key, displayValue string, value any, update config.SettingsUpdate) error {
	sf, err := config.DefaultSettingsFile()
	if err != nil {
		return err
	}
	changed, err := sf.Update(update)
	if err != nil {
		return err
	}
	return a.output.renderTo(w, settingResult{Key: key, Value: value, Changed: changed, display: displayValue})
}

func (a *app) newDefaultCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "default [toolchain]",
		Short: i18n.T("DefaultCmdShort", nil),
		Long:  i18n.T("DefaultCmdLong", nil),
		Args:  cobra.MaximumNArgs(1),
		RunE:  a.runDefault,
	}
}

func (a *app) runDefault(cmd *cobra.Command, args []string) error {
	if len(args) == 0 || args[0] == "none" {
		if err := toolchain.RecoverHomeContext(cmd.Context()); err != nil {
			return err
		}
	}
	if len(args) == 0 {
		if a.output.isJSON() {
			_, settings, err := config.LoadDefaultSettings()
			if err != nil {
				return err
			}
			return a.output.renderTo(cmd.OutOrStdout(), defaultResult{Toolchain: settings.DefaultToolchain})
		}
		return showDefault(cmd.OutOrStdout())
	}

	name := args[0]
	sf, err := config.DefaultSettingsFile()
	if err != nil {
		return err
	}

	if name == "none" {
		empty := ""
		if _, err := sf.Update(config.SettingsUpdate{DefaultToolchain: &empty}); err != nil {
			return err
		}
		return a.output.renderTo(cmd.OutOrStdout(), defaultResult{action: "clear"})
	}

	parsed, err := toolchain.ParseActiveName(name)
	if err != nil {
		return err
	}
	normalizedName := parsed.String()

	opts := lifecycle.Options{Progress: a.output.progressTo(cmd.OutOrStdout(), cmd.ErrOrStderr())}
	var installMissing func(context.Context) error
	if !a.noAutoInstall {
		installMissing = func(ctx context.Context) error {
			return lifecycle.Install(ctx, lifecycle.InstallRequest{Toolchain: normalizedName}, opts)
		}
	}
	if _, _, err := toolchain.PrepareActive(cmd.Context(), normalizedName, installMissing); err != nil {
		return err
	}

	if _, err := sf.Update(config.SettingsUpdate{DefaultToolchain: &normalizedName}); err != nil {
		return err
	}

	return a.output.renderTo(cmd.OutOrStdout(), defaultResult{Toolchain: normalizedName, action: "set"})
}

type defaultResult struct {
	Toolchain string `json:"default_toolchain"`
	action    string
}

func (r defaultResult) Text() string {
	if r.action == "clear" {
		return i18n.T("DefaultCleared", nil)
	}
	return i18n.T("ToolchainSetDefault", i18n.MsgData{"Name": r.Toolchain})
}

func showDefault(w io.Writer) error {
	_, settings, err := config.LoadDefaultSettings()
	if err != nil {
		return err
	}
	if settings.DefaultToolchain == "" {
		_, err := fmt.Fprintln(w, i18n.T("NoDefaultToolchain", nil))
		return err
	}
	_, err = fmt.Fprintln(w, i18n.T("CurrentDefault", i18n.MsgData{
		"Name": settings.DefaultToolchain,
	}))
	return err
}

func (a *app) newOverrideCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "override",
		Short: i18n.T("OverrideCmdShort", nil),
	}
	cmd.AddCommand(a.newOverrideSetCommand(), a.newOverrideUnsetCommand(), a.newOverrideListCommand())
	return cmd
}

type overrideEntry struct {
	Directory string `json:"directory"`
	Toolchain string `json:"toolchain"`
}

func (r overrideEntry) Text() string {
	return i18n.T("OverrideSet", i18n.MsgData{"Dir": r.Directory, "Toolchain": r.Toolchain})
}

type overrideListResult struct {
	Overrides []overrideEntry `json:"overrides"`
}

func (r overrideListResult) Text() string {
	if len(r.Overrides) == 0 {
		return i18n.T("NoOverrides", nil)
	}
	var b strings.Builder
	for _, entry := range r.Overrides {
		fmt.Fprintf(&b, "%-50s → %s\n", entry.Directory, entry.Toolchain)
	}
	return b.String()
}

type overrideRemoveResult struct {
	Removed     []string `json:"removed"`
	nonexistent bool
}

func (r overrideRemoveResult) Text() string {
	if r.nonexistent {
		if len(r.Removed) == 0 {
			return i18n.T("NoNonexistentOverrides", nil)
		}
		return i18n.TP("RemovedNonexistentOverrides", i18n.MsgData{"Count": strconv.Itoa(len(r.Removed))}, len(r.Removed))
	}
	var b strings.Builder
	for _, dir := range r.Removed {
		b.WriteString(i18n.T("OverrideUnset", i18n.MsgData{"Dir": dir}))
		b.WriteByte('\n')
	}
	return b.String()
}

func (a *app) newOverrideSetCommand() *cobra.Command {
	var path string
	cmd := &cobra.Command{
		Use:   "set <toolchain>",
		Short: i18n.T("OverrideSetShort", nil),
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			tc := args[0]
			parsed, err := toolchain.ParseActiveName(tc)
			if err != nil {
				return err
			}
			if parsed.Channel != toolchain.UnknownChannel {
				tc = parsed.String()
			}
			dir, err := resolveOverrideDir(path)
			if err != nil {
				return err
			}
			sf, err := config.DefaultSettingsFile()
			if err != nil {
				return err
			}
			if _, err := sf.Mutate(func(settings *config.Settings) (config.SettingsUpdate, error) {
				changes := map[string]*string{dir: &tc}
				for key := range settings.Overrides {
					if config.NormalizePath(key) == dir && key != dir {
						changes[key] = nil
					}
				}
				return config.SettingsUpdate{OverrideChanges: changes}, nil
			}); err != nil {
				return err
			}
			return a.output.renderTo(cmd.OutOrStdout(), overrideEntry{Directory: dir, Toolchain: tc})
		},
	}
	cmd.Flags().StringVar(&path, "path", "", i18n.T("OverrideFlagPath", nil))
	return cmd
}

func (a *app) newOverrideUnsetCommand() *cobra.Command {
	var path string
	var nonexistent bool
	cmd := &cobra.Command{
		Use:   "unset",
		Short: i18n.T("OverrideUnsetShort", nil),
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			sf, err := config.DefaultSettingsFile()
			if err != nil {
				return err
			}
			if nonexistent {
				removed, err := removeNonexistentOverrides(sf)
				if err != nil {
					return err
				}
				return a.output.renderTo(cmd.OutOrStdout(), overrideRemoveResult{Removed: removed, nonexistent: true})
			}
			dir, err := resolveOverrideDir(path)
			if err != nil {
				return err
			}
			if _, err := sf.Mutate(func(settings *config.Settings) (config.SettingsUpdate, error) {
				changes := make(map[string]*string)
				for key := range settings.Overrides {
					if config.NormalizePath(key) == dir {
						changes[key] = nil
					}
				}
				if len(changes) == 0 {
					return config.SettingsUpdate{}, errors.New(i18n.T("NoOverrideSet", i18n.MsgData{"Dir": dir}))
				}
				return config.SettingsUpdate{OverrideChanges: changes}, nil
			}); err != nil {
				return err
			}
			return a.output.renderTo(cmd.OutOrStdout(), overrideRemoveResult{Removed: []string{dir}})
		},
	}
	cmd.Flags().StringVar(&path, "path", "", i18n.T("OverrideUnsetFlagPath", nil))
	cmd.Flags().BoolVar(&nonexistent, "nonexistent", false, i18n.T("OverrideFlagNonexistent", nil))
	cmd.MarkFlagsMutuallyExclusive("path", "nonexistent")
	return cmd
}

func resolveOverrideDir(flagPath string) (string, error) {
	dir := flagPath
	if dir == "" {
		var err error
		dir, err = os.Getwd()
		if err != nil {
			return "", err
		}
	}
	return config.NormalizePath(dir), nil
}

func removeNonexistentOverrides(sf *config.SettingsFile) ([]string, error) {
	removed := make([]string, 0)
	_, err := sf.Mutate(func(settings *config.Settings) (config.SettingsUpdate, error) {
		changes := make(map[string]*string)
		for dir := range settings.Overrides {
			if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
				changes[dir] = nil
				removed = append(removed, dir)
			}
		}
		return config.SettingsUpdate{OverrideChanges: changes}, nil
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(removed)
	return removed, nil
}

func (a *app) newOverrideListCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: i18n.T("OverrideListShort", nil),
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, settings, err := config.LoadDefaultSettings()
			if err != nil {
				return err
			}
			dirs := make([]string, 0, len(settings.Overrides))
			for dir := range settings.Overrides {
				dirs = append(dirs, dir)
			}
			slices.Sort(dirs)
			entries := make([]overrideEntry, 0, len(dirs))
			for _, dir := range dirs {
				entries = append(entries, overrideEntry{Directory: dir, Toolchain: settings.Overrides[dir]})
			}
			return a.output.renderTo(cmd.OutOrStdout(), overrideListResult{Overrides: entries})
		},
	}
}

func (a *app) newSetCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "set",
		Short: i18n.T("SetCmdShort", nil),
	}
	cmd.AddCommand(
		a.newSetAutoSelfUpdateCommand(),
		a.newSetAutoInstallCommand(),
		a.newSetDefaultHostCommand(),
		a.newSetHomeCommand(),
	)
	return cmd
}

func (a *app) newSetAutoSelfUpdateCommand() *cobra.Command {
	return &cobra.Command{
		Use:       "auto-self-update <enable|disable|check>",
		Short:     i18n.T("SetAutoSelfUpdateShort", nil),
		Args:      cobra.ExactArgs(1),
		ValidArgs: []string{config.AutoSelfUpdateEnable, config.AutoSelfUpdateDisable, config.AutoSelfUpdateCheck},
		RunE: func(cmd *cobra.Command, args []string) error {
			val := args[0]
			if !config.ValidAutoSelfUpdate(val) {
				return fmt.Errorf(i18n.T("SetInvalidAutoUpdate", nil), val)
			}
			return a.updateSetting(cmd.OutOrStdout(), "auto-self-update", val, val, config.SettingsUpdate{AutoSelfUpdate: &val})
		},
	}
}

func (a *app) newSetAutoInstallCommand() *cobra.Command {
	return &cobra.Command{
		Use:       "auto-install <true|false>",
		Short:     i18n.T("SetAutoInstallShort", nil),
		Args:      cobra.ExactArgs(1),
		ValidArgs: []string{"true", "false"},
		RunE: func(cmd *cobra.Command, args []string) error {
			val := args[0]
			if val != "true" && val != "false" {
				return fmt.Errorf(i18n.T("SetInvalidBool", nil), val)
			}
			newVal := val == "true"
			return a.updateSetting(cmd.OutOrStdout(), "auto-install", val, newVal, config.SettingsUpdate{AutoInstall: &newVal})
		},
	}
}

func (a *app) newSetDefaultHostCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "default-host <goos-goarch>",
		Short: i18n.T("SetDefaultHostShort", nil),
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			val := args[0]
			if _, err := sdktarget.CurrentHostTuple(val); err != nil {
				return fmt.Errorf(i18n.T("SetInvalidHost", nil), val, err)
			}
			return a.updateSetting(cmd.OutOrStdout(), "default-host", val, val, config.SettingsUpdate{DefaultHost: &val})
		},
	}
}

func (a *app) newSetHomeCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "home <path>",
		Short: i18n.T("SetHomeShort", nil),
		Long:  i18n.T("SetHomeLong", nil),
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			val := args[0]
			var stored string
			if val != "" {
				abs, err := filepath.Abs(val)
				if err != nil {
					return fmt.Errorf(i18n.T("SetInvalidPath", nil), val, err)
				}
				stored = abs
			}
			display := stored
			if display == "" {
				display = i18n.T("SettingUnsetValue", nil)
			}
			return a.updateSetting(cmd.OutOrStdout(), "home", display, stored, config.SettingsUpdate{Home: &stored})
		},
	}
}
