package component

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Zxilly/cjv/internal/fsops"
)

// MetaDir holds component metadata under a hidden subdir to avoid colliding
// with SDK-managed directories.
const MetaDir = ".cjv/components"

const (
	componentsFile = "components"
	manifestPrefix = "manifest-"
)

func metaPath(tcDir string, parts ...string) string {
	all := append([]string{tcDir, MetaDir}, parts...)
	return filepath.Join(all...)
}

func manifestPath(tcDir string, name Name) string {
	return metaPath(tcDir, manifestPrefix+string(name))
}

func IsInstalled(tcDir string, name Name) bool {
	_, err := os.Stat(manifestPath(tcDir, name))
	return err == nil
}

// ListInstalled silently drops index entries whose manifest is missing.
func ListInstalled(tcDir string) ([]Name, error) {
	data, err := os.ReadFile(metaPath(tcDir, componentsFile))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []Name
	for line := range strings.SplitSeq(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		n := Name(line)
		if _, ok := specs[n]; !ok || !IsInstalled(tcDir, n) {
			continue
		}
		out = append(out, n)
	}
	slices.Sort(out)
	return out, nil
}

// ReadManifest returns paths in forward-slash form, rooted at spec.InstallRoot.
func ReadManifest(tcDir string, name Name) ([]string, error) {
	data, err := os.ReadFile(manifestPath(tcDir, name))
	if err != nil {
		return nil, err
	}
	var out []string
	for line := range strings.SplitSeq(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		out = append(out, line)
	}
	return out, nil
}

// WriteManifest writes relPaths in forward-slash form and updates the component index.
func WriteManifest(tcDir string, name Name, relPaths []string) error {
	dir := metaPath(tcDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	body := strings.Join(relPaths, "\n")
	if body != "" {
		body += "\n"
	}
	if err := fsops.WriteFileAtomic(filepath.Join(dir, manifestPrefix+string(name)), []byte(body), 0o644); err != nil {
		return err
	}
	return addToComponentsIndex(tcDir, name)
}

func addToComponentsIndex(tcDir string, name Name) error {
	current, err := readComponentsIndex(tcDir)
	if err != nil {
		return err
	}
	if slices.Contains(current, name) {
		return nil
	}
	current = append(current, name)
	slices.Sort(current)
	return writeComponentsIndex(tcDir, current)
}

func removeFromComponentsIndex(tcDir string, name Name) error {
	current, err := readComponentsIndex(tcDir)
	if err != nil {
		return err
	}
	idx := slices.Index(current, name)
	if idx < 0 {
		return nil
	}
	current = slices.Delete(current, idx, idx+1)
	return writeComponentsIndex(tcDir, current)
}

func readComponentsIndex(tcDir string) ([]Name, error) {
	data, err := os.ReadFile(metaPath(tcDir, componentsFile))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []Name
	for line := range strings.SplitSeq(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		out = append(out, Name(line))
	}
	return out, nil
}

func writeComponentsIndex(tcDir string, names []Name) error {
	dir := metaPath(tcDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var b strings.Builder
	for _, n := range names {
		b.WriteString(string(n))
		b.WriteByte('\n')
	}
	return fsops.WriteFileAtomic(filepath.Join(dir, componentsFile), []byte(b.String()), 0o644)
}

// Remove drops a component's manifest and tracked files, keeping files also
// claimed by another installed component sharing the same install root.
func Remove(roots Roots, name Name) error {
	myPaths, err := removalPaths(roots, name)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return removeFromComponentsIndex(roots.TcDir, name)
		}
		return err
	}
	if err := removePaths(roots, name, myPaths); err != nil {
		return err
	}
	if err := removeFileRetry(manifestPath(roots.TcDir, name)); err != nil {
		return err
	}
	return removeFromComponentsIndex(roots.TcDir, name)
}

