package toolchain

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/fsops"
	"github.com/Zxilly/cjv/internal/target"
)

const installationFile = ".cjv/toolchain.toml"

// Installation describes the concrete release inside an independent installation.
type Installation struct {
	Release string `toml:"release"`
	Tuple   string `toml:"tuple,omitempty"`
	SHA256  string `toml:"sha256,omitempty"`
}

func WriteInstallation(dir string, installed Installation) error {
	if _, err := ParseToolchainName(installed.Release); err != nil {
		return err
	}
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(installed); err != nil {
		return err
	}
	path := filepath.Join(dir, installationFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return fsops.WriteFileAtomic(path, buf.Bytes(), 0o644)
}

// ReadInstallation accepts legacy concrete version directories without metadata.
// Tracking installations always require a valid release record.
func ReadInstallation(dir string) (Installation, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return Installation{}, err
	}
	if !info.IsDir() {
		return Installation{}, fmt.Errorf("toolchain %s is not a directory", filepath.Base(dir))
	}
	identity, err := ParseToolchainName(filepath.Base(dir))
	if err != nil {
		return Installation{}, err
	}
	var installed Installation
	_, err = toml.DecodeFile(filepath.Join(dir, installationFile), &installed)
	if errors.Is(err, os.ErrNotExist) && (identity.Version != "" || identity.IsCustom()) {
		tuple := identity.Target
		if tuple == "" {
			tuple = identity.Host
		}
		return Installation{Release: identity.String(), Tuple: tuple}, nil
	}
	if err != nil {
		return Installation{}, err
	}
	release, err := ParseToolchainName(installed.Release)
	if err != nil || release.IsCustom() || release.Version == "" || release.Channel != identity.Channel || release.Target != identity.Target || release.Host != identity.Host || (identity.Version != "" && identity.Version != release.Version) {
		return Installation{}, fmt.Errorf("invalid release record for toolchain %s", identity.String())
	}
	return installed, nil
}

func InstalledRelease(dir string) (ToolchainName, error) {
	installed, err := ReadInstallation(dir)
	if err != nil {
		return ToolchainName{}, err
	}
	return ParseToolchainName(installed.Release)
}

func FindInstalled(name ToolchainName) (string, error) {
	if name.IsCustom() {
		return FindInstalledByName(name.Custom)
	}

	if name.Channel != UnknownChannel {
		if IsVersionSelector(name.Version) {
			return findInstalledSelector(name)
		}
		dir, err := FindInstalledByName(name.String())
		if !errors.Is(err, os.ErrNotExist) || name.Target != "" {
			return dir, err
		}
		_, settings, err := config.LoadDefaultSettings()
		if err != nil {
			return "", err
		}
		host, err := target.CurrentHostTuple(settings.DefaultHost)
		if err != nil {
			return "", err
		}
		alias := name
		if name.Host != "" {
			alias.Host = ""
		} else {
			alias.Host = host
		}
		dir, err = FindInstalledByName(alias.String())
		if err != nil {
			return "", err
		}
		record, err := ReadInstallation(dir)
		if err != nil {
			return "", err
		}
		tuple := record.Tuple
		if tuple == "" {
			tuple = host
		}
		if (name.Host != "" && name.Host != tuple) || (name.Host == "" && host != tuple) {
			return "", os.ErrNotExist
		}
		return dir, nil
	}

	// Bare version numbers search only channels with AllowBareVersion (never CJCJ).
	if name.Version != "" {
		if IsVersionSelector(name.Version) {
			return findInstalledSelector(name)
		}
		for _, ch := range BareVersionChannels() {
			candidateName := name
			candidateName.Channel = ch
			candidate, err := FindInstalled(candidateName)
			if err == nil {
				return candidate, nil
			}
			if !errors.Is(err, os.ErrNotExist) {
				return "", err
			}
		}
	}

	return "", os.ErrNotExist
}

// CanonicalHostName preserves the legacy unsuffixed directory and gives an
// explicit spelling of that same platform a single owner for cross SDKs.
func CanonicalHostName(name ToolchainName, host string) (ToolchainName, error) {
	if name.IsCustom() || name.Target != "" || name.Channel == UnknownChannel {
		return name, nil
	}
	if dir, err := FindInstalled(name); err == nil {
		actual, err := ParseToolchainName(filepath.Base(dir))
		if err != nil {
			return name, err
		}
		name.Host = actual.Host
		return name, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return name, err
	}
	if name.Host == host {
		plain := name
		plain.Host = ""
		if _, err := FindInstalledByName(plain.String()); errors.Is(err, os.ErrNotExist) {
			return plain, nil
		} else if err != nil {
			return name, err
		}
	}
	return name, nil
}

