package lifecycle

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/Zxilly/cjv/internal/component"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/dist"
	"github.com/Zxilly/cjv/internal/fsops"
	sdktarget "github.com/Zxilly/cjv/internal/target"
	"github.com/Zxilly/cjv/internal/toolchain"
)

const (
	DefaultHistoryRetention = 2
	historyFormatVersion    = 1
	historyManifestName     = "snapshot.json"
	historyTimeFormat       = "20060102T150405.000000000Z"
)

// HistoryEntry describes one independent, complete previous tracking group.
type HistoryEntry struct {
	FormatVersion int             `json:"format_version"`
	ID            string          `json:"id"`
	Toolchain     string          `json:"toolchain"`
	HostTuple     string          `json:"host_tuple"`
	CreatedAt     time.Time       `json:"created_at"`
	Members       []HistoryMember `json:"members"`
}

type HistoryMember struct {
	Name    string        `json:"name"`
	Release string        `json:"release"`
	Tuple   string        `json:"tuple,omitempty"`
	SHA256  string        `json:"sha256,omitempty"`
	Roots   []HistoryRoot `json:"roots"`
}

type HistoryRoot struct {
	Kind   string `json:"kind"`
	SHA256 string `json:"sha256"`
}

type InvalidHistory struct {
	Toolchain string `json:"toolchain"`
	ID        string `json:"id"`
	Error     string `json:"error"`
}

type HistoryReport struct {
	Snapshots []HistoryEntry   `json:"snapshots"`
	Invalid   []InvalidHistory `json:"invalid_snapshots,omitempty"`
}

type RollbackResult struct {
	SchemaVersion    int      `json:"schema_version"`
	Toolchain        string   `json:"toolchain"`
	Snapshot         string   `json:"snapshot"`
	Members          []string `json:"members"`
	PreviousSnapshot string   `json:"previous_snapshot,omitempty"`
}

type preparedHistory struct {
	entry   HistoryEntry
	path    string
	staging string
}

func (s *preparedHistory) cleanup() {
	if s != nil && s.staging != "" {
		_ = fsops.RemoveAllRetry(s.staging)
	}
}

func (m HistoryMember) installation() toolchain.Installation {
	return toolchain.Installation{Release: m.Release, Tuple: m.Tuple, SHA256: m.SHA256}
}

// ListHistory returns readable snapshot metadata, newest first within each
// tracking group.
func ListHistory(ctx context.Context, name string) ([]HistoryEntry, error) {
	report, err := InspectHistory(ctx, name)
	return report.Snapshots, err
}

// InspectHistory returns usable snapshots alongside any damaged snapshot entries.
func InspectHistory(ctx context.Context, name string) (HistoryReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	home, err := config.Home()
	if err != nil {
		return HistoryReport{}, err
	}
	if name != "" {
		name, err = historyIdentity(name)
		if err != nil {
			return HistoryReport{}, err
		}
	}
	return inspectHistoryAt(ctx, home, name)
}

func historyIdentity(input string) (string, error) {
	name, err := toolchain.ParseToolchainName(input)
	if err != nil || name.IsCustom() || name.Channel == toolchain.UnknownChannel || name.Version != "" || name.Target != "" {
		return "", fmt.Errorf("history requires a tracking host toolchain, got %q", input)
	}
	if dir, err := toolchain.FindInstalled(name); err == nil {
		return filepath.Base(dir), nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return name.String(), nil
}

func historyOwnerDir(home, owner string, create bool) (string, error) {
	histRoot := filepath.Join(home, config.HistorySubdir)
	if create {
		if err := os.MkdirAll(histRoot, 0o755); err != nil {
			return "", err
		}
	}
	if err := checkRealDir(histRoot); err != nil {
		return "", err
	}
	if owner == "" {
		return histRoot, nil
	}
	parsed, err := toolchain.ParseToolchainName(owner)
	if err != nil || parsed.IsCustom() || parsed.Channel == toolchain.UnknownChannel || parsed.Version != "" || parsed.Target != "" || parsed.String() != owner {
		return "", fmt.Errorf("invalid history owner %q", owner)
	}
	ownerDir := filepath.Join(histRoot, owner)
	if create {
		if err := os.MkdirAll(ownerDir, 0o755); err != nil {
			return "", err
		}
	}
	if err := checkRealDir(ownerDir); err != nil {
		return "", err
	}
	return ownerDir, nil
}

func checkRealDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || fsops.IsLink(info) {
		return fmt.Errorf("history directory %s must not be a file or link", path)
	}
	return nil
}