func removeFileRetry(path string) error {
	return fsops.Retry(func() error {
		err := os.Remove(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil && errors.Is(err, os.ErrPermission) {
			parent := filepath.Dir(path)
			if pInfo, pErr := os.Lstat(parent); pErr == nil && pInfo.IsDir() && !fsops.IsLink(pInfo) && pInfo.Mode().Perm()&0o700 != 0o700 {
				_ = os.Chmod(parent, pInfo.Mode()|0o700) //nolint:errcheck
			}
			if info, lErr := os.Lstat(path); lErr == nil && !fsops.IsLink(info) {
				_ = os.Chmod(path, info.Mode()|0o200) //nolint:errcheck
			}
			err = os.Remove(path)
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
		}
		return err
	})
}

func removeEmptyDirBestEffort(dir string) {
	if info, err := os.Lstat(dir); err == nil && info.IsDir() && !fsops.IsLink(info) && info.Mode().Perm()&0o700 != 0o700 {
		_ = os.Chmod(dir, info.Mode()|0o700) //nolint:errcheck
	}
	_ = os.Remove(dir) //nolint:errcheck // non-empty dirs stay
}

func removePaths(roots Roots, name Name, paths []string) error {
	spec, err := SpecFor(name)
	if err != nil {
		return err
	}
	installRoot := spec.InstallRoot(roots)
	for _, rel := range paths {
		abs := filepath.Join(installRoot, filepath.FromSlash(rel))
		if err := removeFileRetry(abs); err != nil {
			return fmt.Errorf("remove %s: %w", abs, err)
		}
	}

	rootStop := filepath.Clean(installRoot)
	pruneSet := make(map[string]struct{})
	for _, rel := range paths {
		dir := filepath.Dir(filepath.Join(installRoot, filepath.FromSlash(rel)))
		for {
			clean := filepath.Clean(dir)
			if clean == rootStop {
				break
			}
			pruneSet[clean] = struct{}{}
			parent := filepath.Dir(clean)
			if parent == clean {
				break
			}
			dir = parent
		}
	}
	prune := make([]string, 0, len(pruneSet))
	for p := range pruneSet {
		prune = append(prune, p)
	}
	slices.SortFunc(prune, func(a, b string) int {
		return strings.Count(b, string(filepath.Separator)) - strings.Count(a, string(filepath.Separator))
	})
	for _, dir := range prune {
		removeEmptyDirBestEffort(dir)
	}
	removeEmptyDirBestEffort(rootStop)
	return nil
}

func otherComponentClaims(roots Roots, excluding Name) (map[string]bool, error) {
	claims := make(map[string]bool)
	excludingSpec, err := SpecFor(excluding)
	if err != nil {
		return nil, err
	}
	installed, err := ListInstalled(roots.TcDir)
	if err != nil {
		return nil, err
	}
	if len(installed) == 0 || (len(installed) == 1 && installed[0] == excluding) {
		return claims, nil
	}
	excludingRoot := excludingSpec.InstallRoot(roots)
	for _, n := range installed {
		if n == excluding {
			continue
		}
		other, err := SpecFor(n)
		if err != nil || other.InstallRoot(roots) != excludingRoot {
			continue
		}
		paths, err := ReadManifest(roots.TcDir, n)
		if err != nil {
			return nil, err
		}
		for _, p := range paths {
			claims[filepath.Clean(filepath.FromSlash(p))] = true
		}
	}
	return claims, nil
}

// Intent records how an installed component should follow a toolchain upgrade.
type Intent struct {
	Name   Name
	Source string
}

// InstalledIntents inspects existing installations, detecting linked components.
func InstalledIntents(roots Roots) ([]Intent, error) {
	names, err := ListInstalled(roots.TcDir)
	if err != nil {
		return nil, err
	}
	intents := make([]Intent, 0, len(names))
	for _, name := range names {
		spec, err := SpecFor(name)
		if err != nil {
			return nil, err
		}
		source, err := linkedSource(roots, spec)
		if err != nil {
			return nil, err
		}
		intents = append(intents, Intent{Name: name, Source: source})
	}
	return intents, nil
}

func linkedSource(roots Roots, spec Spec) (string, error) {
	if !spec.Linkable {
		return "", nil
	}
	var source string
	links := 0
	for _, child := range spec.LinkChildren {
		path := filepath.Join(spec.InstallRoot(roots), child)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if !fsops.IsLink(info) {
			continue
		}
		target, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(path), target)
		}
		target = filepath.Clean(target)
		parent := filepath.Dir(target)
		if filepath.Base(target) != child || (source != "" && source != parent) {
			return "", fmt.Errorf("component %s has inconsistent linked sources", spec.Name)
		}
		source = parent
		links++
	}
	if links != 0 && links != len(spec.LinkChildren) {
		return "", fmt.Errorf("component %s has an incomplete linked source", spec.Name)
	}
	return source, nil
}
