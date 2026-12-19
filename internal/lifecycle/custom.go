package lifecycle

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/component"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/dist"
	"github.com/Zxilly/cjv/internal/fsops"
	"github.com/Zxilly/cjv/internal/i18n"
	"github.com/Zxilly/cjv/internal/progress"
	"github.com/Zxilly/cjv/internal/sdktools"
	"github.com/Zxilly/cjv/internal/toolchain"
)

// InstallToolchainFromURL downloads an SDK archive from url and materializes it
// as a custom-named toolchain owned by cjv.
func InstallToolchainFromURL(ctx context.Context, name, url, sha256 string, force, noStdx bool, opts Options) error {
	parsed, err := toolchain.ParseToolchainName(name)
	if err != nil {
		return err
	}
	name = parsed.String()
	return installLinkedToolchain(ctx, name, force, noStdx, opts, func(ctx context.Context, preparation *dist.Preparation) (string, error) {
		opts.emit(progress.Event{Kind: progress.LinkDownloadingURL, Subject: url})
		return preparation.Download(ctx, url, sha256, name, opts.sink())
	})
}

// InstallToolchainFromZip materializes a cjv-owned toolchain from a local
// archive file without moving or deleting the user's archive.
func InstallToolchainFromZip(ctx context.Context, name, archivePath, sha256 string, force, noStdx bool, opts Options) error {
	parsed, err := toolchain.ParseToolchainName(name)
	if err != nil {
		return err
	}
	name = parsed.String()
	return installLinkedToolchain(ctx, name, force, noStdx, opts, func(ctx context.Context, _ *dist.Preparation) (string, error) {
		opts.emit(progress.Event{Kind: progress.LinkUsingArchive, Subject: archivePath})
		if err := dist.VerifyArchiveContext(ctx, archivePath, sha256); err != nil {
			return "", err
		}
		return archivePath, nil
	})
}

// LinkToolchainDir references a user-owned SDK directory as a custom toolchain
// via symlink (or junction on Windows).
func LinkToolchainDir(ctx context.Context, name, dir string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	parsed, err := toolchain.ParseToolchainName(name)
	if err != nil {
		return err
	}
	name = parsed.String()
	if _, err := sdktools.ResolveInstalledToolBinary(dir, "cjc"); err != nil {
		return fmt.Errorf("%s: %w", i18n.T("LinkNotSDK", nil), err)
	}
	tcDir, err := config.ToolchainsDir()
	if err != nil {
		return err
	}
	lock, err := toolchain.LockHome(ctx)
	if err != nil {
		return err
	}
	defer lock.Close() //nolint:errcheck
	if err := lock.Recover(); err != nil {
		return err
	}
	linkPath := filepath.Join(tcDir, name)
	if _, err := os.Lstat(linkPath); err == nil {
		return &cjverr.ToolchainAlreadyInstalledError{Name: name}
	}
	if err := os.MkdirAll(tcDir, 0o755); err != nil {
		return err
	}
	if err := fsops.SymlinkOrJunction(dir, linkPath); err != nil {
		return fmt.Errorf("%s: %w", i18n.T("LinkCreateFailed", nil), err)
	}
	if err := finalizeInstalledToolchain(ctx); err != nil {
		_ = os.Remove(linkPath) //nolint:errcheck
		return fmt.Errorf("failed to finalize installation: %w", err)
	}
	return nil
}