func inspectHistoryAt(ctx context.Context, home, name string) (HistoryReport, error) {
	result := HistoryReport{Snapshots: []HistoryEntry{}}
	histRoot, err := historyOwnerDir(home, "", false)
	if errors.Is(err, os.ErrNotExist) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	owners := []string{name}
	if name == "" {
		owners = nil
		entries, err := os.ReadDir(histRoot)
		if err != nil {
			return result, err
		}
		for _, entry := range entries {
			parsed, parseErr := toolchain.ParseToolchainName(entry.Name())
			if parseErr == nil && !parsed.IsCustom() && parsed.Channel != toolchain.UnknownChannel && parsed.Version == "" && parsed.Target == "" {
				owners = append(owners, entry.Name())
			}
		}
		slices.Sort(owners)
	}
	for _, owner := range owners {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		ownerDir, err := historyOwnerDir(home, owner, false)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return result, err
		}
		entries, err := os.ReadDir(ownerDir)
		if err != nil {
			return result, err
		}
		var group []HistoryEntry
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return result, err
			}
			if !config.IsHistoryID(entry.Name()) {
				continue
			}
			snapshot, err := readHistoryEntry(home, owner, entry.Name())
			if err != nil {
				result.Invalid = append(result.Invalid, InvalidHistory{Toolchain: owner, ID: entry.Name(), Error: err.Error()})
				continue
			}
			group = append(group, snapshot)
		}
		slices.SortFunc(group, func(a, b HistoryEntry) int { return strings.Compare(b.ID, a.ID) })
		result.Snapshots = append(result.Snapshots, group...)
	}
	slices.SortFunc(result.Invalid, func(a, b InvalidHistory) int {
		if a.Toolchain != b.Toolchain {
			return strings.Compare(a.Toolchain, b.Toolchain)
		}
		return strings.Compare(b.ID, a.ID)
	})
	return result, nil
}

// PruneHistory keeps the newest keep entries per selected tracking host.
func PruneHistory(ctx context.Context, name string, keep int) (int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if keep < 0 {
		return 0, errors.New("history retention must be nonnegative")
	}
	if name != "" {
		var err error
		name, err = historyIdentity(name)
		if err != nil {
			return 0, err
		}
	}
	home, err := config.Home()
	if err != nil {
		return 0, err
	}
	if _, err := os.Stat(home); errors.Is(err, os.ErrNotExist) {
		return 0, nil
	} else if err != nil {
		return 0, err
	}
	lock, err := toolchain.LockHome(ctx)
	if err != nil {
		return 0, err
	}
	defer lock.Close() //nolint:errcheck
	if err := lock.Recover(); err != nil {
		return 0, err
	}
	return pruneHistoryLocked(ctx, home, name, keep)
}

func pruneHistoryLocked(ctx context.Context, home, name string, keep int) (int, error) {
	report, err := inspectHistoryAt(ctx, home, name)
	if err != nil {
		return 0, err
	}
	entries := report.Snapshots
	if keep == 0 {
		for _, invalid := range report.Invalid {
			entries = append(entries, HistoryEntry{Toolchain: invalid.Toolchain, ID: invalid.ID})
		}
	}
	seen := make(map[string]int)
	removed := 0
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return removed, err
		}
		seen[entry.Toolchain]++
		if seen[entry.Toolchain] <= keep {
			continue
		}
		ownerDir, err := historyOwnerDir(home, entry.Toolchain, false)
		if err != nil {
			return removed, err
		}
		src := filepath.Join(ownerDir, entry.ID)
		staging := filepath.Join(ownerDir, entry.ID+config.StagingSuffix)
		if _, err := os.Lstat(staging); err == nil {
			return removed, fmt.Errorf("history cleanup path %s already exists", staging)
		} else if !errors.Is(err, os.ErrNotExist) {
			return removed, err
		}
		if err := fsops.RenameRetry(src, staging); err != nil {
			return removed, err
		}
		if err := fsops.RemoveAllRetry(staging); err != nil {
			return removed, err
		}
		removed++
	}
	return removed, nil
}

