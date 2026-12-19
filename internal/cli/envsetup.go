package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/env"
	"github.com/Zxilly/cjv/internal/i18n"
	"github.com/Zxilly/cjv/internal/resolve"
	"github.com/Zxilly/cjv/internal/toolchain"
	"github.com/spf13/cobra"
)

func (c *runCmd) envsetupCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "envsetup [+toolchain] [--target=SUFFIX] [--shell=TYPE]",
		Short: i18n.T("EnvsetupCmdShort", nil),
		Long:  i18n.T("EnvsetupCmdLong", nil),
		Args:  validateEnvsetupArgs,
		RunE:  c.envsetupRun,
	}
	cmd.Flags().String("shell", "", i18n.T("EnvsetupFlagShell", nil))
	cmd.Flags().String("target", "", i18n.T("EnvsetupFlagTarget", nil))
	return cmd
}

func validateEnvsetupArgs(cmd *cobra.Command, args []string) error {
	if len(args) > 1 {
		return cobra.MaximumNArgs(1)(cmd, args)
	}
	if len(args) == 0 {
		return nil
	}
	name, ok := strings.CutPrefix(args[0], "+")
	if !ok || name == "" {
		return fmt.Errorf(i18n.T("EnvsetupInvalidSelector", nil), args[0])
	}
	_, err := toolchain.ParseActiveName(name)
	return err
}

func queryInstallError(err error) error {
	var missing *cjverr.ToolchainNotInstalledError
	if errors.As(err, &missing) {
		key := "QueryInstallHint"
		if name, parseErr := toolchain.ParseToolchainName(missing.Name); parseErr == nil && name.IsCustom() {
			key = "QueryLinkHint"
		}
		return fmt.Errorf("%w; %s", err, i18n.T(key, i18n.MsgData{"Name": missing.Name}))
	}
	return err
}

func (c *runCmd) envsetupRun(cmd *cobra.Command, args []string) error {
	shellFlag, _ := cmd.Flags().GetString("shell")
	targetFlag, _ := cmd.Flags().GetString("target")
	selected, _ := extractPlusToolchain(args)
	if selected != "" && c.app.selector != "" {
		return errors.New(i18n.T("RootMultipleSelectors", nil))
	}
	if c.app.output.isJSON() {
		return c.envsetupRunJSON(cmd, args, targetFlag)
	}
	if selected == "" && c.app.selector != "" {
		args = append([]string{"+" + c.app.selector}, args...)
	}
	return envsetupRunWithShell(cmd, args, shellFlag, targetFlag)
}

type envsetupData struct {
	runtime resolve.Runtime
	home    string
	source  string
}

type envsetupJSONResult struct {
	SchemaVersion int                     `json:"schema_version"`
	Toolchain     envsetupToolchainJSON   `json:"toolchain"`
	CJV           envsetupCJVJSON         `json:"cjv"`
	Env           envsetupEnvironmentJSON `json:"env"`
}

type envsetupToolchainJSON struct {
	Name       string   `json:"name"`
	Root       string   `json:"root"`
	Source     string   `json:"source"`
	Targets    []string `json:"targets"`
	Components []string `json:"components"`
}

type envsetupCJVJSON struct {
	Home string `json:"home"`
	Bin  string `json:"bin"`
}

type envsetupEnvironmentJSON struct {
	Vars        map[string]string       `json:"vars"`
	Path        envsetupPathJSON        `json:"path"`
	LibraryPath envsetupLibraryPathJSON `json:"library_path"`
}

type envsetupPathJSON struct {
	Prepend []string `json:"prepend"`
	Append  []string `json:"append"`
}

type envsetupLibraryPathJSON struct {
	Key     *string  `json:"key"`
	Prepend []string `json:"prepend"`
}

func loadEnvsetupData(ctx context.Context, tcOverride, target string) (envsetupData, error) {
	ctx = resolve.WithAutoInstall(ctx, false)

	var rt resolve.Runtime
	var err error
	if target != "" {
		rt, err = resolve.ActiveTargetRuntime(ctx, tcOverride, target)
	} else {
		rt, err = resolve.ActiveRuntime(ctx, tcOverride)
	}
	if err != nil {
		return envsetupData{}, queryInstallError(err)
	}

	home, err := config.Home()
	if err != nil {
		return envsetupData{}, err
	}

	return envsetupData{
		runtime: rt,
		home:    home,
		source:  envsetupSource(tcOverride, rt.Active.Source),
	}, nil
}

func envsetupSource(tcOverride string, source config.OverrideSource) string {
	if tcOverride != "" {
		return "argument"
	}
	switch source {
	case config.SourceEnv:
		return "env"
	case config.SourceOverride:
		return "override"
	case config.SourceToolchainFile:
		return "toolchain-file"
	case config.SourceDefault:
		return "default"
	default:
		return "unknown"
	}
}

func jsonStrings(s []string) []string {
	return append(make([]string, 0, len(s)), s...)
}

func envsetupResultFromData(data envsetupData, baseEnv []string) envsetupJSONResult {
	contributed := data.runtime.Contributions(baseEnv)
	libraryKey := contributed.LibraryPathKey
	var libraryKeyPtr *string
	if libraryKey != "" {
		libraryKeyPtr = &libraryKey
	}

	return envsetupJSONResult{
		SchemaVersion: 1,
		Toolchain: envsetupToolchainJSON{
			Name:       data.runtime.Active.Name,
			Root:       data.runtime.Active.Dir,
			Source:     data.source,
			Targets:    jsonStrings(data.runtime.Active.Targets),
			Components: jsonStrings(data.runtime.Active.Components),
		},
		CJV: envsetupCJVJSON{
			Home: data.home,
			Bin:  data.runtime.CjvBinDir,
		},
		Env: envsetupEnvironmentJSON{
			Vars: contributed.Vars,
			Path: envsetupPathJSON{
				Prepend: jsonStrings(contributed.PathPrepend),
				Append:  jsonStrings(contributed.PathAppend),
			},
			LibraryPath: envsetupLibraryPathJSON{
				Key:     libraryKeyPtr,
				Prepend: jsonStrings(contributed.LibraryPathPrepend),
			},
		},
	}
}

func (c *runCmd) envsetupRunJSON(cmd *cobra.Command, args []string, target string) error {
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	tcOverride, _ := extractPlusToolchain(args)
	if tcOverride == "" {
		tcOverride = c.app.selector
	}

	data, err := loadEnvsetupData(ctx, tcOverride, target)
	if err != nil {
		return err
	}
	return c.app.output.renderJSON(cmdOut(cmd), envsetupResultFromData(data, os.Environ()))
}

func envsetupRunWithShell(cmd *cobra.Command, args []string, shellFlag, target string) error {
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}

	tcOverride, _ := extractPlusToolchain(args)

	var shellType env.ShellType
	if shellFlag != "" {
		st, err := env.ParseShellFlag(shellFlag)
		if err != nil {
			return err
		}
		shellType = st
	} else {
		st, detected := env.DetectShell()
		if !detected {
			_, _ = fmt.Fprintln(cmd.ErrOrStderr(), i18n.T("EnvsetupShellFallback", nil))
		}
		shellType = st
	}

	data, err := loadEnvsetupData(ctx, tcOverride, target)
	if err != nil {
		return err
	}

	output := data.runtime.ShellScript(os.Environ(), shellType)
	_, _ = fmt.Fprint(cmdOut(cmd), output)
	return nil
}