func installLinkedToolchain(ctx context.Context, name string, force, noStdx bool, opts Options, fetch func(context.Context, *dist.Preparation) (string, error)) error {
	if ctx == nil {
		ctx = context.Background()
	}
	parsed, err := toolchain.ParseToolchainName(name)
	if err != nil {
		return err
	}
	name = parsed.String()
	if err := config.EnsureDirs(); err != nil {
		return err
	}
	home, err := config.Home()
	if err != nil {
		return err
	}
	tcDir, err := config.ToolchainsDir()
	if err != nil {
		return err
	}
	downloadsDir, err := config.DownloadsDir()
	if err != nil {
		return err
	}
	preparation, err := dist.BeginPreparation(ctx, downloadsDir)
	if err != nil {
		return err
	}
	defer preparation.Close() //nolint:errcheck

	destDir := filepath.Join(tcDir, name)
	lock, _, err := lockPlacement(ctx, destDir, force)
	if err != nil {
		return err
	}
	if err := lock.Close(); err != nil {
		return err
	}

	archivePath, err := fetch(ctx, preparation)
	if err != nil {
		return err
	}
	preparedRoot, err := preparation.TempDir(".cjv-stage-*")
	if err != nil {
		return err
	}
	preparedDir := filepath.Join(preparedRoot, "sdk")
	opts.emit(progress.Event{Kind: progress.Extracting})

	var innerStdx string
	extract := func() error {
		outerTmp, err := preparation.TempDir(".cjv-link-*")
		if err != nil {
			return err
		}
		if _, err := dist.ExtractFlattened(ctx, archivePath, outerTmp, false); err != nil {
			return err
		}
		innerSDK, stdx, bareSDKDir, err := locateInnerArchives(outerTmp)
		if err != nil {
			return err
		}
		innerStdx = stdx
		switch {
		case innerSDK != "":
			if err := dist.InstallSDK(ctx, innerSDK, preparedDir); err != nil {
				return err
			}
		case bareSDKDir != "":
			if err := fsops.RenameRetry(bareSDKDir, preparedDir); err != nil {
				if _, err := fsops.MoveTree(bareSDKDir, preparedDir); err != nil {
					return fmt.Errorf("failed to stage SDK: %w", err)
				}
			}
		default:
			return errors.New(i18n.T("LinkNoSDKArchive", nil))
		}
		if format := sdkBinaryFormat(preparedDir); !binaryFormatCompatible(format, runtime.GOOS) {
			return errors.New(i18n.T("LinkCrossOSUnsupported", i18n.MsgData{
				"Target": format,
				"Host":   runtime.GOOS,
			}))
		}
		return nil
	}
	if err := extract(); err != nil {
		return preparation.RejectArchive(archivePath, err)
	}
	if err := validateInstallation(preparedDir, ""); err != nil {
		return preparation.RejectArchive(archivePath, err)
	}

	lock, isReinstall, err := lockPlacement(ctx, destDir, force)
	if err != nil {
		return err
	}
	defer lock.Close() //nolint:errcheck
	if err := checkManagedParents(home); err != nil {
		return err
	}
	if err := validateDependencies(opts); err != nil {
		return err
	}

	stagingDir := config.StagingDir(destDir)
	defer fsops.RemoveAllRetry(stagingDir) //nolint:errcheck
	if err := fsops.RemoveAllRetry(stagingDir); err != nil {
		return fmt.Errorf("failed to clean staging directory: %w", err)
	}
	if err := fsops.RenameRetry(preparedDir, stagingDir); err != nil {
		if _, err := fsops.MoveTree(preparedDir, stagingDir); err != nil {
			return fmt.Errorf("failed to stage SDK: %w", err)
		}
	}
	if isReinstall {
		if err := preserveComponentMetadata(stagingDir, destDir); err != nil {
			return err
		}
	}
	if err := swapRoots(ctx, []rootChange{{source: stagingDir, destination: destDir}}, !isReinstall, func() error {
		if err := finalizeInstalledToolchain(ctx); err != nil {
			return fmt.Errorf("failed to finalize installation: %w", err)
		}
		return nil
	}, nil); err != nil {
		return err
	}
	opts.emit(progress.Event{Kind: progress.ToolchainInstalled, Toolchain: name})
	if innerStdx != "" && !noStdx {
		if err := installBundledStdx(ctx, name, innerStdx, force, opts); err != nil {
			return err
		}
	}
	preparation.Complete()
	return nil
}

func lockPlacement(ctx context.Context, destDir string, force bool) (*toolchain.HomeLock, bool, error) {
	lock, err := toolchain.LockHome(ctx)
	if err != nil {
		return nil, false, err
	}
	if err := lock.Recover(); err != nil {
		_ = lock.Close() //nolint:errcheck
		return nil, false, err
	}
	if _, err := os.Lstat(destDir); err == nil {
		if !force {
			_ = lock.Close() //nolint:errcheck
			return nil, false, &cjverr.ToolchainAlreadyInstalledError{Name: filepath.Base(destDir)}
		}
		return lock, true, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		_ = lock.Close() //nolint:errcheck
		return nil, false, fmt.Errorf("failed to stat %s: %w", destDir, err)
	}
	return lock, false, nil
}

