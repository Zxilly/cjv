// Package selfupdate manages the installed cjv executable, its proxy tool links,
// shell environment scripts, persistent PATH entries, and binary self-updates.
// Default builds discover releases on GitHub (update_default.go); mirror builds
// discover releases on GitCode (update_mirror.go).
package selfupdate

import (
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/dist"
	"github.com/Zxilly/cjv/internal/i18n"
	"github.com/Zxilly/cjv/internal/progress"
	goversion "github.com/hashicorp/go-version"
)

// Status describes whether a build can be updated and whether it changed.
type Status string

const (
	StatusSkipped     Status = "skipped"
	StatusDevelopment Status = "dev"
	StatusUpToDate    Status = "up-to-date"
	StatusUpdated     Status = "updated"
	StatusAvailable   Status = "available"
)

const sha256HexLength = 64

// Result records the running version and the version installed after Update.
// A successful call does not imply that an update was available or applied.
type Result struct {
	CurrentVersion string `json:"-"`
	Version        string `json:"version"`
	Updated        bool   `json:"updated"`
	Status         Status `json:"status"`
}

// Text formats the human-readable summary of a self-update outcome.
func (r Result) Text() string {
	switch r.Status {
	case StatusSkipped:
		return i18n.T("MirrorNoAutoUpdate", nil)
	case StatusUpdated:
		return i18n.T("UpdateFound", i18n.MsgData{
			"Current": r.CurrentVersion,
			"Latest":  r.Version,
		}) + "\n" + i18n.T("UpdateApplied", i18n.MsgData{"Version": r.Version})
	default:
		return i18n.T("AlreadyUpToDate", i18n.MsgData{"Version": r.Version})
	}
}

// Check only fetches release metadata; it never downloads or replaces an executable.
func Check(ctx context.Context, updateURL, currentVersion string) (Result, error) {
	if updateURL == "" {
		return Result{CurrentVersion: currentVersion, Version: currentVersion, Status: StatusSkipped}, nil
	}
	if currentVersion == "dev" || currentVersion == "" {
		return Result{CurrentVersion: currentVersion, Version: currentVersion, Status: StatusDevelopment}, nil
	}
	tag, err := latestTag(ctx, updateURL)
	if err != nil {
		return Result{}, err
	}
	latest, newer, err := newerReleaseVersion(currentVersion, tag)
	if err != nil {
		return Result{}, err
	}
	status := StatusUpToDate
	if newer {
		status = StatusAvailable
	} else {
		latest = currentVersion
	}
	return Result{CurrentVersion: currentVersion, Version: latest, Status: status}, nil
}

// Update checks for and applies a self-update to the managed binary.
// The release discovery backend (GitHub vs GitCode) is selected via the `mirror`
// build tag. The release download reports its progress to sink; nil reports nothing.
func Update(ctx context.Context, updateURL, currentVersion string, sink progress.Sink) (Result, error) {
	if updateURL == "" {
		return Result{CurrentVersion: currentVersion, Version: currentVersion, Status: StatusSkipped}, nil
	}
	if currentVersion == "dev" {
		return Result{CurrentVersion: currentVersion, Version: currentVersion, Status: StatusDevelopment}, nil
	}
	return runUpdate(ctx, updateURL, currentVersion, sink)
}

// UpdateManaged locks the managed installation, recovers stale binary leftovers,
// ensures the managed binary exists, applies any available self-update, and
// refreshes proxy links and shell env scripts.
func UpdateManaged(ctx context.Context, updateURL, currentVersion string, sink progress.Sink) (Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	lock, err := LockManaged(ctx)
	if err != nil {
		return Result{}, err
	}
	defer lock.Close() //nolint:errcheck

	CleanupOldBinaries()
	if _, err := EnsureManagedExecutable(); err != nil {
		return Result{}, err
	}
	result, err := Update(ctx, updateURL, currentVersion, sink)
	if err != nil {
		return Result{}, err
	}
	// Complete proxy link and env-script refresh even if cancellation arrived
	// after the executable swap completed while we still own the lock.
	if err := Ensure(context.WithoutCancel(ctx), Policy{EnvScripts: true, ManagedLockHeld: true}); err != nil {
		return result, &cjverr.UpdateFinalizationError{
			Summary: result.Text(),
			Version: result.Version,
			Updated: result.Updated,
			Status:  string(result.Status),
			Phase:   "proxy-refresh",
			Err:     err,
		}
	}
	return result, nil
}