func readHistoryEntry(home, owner, id string) (HistoryEntry, error) {
	var entry HistoryEntry
	if !config.IsHistoryID(id) {
		return entry, fmt.Errorf("invalid history snapshot identifier %q", id)
	}
	ownerDir, err := historyOwnerDir(home, owner, false)
	if err != nil {
		return entry, err
	}
	snapDir := filepath.Join(ownerDir, id)
	if err := checkRealDir(snapDir); err != nil {
		return entry, err
	}
	manifestPath := filepath.Join(snapDir, historyManifestName)
	info, err := os.Lstat(manifestPath)
	if err != nil {
		return entry, err
	}
	if !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return entry, errors.New("history metadata must be a regular file no larger than 1 MiB")
	}
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		return entry, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&entry); err != nil {
		return entry, err
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return entry, errors.New("history metadata contains trailing data")
	}
	return entry, validateHistoryEntry(entry, owner, id)
}

func validateHistoryEntry(entry HistoryEntry, owner, id string) error {
	if entry.FormatVersion != historyFormatVersion || entry.ID != id || entry.Toolchain != owner || entry.CreatedAt.IsZero() || !strings.HasPrefix(id, entry.CreatedAt.UTC().Format(historyTimeFormat)+"-") {
		return errors.New("invalid history metadata version, identity or timestamp")
	}
	host, err := sdktarget.ParseIdentity(entry.HostTuple)
	if err != nil || host.IsTargetVariant() || host.Tuple() != entry.HostTuple {
		return errors.New("invalid history host platform")
	}
	if len(entry.Members) == 0 || len(entry.Members) > 128 || entry.Members[0].Name != owner {
		return errors.New("history must contain its tracking host first")
	}
	ownerName, _ := toolchain.ParseToolchainName(owner)
	if ownerName.Host != "" && ownerName.Host != entry.HostTuple {
		return errors.New("history owner has an inconsistent platform")
	}
	seen := make(map[string]bool, len(entry.Members))
	for i, member := range entry.Members {
		name, nameErr := toolchain.ParseToolchainName(member.Name)
		release, releaseErr := toolchain.ParseToolchainName(member.Release)
		if nameErr != nil || releaseErr != nil || name.String() != member.Name || name.IsCustom() || name.Version != "" || name.Channel != ownerName.Channel || seen[member.Name] || release.IsCustom() || release.Version == "" || release.Channel != name.Channel || release.Host != name.Host || release.Target != name.Target {
			return fmt.Errorf("invalid history member %q", member.Name)
		}
		seen[member.Name] = true
		tuple := entry.HostTuple
		if i > 0 {
			if name.Host != "" || !strings.HasPrefix(name.Target, entry.HostTuple+"-") {
				return fmt.Errorf("history member %s belongs to a different host", member.Name)
			}
			tuple = name.Target
		}
		if member.Tuple != "" && member.Tuple != tuple {
			return fmt.Errorf("history member %s has an inconsistent platform", member.Name)
		}
		if member.SHA256 != "" && !validHistoryArtifactChecksum(member.SHA256) {
			return errors.New("invalid history artifact checksum")
		}
		kinds := make(map[string]bool, len(member.Roots))
		for _, root := range member.Roots {
			if (root.Kind != "sdk" && root.Kind != "docs" && root.Kind != "stdx") || kinds[root.Kind] || !validHistoryDigest(root.SHA256) {
				return errors.New("invalid or duplicate history content root")
			}
			kinds[root.Kind] = true
		}
		if !kinds["sdk"] {
			return errors.New("history member has no SDK payload")
		}
	}
	return nil
}

func validHistoryDigest(value string) bool {
	return validHistoryArtifactChecksum(value) && strings.ToLower(value) == value
}

func validHistoryArtifactChecksum(value string) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == 32
}

func historyRoots(base, name string) component.Roots {
	return component.Roots{
		TcDir:   filepath.Join(base, "sdk", name),
		DocsDir: filepath.Join(base, "docs", name),
		StdxDir: filepath.Join(base, "stdx", name),
	}
}

func historyRootPaths(roots component.Roots) [][2]string {
	return [][2]string{{"sdk", roots.TcDir}, {"docs", roots.DocsDir}, {"stdx", roots.StdxDir}}
}