func findInstalledSelector(name ToolchainName) (string, error) {
	names, err := ListInstalled()
	if err != nil {
		return "", err
	}
	var best ToolchainName
	for _, identity := range names {
		candidate, err := ParseToolchainName(identity)
		if err != nil || candidate.IsCustom() || candidate.Target != name.Target {
			continue
		}
		if name.Channel == UnknownChannel {
			if spec, ok := candidate.Channel.Spec(); !ok || !spec.AllowBareVersion {
				continue
			}
		} else if candidate.Channel != name.Channel {
			continue
		}
		if !candidate.Channel.SupportsVersion(candidate.Version) || !MatchesVersionSelector(name.Version, candidate.Version) {
			continue
		}
		if candidate.Host != name.Host {
			_, settings, err := config.LoadDefaultSettings()
			if err != nil {
				return "", err
			}
			wanted := name.Host
			if wanted == "" {
				wanted, err = target.CurrentHostTuple(settings.DefaultHost)
				if err != nil {
					return "", err
				}
			}
			dir, err := FindInstalledByName(identity)
			if err != nil {
				return "", err
			}
			record, err := ReadInstallation(dir)
			if err != nil {
				return "", err
			}
			actual := record.Tuple
			if actual == "" {
				actual, err = target.CurrentHostTuple(settings.DefaultHost)
				if err != nil {
					return "", err
				}
			}
			if actual != wanted {
				continue
			}
		}
		if best.Version == "" || CompareVersions(candidate.Version, best.Version) > 0 {
			best = candidate
		}
	}
	if best.Version == "" {
		return "", os.ErrNotExist
	}
	return FindInstalledByName(best.String())
}

func FindInstalledByName(name string) (string, error) {
	dir, err := config.ToolchainDirFor(name)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(dir); err != nil {
		return "", err
	}
	return dir, nil
}

func ListInstalled() ([]string, error) {
	tcDir, err := config.ToolchainsDir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(tcDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && !fsops.IsLinkMode(e.Type()) {
			continue
		}
		name := e.Name()
		if config.IsScratchName(name) || strings.HasPrefix(name, ".fstx-") {
			continue
		}
		names = append(names, name)
	}
	slices.Sort(names)
	return names, nil
}

// HostTargets describes the cross SDKs owned by an installed host.
type HostTargets struct {
	Dir      string
	Release  ToolchainName
	Tuple    string
	identity ToolchainName
}

func ReadHostTargets(dir string) (HostTargets, error) {
	identity, err := ParseToolchainName(filepath.Base(dir))
	if err != nil {
		return HostTargets{}, err
	}
	if identity.IsCustom() || identity.Target != "" || identity.Channel == UnknownChannel {
		return HostTargets{}, fmt.Errorf("toolchain %s is not a published host", filepath.Base(dir))
	}
	record, err := ReadInstallation(dir)
	if err != nil {
		return HostTargets{}, err
	}
	release, err := ParseToolchainName(record.Release)
	if err != nil {
		return HostTargets{}, err
	}
	tuple := record.Tuple
	if tuple == "" {
		tuple = identity.Host
	}
	if tuple == "" {
		_, settings, err := config.LoadDefaultSettings()
		if err != nil {
			return HostTargets{}, err
		}
		tuple, err = target.CurrentHostTuple(settings.DefaultHost)
		if err != nil {
			return HostTargets{}, err
		}
	}
	id, err := target.ParseIdentity(tuple)
	if err != nil {
		return HostTargets{}, err
	}
	if id.IsTargetVariant() {
		return HostTargets{}, fmt.Errorf("toolchain %s has a cross SDK platform instead of a host", filepath.Base(dir))
	}
	return HostTargets{Dir: dir, Release: release, Tuple: tuple, identity: identity}, nil
}

func (h HostTargets) TargetName(environment string) (ToolchainName, error) {
	id, err := target.ParseIdentity(h.Tuple)
	if err != nil {
		return ToolchainName{}, err
	}
	cross, err := id.WithEnvironment(environment)
	if err != nil {
		return ToolchainName{}, err
	}
	if !cross.IsTargetVariant() {
		return ToolchainName{}, fmt.Errorf("cross SDK environment must not be empty")
	}
	name := h.identity
	name.Host = ""
	name.Target = cross.Tuple()
	return name, nil
}

func (h HostTargets) FindTarget(environment string) (string, ToolchainName, error) {
	name, err := h.TargetName(environment)
	if err != nil {
		return "", ToolchainName{}, err
	}
	dir, err := FindInstalled(name)
	if errors.Is(err, os.ErrNotExist) {
		return "", ToolchainName{}, &cjverr.ToolchainNotInstalledError{Name: name.String()}
	}
	if err != nil {
		return "", ToolchainName{}, err
	}
	release, err := InstalledRelease(dir)
	if err != nil {
		return "", ToolchainName{}, err
	}
	if release.Channel != h.Release.Channel || release.Version != h.Release.Version {
		return "", ToolchainName{}, &cjverr.ToolchainNotInstalledError{Name: name.String()}
	}
	return dir, release, nil
}

func (h HostTargets) OwnedTargets() ([]string, error) {
	installed, err := ListInstalled()
	if err != nil {
		return nil, err
	}
	var names []string
	for _, raw := range installed {
		name, err := ParseToolchainName(raw)
		if err != nil || name.Channel != h.identity.Channel || name.Version != h.identity.Version || !strings.HasPrefix(name.Target, h.Tuple+"-") {
			continue
		}
		names = append(names, raw)
	}
	return names, nil
}

func (h HostTargets) Installed() ([]string, error) {
	owned, err := h.OwnedTargets()
	if err != nil {
		return nil, err
	}
	var environments []string
	for _, raw := range owned {
		name, err := ParseToolchainName(raw)
		if err != nil {
			return nil, err
		}
		environment := strings.TrimPrefix(name.Target, h.Tuple+"-")
		if _, _, err := h.FindTarget(environment); err != nil {
			var missing *cjverr.ToolchainNotInstalledError
			if errors.As(err, &missing) {
				continue
			}
			return nil, err
		}
		environments = append(environments, environment)
	}
	return environments, nil
}