type releaseArtifact struct {
	AssetName   string
	BinaryName  string
	AssetURL    string
	ChecksumURL string
	Progress    progress.Sink
}

func newerReleaseVersion(currentVersion, tag string) (string, bool, error) {
	latest := strings.TrimPrefix(strings.TrimSpace(tag), "v")
	latestVersion, err := goversion.NewVersion(latest)
	if err != nil {
		return "", false, fmt.Errorf("invalid release version %q: %w", tag, err)
	}
	current, err := goversion.NewVersion(currentVersion)
	if err != nil {
		return "", false, fmt.Errorf("invalid current version %q: %w", currentVersion, err)
	}
	return latest, latestVersion.GreaterThan(current), nil
}

func releaseAssetName(binary, goos, goarch string) string {
	ext := ".tar.gz"
	if goos == "windows" {
		ext = ".zip"
	}
	return fmt.Sprintf("%s_%s_%s%s", binary, goos, goarch, ext)
}

func platformBinaryName(binary, goos string) string {
	if goos == "windows" {
		return binary + ".exe"
	}
	return binary
}

func checksumForAsset(data []byte, assetName string) (string, error) {
	for line := range strings.SplitSeq(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || strings.TrimPrefix(fields[1], "*") != assetName {
			continue
		}
		digest := strings.ToLower(fields[0])
		if len(digest) != sha256HexLength {
			return "", fmt.Errorf("invalid SHA-256 for %s", assetName)
		}
		if _, err := hex.DecodeString(digest); err != nil {
			return "", fmt.Errorf("invalid SHA-256 for %s: %w", assetName, err)
		}
		return digest, nil
	}
	return "", fmt.Errorf("checksums.txt has no entry for %s", assetName)
}

func fetchReleaseFile(ctx context.Context, rawURL string) ([]byte, error) {
	return dist.FetchMetadata(ctx, rawURL)
}

func installReleaseArtifact(ctx context.Context, artifact releaseArtifact) error {
	checksums, err := fetchReleaseFile(ctx, artifact.ChecksumURL)
	if err != nil {
		return fmt.Errorf("download checksums: %w", err)
	}
	expected, err := checksumForAsset(checksums, artifact.AssetName)
	if err != nil {
		return err
	}

	managedExe, err := ManagedExecutablePath()
	if err != nil {
		return err
	}
	tmpDir, err := os.MkdirTemp("", "cjv-self-update-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir) //nolint:errcheck

	archivePath := filepath.Join(tmpDir, filepath.Base(artifact.AssetName))
	if err := dist.DownloadFile(ctx, artifact.AssetURL, archivePath, expected, artifact.Progress); err != nil {
		return fmt.Errorf("download release asset: %w", err)
	}
	extractDir := filepath.Join(tmpDir, "extract")
	if _, err := dist.ExtractFlattened(ctx, archivePath, extractDir, true); err != nil {
		return fmt.Errorf("extract release asset: %w", err)
	}
	binaryPath := filepath.Join(extractDir, filepath.FromSlash(artifact.BinaryName))
	info, err := os.Stat(binaryPath)
	if err != nil {
		return fmt.Errorf("release binary %s: %w", artifact.BinaryName, err)
	}
	if info.IsDir() {
		return fmt.Errorf("release binary %s is a directory", artifact.BinaryName)
	}

	binary, err := os.Open(binaryPath)
	if err != nil {
		return err
	}
	defer binary.Close() //nolint:errcheck
	return applyExecutableUpdate(binary, managedExe, 0)
}