func prepareHistorySnapshot(ctx context.Context, home, owner, hostTuple string, members []*groupMember) (_ *preparedHistory, retErr error) {
	ownerDir, err := historyOwnerDir(home, owner, true)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return nil, err
	}
	id := now.Format(historyTimeFormat) + "-" + hex.EncodeToString(suffix[:])
	snapshot := &preparedHistory{
		entry: HistoryEntry{
			FormatVersion: historyFormatVersion,
			ID:            id,
			Toolchain:     owner,
			HostTuple:     hostTuple,
			CreatedAt:     now,
			Members:       []HistoryMember{},
		},
		path:    filepath.Join(ownerDir, id),
		staging: filepath.Join(ownerDir, id+config.StagingSuffix),
	}
	if err := os.Mkdir(snapshot.staging, 0o755); err != nil {
		return nil, err
	}
	defer func() {
		if retErr != nil {
			_ = fsops.RemoveAllRetry(snapshot.staging)
		}
	}()

	for _, member := range members {
		if member.installed.record == nil {
			continue
		}
		current, err := component.RootsFor(member.identity)
		if err != nil {
			return nil, err
		}
		stored := historyRoots(snapshot.staging, member.identity)
		materialize := make(map[string]bool)
		for _, intent := range member.installed.intents {
			if intent.Source == "" {
				continue
			}
			spec, err := component.SpecFor(intent.Name)
			if err != nil {
				return nil, err
			}
			for _, child := range spec.LinkChildren {
				materialize[filepath.Join(spec.InstallRoot(current), child)] = true
			}
		}
		for i, pair := range historyRootPaths(current) {
			if _, err := os.Lstat(pair[1]); errors.Is(err, os.ErrNotExist) && i > 0 {
				continue
			} else if err != nil {
				return nil, err
			}
			if err := copyHistoryTree(ctx, pair[1], historyRootPaths(stored)[i][1], materialize); err != nil {
				return nil, fmt.Errorf("snapshot %s %s: %w", member.identity, pair[0], err)
			}
		}
		for _, intent := range member.installed.intents {
			if intent.Source == "" {
				continue
			}
			spec, _ := component.SpecFor(intent.Name)
			var files []string
			for _, child := range spec.LinkChildren {
				base := spec.InstallRoot(stored)
				err := filepath.WalkDir(filepath.Join(base, child), func(path string, item fs.DirEntry, err error) error {
					if err != nil {
						return err
					}
					if item.IsDir() {
						return nil
					}
					rel, err := filepath.Rel(base, path)
					if err != nil {
						return err
					}
					files = append(files, filepath.ToSlash(rel))
					return nil
				})
				if err != nil {
					return nil, err
				}
			}
			if err := component.WriteManifest(stored.TcDir, intent.Name, files); err != nil {
				return nil, err
			}
		}
		record := member.installed.record
		entry := HistoryMember{
			Name:    member.identity,
			Release: record.Release,
			Tuple:   record.Tuple,
			SHA256:  record.SHA256,
			Roots:   []HistoryRoot{},
		}
		for _, pair := range historyRootPaths(stored) {
			if _, err := os.Lstat(pair[1]); errors.Is(err, os.ErrNotExist) {
				continue
			} else if err != nil {
				return nil, err
			}
			digest, err := historyTreeDigest(ctx, pair[1])
			if err != nil {
				return nil, err
			}
			entry.Roots = append(entry.Roots, HistoryRoot{Kind: pair[0], SHA256: digest})
		}
		snapshot.entry.Members = append(snapshot.entry.Members, entry)
	}
	if err := validateHistoryEntry(snapshot.entry, owner, id); err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(snapshot.entry, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := fsops.WriteFileAtomic(filepath.Join(snapshot.staging, historyManifestName), append(data, '\n'), 0o644); err != nil {
		return nil, err
	}
	return snapshot, nil
}

