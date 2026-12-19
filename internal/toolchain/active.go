package toolchain

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/config"
)

// SplitPlusSelector splits an optional leading "+toolchain" selector from args.
func SplitPlusSelector(args []string) (name string, rest []string, present bool) {
	if len(args) > 0 && strings.HasPrefix(args[0], "+") {
		return args[0][1:], args[1:], true
	}
	return "", args, false
}

// FindActiveDir parses rawName, rejects target variants, and locates the installed directory.
func FindActiveDir(rawName string) (dir, displayName string, parsed ToolchainName, err error) {
	if filepath.IsAbs(rawName) {
		info, err := os.Stat(rawName)
		if err != nil {
			return "", rawName, ToolchainName{Custom: rawName}, err
		}
		if !info.IsDir() {
			return "", rawName, ToolchainName{}, fmt.Errorf("toolchain path %s is not a directory", rawName)
		}
		return filepath.Clean(rawName), rawName, ToolchainName{Custom: rawName}, nil
	}
	parsed, err = ParseActiveName(rawName)
	if err != nil {
		return "", rawName, parsed, err
	}

	found, findErr := FindInstalled(parsed)
	if findErr != nil {
		if !errors.Is(findErr, os.ErrNotExist) {
			return "", rawName, parsed, findErr
		}
		return "", rawName, parsed, &cjverr.ToolchainNotInstalledError{Name: rawName}
	}
	return found, filepath.Base(found), parsed, nil
}

// ParseActiveName validates a named host toolchain, rejecting target variants.
func ParseActiveName(rawName string) (ToolchainName, error) {
	parsed, err := ParseToolchainName(rawName)
	if err != nil {
		return parsed, err
	}
	if parsed.Target != "" {
		hostName := ToolchainName{Channel: parsed.Channel, Version: parsed.Version}.String()
		return parsed, fmt.Errorf("target variant %q cannot be used as the active toolchain; use host toolchain %q and configure targets instead", rawName, hostName)
	}
	return parsed, nil
}

// PrepareActive locates a valid active host on a lock-free read-only fast path
// once layout migration is complete. Only misses, unmigrated legacy homes, or
// explicit automatic installation take the home mutation lock.
func PrepareActive(ctx context.Context, rawName string, install func(context.Context) error) (dir, displayName string, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return "", rawName, err
	}

	if homeReadyForFastPath() {
		dir, displayName, _, err = lookupAndValidateActive(rawName)
		if err == nil {
			return dir, displayName, nil
		}
	}

	dir, displayName, parsed, err := recoverAndLookupActive(ctx, rawName)
	var missing *cjverr.ToolchainNotInstalledError
	if install == nil || !errors.As(err, &missing) || parsed.IsCustom() {
		return dir, displayName, err
	}
	if err := install(ctx); err != nil {
		return "", rawName, err
	}
	if homeReadyForFastPath() {
		dir, displayName, _, err = lookupAndValidateActive(rawName)
		if err == nil {
			return dir, displayName, nil
		}
	}
	dir, displayName, _, err = recoverAndLookupActive(ctx, rawName)
	return dir, displayName, err
}

func recoverAndLookupActive(ctx context.Context, rawName string) (dir, displayName string, parsed ToolchainName, err error) {
	if !homeExists() {
		return lookupAndValidateActive(rawName)
	}
	lock, lockErr := LockHome(ctx)
	if lockErr != nil {
		return "", rawName, ToolchainName{}, lockErr
	}
	defer lock.Close() //nolint:errcheck
	if recErr := lock.Recover(); recErr != nil {
		return "", rawName, ToolchainName{}, recErr
	}
	if migErr := lock.MigrateLegacy(); migErr != nil {
		return "", rawName, ToolchainName{}, migErr
	}
	return lookupAndValidateActive(rawName)
}

func homeReadyForFastPath() bool {
	home, err := config.Home()
	if err != nil {
		return false
	}
	if _, err := os.Stat(filepath.Join(home, layoutV2Marker)); err != nil {
		return false
	}
	_, txErr := os.Lstat(filepath.Join(home, lifecycleTxName))
	return errors.Is(txErr, os.ErrNotExist)
}

func homeExists() bool {
	home, err := config.Home()
	if err != nil {
		return false
	}
	_, err = os.Stat(home)
	return err == nil
}

func lookupAndValidateActive(rawName string) (dir, displayName string, parsed ToolchainName, err error) {
	dir, displayName, parsed, err = FindActiveDir(rawName)
	if err != nil {
		return dir, displayName, parsed, err
	}
	if parsed.IsCustom() {
		info, err := os.Stat(dir)
		if err != nil {
			return "", displayName, parsed, err
		}
		if !info.IsDir() {
			return "", displayName, parsed, fmt.Errorf("toolchain path %s is not a directory", dir)
		}
	} else if _, err := ReadInstallation(dir); err != nil {
		return "", displayName, parsed, err
	}
	return dir, displayName, parsed, nil
}

// SelectActive applies selector precedence while retaining project targets and components.
func SelectActive(settings *config.Settings, settingsErr error, override string) (config.ToolchainConfig, error) {
	if override != "" {
		return config.ToolchainConfig{Name: override}, nil
	}
	if name := os.Getenv(config.EnvToolchain); name != "" {
		return config.ToolchainConfig{Name: name, Source: config.SourceEnv}, nil
	}
	if settingsErr != nil {
		return config.ToolchainConfig{}, settingsErr
	}
	cwd, err := os.Getwd()
	if err != nil {
		return config.ToolchainConfig{}, fmt.Errorf("failed to get working directory: %w", err)
	}
	return config.ResolveToolchainConfig(settings, cwd)
}

func ResolveActiveToolchain() (tcDir string, tcName string, source config.OverrideSource, err error) {
	return InspectActive(context.Background(), "")
}

func InspectActive(ctx context.Context, override string) (tcDir string, tcName string, source config.OverrideSource, err error) {
	_, settings, settingsErr := config.LoadDefaultSettings()
	selected, err := SelectActive(settings, settingsErr, override)
	if err != nil {
		return "", "", 0, err
	}
	rawName, source := selected.Name, selected.Source

	dir, displayName, err := PrepareActive(ctx, rawName, nil)
	if err != nil {
		var notInstalled *cjverr.ToolchainNotInstalledError
		if !errors.As(err, &notInstalled) {
			return "", displayName, source, fmt.Errorf("toolchain %q (from %s): %w", rawName, source, err)
		}
		return "", displayName, source, err
	}
	return dir, displayName, source, nil
}