func preserveComponentMetadata(stagingDir, installedDir string) error {
	names, err := component.ListInstalled(installedDir)
	if err != nil {
		return err
	}
	for _, name := range names {
		paths, err := component.ReadManifest(installedDir, name)
		if err != nil {
			return err
		}
		if err := component.WriteManifest(stagingDir, name, paths); err != nil {
			return err
		}
	}
	return nil
}

func installBundledStdx(ctx context.Context, name, innerStdx string, force bool, opts Options) error {
	opts.emit(progress.Event{Kind: progress.LinkInstallingStdx, Toolchain: name})
	roots, err := component.RootsFor(name)
	if err != nil {
		return err
	}
	guidance := i18n.T("LinkStdxFailedAfterSDK", i18n.MsgData{"Name": name})
	if err := component.InstallFromArchive(ctx, roots, component.Stdx, innerStdx, force); err != nil {
		return fmt.Errorf("%s: %w", guidance, err)
	}
	for _, sub := range []string{"dynamic", "static"} {
		if _, err := os.Stat(filepath.Join(roots.StdxDir, sub)); err != nil {
			_ = component.Remove(roots, component.Stdx) //nolint:errcheck
			return fmt.Errorf("%s: %s", i18n.T("LinkStdxMissingDirs", nil), guidance)
		}
	}
	return nil
}

func locateInnerArchives(outerTmp string) (innerSDK, innerStdx, bareSDKDir string, err error) {
	entries, err := os.ReadDir(outerTmp)
	if err != nil {
		return "", "", "", err
	}
	var dirs []string
	for _, e := range entries {
		nm := e.Name()
		full := filepath.Join(outerTmp, nm)
		if e.IsDir() {
			if nm == "__MACOSX" || strings.HasPrefix(nm, ".") {
				continue
			}
			dirs = append(dirs, full)
			continue
		}
		switch {
		case isArchiveName(nm, "cangjie-sdk-"):
			innerSDK = full
		case isArchiveName(nm, "cangjie-stdx-"):
			innerStdx = full
		}
	}
	if innerSDK == "" && len(dirs) == 1 {
		bareSDKDir = dirs[0]
	}
	return innerSDK, innerStdx, bareSDKDir, nil
}

func isArchiveName(name, prefix string) bool {
	if !strings.HasPrefix(name, prefix) {
		return false
	}
	lower := strings.ToLower(name)
	return strings.HasSuffix(lower, ".zip") ||
		strings.HasSuffix(lower, ".tar.gz") ||
		strings.HasSuffix(lower, ".tgz")
}

func sdkBinaryFormat(sdkDir string) string {
	for _, name := range []string{"cjc", "cjc.exe"} {
		f, err := os.Open(filepath.Join(sdkDir, "bin", name))
		if err != nil {
			continue
		}
		var hdr [4]byte
		n, _ := io.ReadFull(f, hdr[:])
		_ = f.Close() //nolint:errcheck
		if goos := formatFromMagic(hdr[:n]); goos != "" {
			return goos
		}
	}
	return ""
}

func formatFromMagic(b []byte) string {
	if len(b) >= 4 && b[0] == 0x7f && b[1] == 'E' && b[2] == 'L' && b[3] == 'F' {
		return "ELF"
	}
	if len(b) >= 2 && b[0] == 'M' && b[1] == 'Z' {
		return "PE"
	}
	if len(b) >= 4 {
		switch binary.BigEndian.Uint32(b) {
		case 0xFEEDFACE, 0xFEEDFACF, 0xCEFAEDFE, 0xCFFAEDFE, 0xCAFEBABE, 0xBEBAFECA:
			return "Mach-O"
		}
	}
	return ""
}

func binaryFormatCompatible(format, goos string) bool {
	if format == "" {
		return true
	}
	switch goos {
	case "linux", "openharmony":
		return format == "ELF"
	case "darwin":
		return format == "Mach-O"
	case "windows":
		return format == "PE"
	default:
		return false
	}
}