// RollbackHistory restores a complete tracking group without network access,
// retaining its current payload as a new snapshot before publication.
func RollbackHistory(ctx context.Context, name, id string, opts Options) (RollbackResult, error) {
	result := RollbackResult{SchemaVersion: 1, Members: []string{}}
	if ctx == nil {
		ctx = context.Background()
	}
	owner, err := historyIdentity(name)
	if err != nil {
		return result, err
	}
	home, err := config.Home()
	if err != nil {
		return result, err
	}
	downloads, err := config.DownloadsDir()
	if err != nil {
		return result, err
	}
	preparation, err := dist.BeginPreparation(ctx, downloads)
	if err != nil {
		return result, err
	}
	defer preparation.Close() //nolint:errcheck

	lock, err := toolchain.LockHome(ctx)
	if err != nil {
		return result, err
	}
	defer lock.Close() //nolint:errcheck
	if err := lock.Recover(); err != nil {
		return result, err
	}
	if id == "" {
		report, err := inspectHistoryAt(ctx, home, owner)
		if err != nil {
			return result, err
		}
		if len(report.Invalid) > 0 && (len(report.Snapshots) == 0 || report.Invalid[0].ID > report.Snapshots[0].ID) {
			invalid := report.Invalid[0]
			return result, fmt.Errorf("latest history snapshot %s is invalid: %s; inspect history and select a valid snapshot ID explicitly", invalid.ID, invalid.Error)
		}
		if len(report.Snapshots) == 0 {
			return result, fmt.Errorf("no history for toolchain %s", owner)
		}
		id = report.Snapshots[0].ID
	}
	entry, err := readHistoryEntry(home, owner, id)
	if err != nil {
		return result, err
	}
	base := filepath.Join(home, config.HistorySubdir, owner, id)
	stage, err := prepareHistoryRollback(ctx, preparation, base, entry)
	if err != nil {
		return result, err
	}

	parsed, _ := toolchain.ParseToolchainName(owner)
	tracked, err := trackedGroupTargets(parsed.Channel, entry.HostTuple, true)
	if err != nil {
		return result, err
	}
	currentNames := append([]string{owner}, tracked...)
	var current []*groupMember
	for _, currentName := range currentNames {
		member, err := snapshotGroupMember(currentName)
		if err != nil {
			return result, err
		}
		if member.installed.record != nil {
			current = append(current, member)
		}
	}
	if len(current) > 0 && current[0].identity == owner {
		opts.history, err = prepareHistorySnapshot(ctx, home, owner, entry.HostTuple, current)
		if err != nil {
			if opts.history != nil {
				opts.history.cleanup()
			}
			return result, err
		}
		result.PreviousSnapshot = opts.history.entry.ID
	}

	identities := make([]string, 0, len(entry.Members)+len(tracked))
	var publications []toolchainPublication
	for _, member := range entry.Members {
		identities = append(identities, member.Name)
		from := historyRoots(stage, member.Name)
		to, err := component.RootsFor(member.Name)
		if err != nil {
			return result, err
		}
		publications = append(publications, toolchainPublication{
			identity: member.Name,
			roots:    toolchainRoots(from, to),
		})
	}
	for _, currentName := range tracked {
		if slices.Contains(identities, currentName) {
			continue
		}
		identities = append(identities, currentName)
		to, err := component.RootsFor(currentName)
		if err != nil {
			return result, err
		}
		publications = append(publications, toolchainPublication{
			identity: currentName,
			roots:    toolchainRoots(component.Roots{}, to),
			removed:  true,
		})
	}

	publishErr := publishPrepared(ctx, home, publications, nil, opts)
	if opts.history != nil {
		opts.history.cleanup()
	}
	if publishErr != nil {
		return result, publishErr
	}
	preparation.Complete()
	if _, err := pruneHistoryLocked(ctx, home, owner, DefaultHistoryRetention); err != nil {
		slog.Warn("could not prune toolchain history", "toolchain", owner, "error", err)
	}
	result.Toolchain, result.Snapshot = owner, id
	for _, member := range entry.Members {
		result.Members = append(result.Members, member.Name)
	}
	return result, nil
}

func prepareHistoryRollback(ctx context.Context, preparation *dist.Preparation, base string, entry HistoryEntry) (string, error) {
	if err := verifyHistoryPayload(ctx, base, entry); err != nil {
		return "", err
	}
	stage, err := preparation.TempDir(".cjv-rollback-*")
	if err != nil {
		return "", err
	}
	for _, member := range entry.Members {
		from, to := historyRoots(base, member.Name), historyRoots(stage, member.Name)
		for i, pair := range historyRootPaths(from) {
			if !slices.ContainsFunc(member.Roots, func(root HistoryRoot) bool { return root.Kind == pair[0] }) {
				continue
			}
			if err := copyHistoryTree(ctx, pair[1], historyRootPaths(to)[i][1], nil); err != nil {
				return "", err
			}
		}
	}
	return stage, nil
}

func verifyHistoryPayload(ctx context.Context, base string, entry HistoryEntry) error {
	for _, member := range entry.Members {
		roots := historyRoots(base, member.Name)
		for _, root := range member.Roots {
			if err := checkRealDir(filepath.Join(base, root.Kind)); err != nil {
				return err
			}
			var path string
			for _, pair := range historyRootPaths(roots) {
				if pair[0] == root.Kind {
					path = pair[1]
				}
			}
			digest, err := historyTreeDigest(ctx, path)
			if err != nil {
				return err
			}
			if digest != root.SHA256 {
				return fmt.Errorf("history checksum mismatch for %s %s", member.Name, root.Kind)
			}
		}
		record, err := toolchain.ReadInstallation(roots.TcDir)
		if err != nil {
			return err
		}
		if record != member.installation() {
			return fmt.Errorf("history installation record mismatch for %s", member.Name)
		}
		tuple := member.Tuple
		if tuple == "" {
			name, _ := toolchain.ParseToolchainName(member.Name)
			tuple = name.Target
			if tuple == "" {
				tuple = entry.HostTuple
			}
		}
		if err := validateInstallation(roots.TcDir, tuple); err != nil {
			return fmt.Errorf("history %s: %w", member.Name, err)
		}
		if _, err := component.InstalledIntents(roots); err != nil {
			return err
		}
	}
	return nil
}

var osSymlink = os.Symlink

func copyHistoryTree(ctx context.Context, source, dest string, materialize map[string]bool) error {
	if err := checkRealDir(source); err != nil {
		return err
	}
	var directories []struct {
		path string
		mode os.FileMode
	}
	if err := filepath.WalkDir(source, func(path string, item fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		to := filepath.Join(dest, rel)
		info, err := item.Info()
		if err != nil {
			return err
		}
		if fsops.IsLink(info) {
			if materialize[path] {
				resolved, err := filepath.EvalSymlinks(path)
				if err != nil {
					return err
				}
				return copyHistoryTree(ctx, resolved, to, nil)
			}
			link, err := safeHistoryLink(source, path)
			if err != nil {
				return err
			}
			if err := osSymlink(link, to); err != nil {
				if runtime.GOOS != "windows" {
					return err
				}
				resolved, rErr := filepath.EvalSymlinks(path)
				if rErr != nil {
					return err
				}
				rInfo, sErr := os.Stat(resolved)
				if sErr != nil {
					return err
				}
				if rInfo.IsDir() {
					return copyHistoryTree(ctx, resolved, to, nil)
				}
				if !rInfo.Mode().IsRegular() {
					return err
				}
				return copyHistoryRegularFile(ctx, resolved, to, rInfo.Mode())
			}
			return nil
		}
		if item.IsDir() {
			if err := os.MkdirAll(to, 0o700); err != nil {
				return err
			}
			if err := os.Chmod(to, 0o700); err != nil {
				return err
			}
			directories = append(directories, struct {
				path string
				mode os.FileMode
			}{to, info.Mode()})
			return nil
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("unsupported history file: %s", path)
		}
		return copyHistoryRegularFile(ctx, path, to, info.Mode())
	}); err != nil {
		return err
	}
	for i := len(directories) - 1; i >= 0; i-- {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := os.Chmod(directories[i].path, directories[i].mode); err != nil {
			return err
		}
	}
	return nil
}

func copyHistoryRegularFile(ctx context.Context, path, to string, mode os.FileMode) error {
	in, err := os.Open(path)
	if err != nil {
		return err
	}
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		_ = in.Close()
		return err
	}
	_, copyErr := fsops.CopyContext(ctx, out, in)
	if copyErr == nil {
		copyErr = out.Chmod(mode)
	}
	return errors.Join(copyErr, out.Close(), in.Close())
}

func safeHistoryLink(root, path string) (string, error) {
	link, err := os.Readlink(path)
	if err != nil {
		return "", err
	}
	if filepath.IsAbs(link) {
		return "", fmt.Errorf("history link must be relative: %s", path)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(resolvedRoot, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("history link leaves its content root: %s", path)
	}
	return link, nil
}

func historyTreeDigest(ctx context.Context, root string) (string, error) {
	if err := checkRealDir(root); err != nil {
		return "", err
	}
	hash := sha256.New()
	err := filepath.WalkDir(root, func(path string, item fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		info, err := item.Info()
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(hash, "%s\x00%d\x00", filepath.ToSlash(rel), info.Mode())
		if fsops.IsLink(info) {
			link, err := safeHistoryLink(root, path)
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintf(hash, "%s\x00", link)
			return nil
		}
		if item.IsDir() {
			return nil
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("unsupported history file: %s", path)
		}
		_, _ = fmt.Fprintf(hash, "%d\x00", info.Size())
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		_, copyErr := fsops.CopyContext(ctx, hash, file)
		return errors.Join(copyErr, file.Close())
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
