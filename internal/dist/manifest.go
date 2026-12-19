package dist

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/toolchain"
	goversion "github.com/hashicorp/go-version"
)

type DownloadInfo struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	URL    string `json:"url"`
}

// ComponentInfo is a toolchain add-on archive (docs / stdx / stdx-docs).
// SHA256 is optional for upstream compatibility and available to controlled
// distribution sources.
type ComponentInfo struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	SHA256 string `json:"sha256,omitempty"`
}

// ComponentSet holds the component download links for a single version: the
// main docs and stdx-docs archives (one each), plus the stdx binaries keyed by
// archive platform token (e.g. "linux-x64", "ohos-aarch64", "wasm32-wasi").
type ComponentSet struct {
	Docs     *ComponentInfo           `json:"docs,omitempty"`
	StdxDocs *ComponentInfo           `json:"stdx-docs,omitempty"`
	Stdx     map[string]ComponentInfo `json:"stdx,omitempty"`
}

type ChannelInfo struct {
	Latest     string                             `json:"latest"`
	Versions   map[string]map[string]DownloadInfo `json:"versions"`             // version -> platform -> info
	Components map[string]ComponentSet            `json:"components,omitempty"` // version -> component set
}

type Manifest struct {
	Channels struct {
		LTS     ChannelInfo  `json:"lts"`
		STS     ChannelInfo  `json:"sts"`
		Nightly *ChannelInfo `json:"nightly,omitempty"`
		CJCJ    *ChannelInfo `json:"cjcj,omitempty"`
	} `json:"channels"`
}

// ErrManifestChannelMissing reports a channel absent from a parsed manifest.
var ErrManifestChannelMissing = errors.New("manifest channel is missing")

// channelMinVersion returns the minimum supported semver for channel, or ""
// when all published versions are accepted.
func channelMinVersion(ch toolchain.Channel) string {
	if spec, ok := ch.Spec(); ok {
		return spec.MinVersion
	}
	return ""
}

func isStableVersion(v string) bool {
	parsed, err := goversion.NewVersion(v)
	return err == nil && parsed.Prerelease() == ""
}

// filterMinVersion drops any version entries (and matching component sets)
// older than minVer, recomputing Latest from the surviving versions only when
// the declared Latest itself was below minVer.
func filterMinVersion(info *ChannelInfo, minVer string) {
	if info == nil || minVer == "" {
		return
	}
	for v := range info.Versions {
		if toolchain.CompareVersions(v, minVer) < 0 {
			delete(info.Versions, v)
		}
	}
	for v := range info.Components {
		if toolchain.CompareVersions(v, minVer) < 0 {
			delete(info.Components, v)
		}
	}
	if info.Latest == "" || toolchain.CompareVersions(info.Latest, minVer) >= 0 {
		return
	}
	if len(info.Versions) == 0 {
		info.Latest = ""
		return
	}
	surviving := make([]string, 0, len(info.Versions))
	for v := range info.Versions {
		surviving = append(surviving, v)
	}
	sortVersionsDesc(surviving)
	for _, v := range surviving {
		if isStableVersion(v) {
			info.Latest = v
			return
		}
	}
	info.Latest = surviving[0]
}

func stdxPlatformFallback(platform string) string {
	switch platform {
	case "mac-aarch64":
		return "darwin-arm64"
	case "darwin-arm64":
		return "mac-aarch64"
	case "mac-x64":
		return "darwin-x64"
	case "darwin-x64":
		return "mac-x64"
	case "linux-aarch64":
		return "linux-arm64"
	case "linux-arm64":
		return "linux-aarch64"
	case "windows-x64":
		return "win32-x64"
	case "win32-x64":
		return "windows-x64"
	case "wasm32-wasi":
		return "wasm"
	case "wasm":
		return "wasm32-wasi"
	default:
		return ""
	}
}

func ParseManifest(data []byte) (*Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("failed to parse manifest: %w", err)
	}
	if err := m.normalizeAndValidate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// ParseChannelManifest parses and validates one channel document.
func ParseChannelManifest(data []byte, channel toolchain.Channel) (*ChannelInfo, error) {
	var info ChannelInfo
	if err := json.Unmarshal(data, &info); err != nil {
		return nil, fmt.Errorf("failed to parse %s manifest: %w", channel, err)
	}
	hadVersions := len(info.Versions) > 0
	filterMinVersion(&info, channelMinVersion(channel))
	if hadVersions && len(info.Versions) == 0 {
		return nil, fmt.Errorf("channel %s: %w", channel, ErrManifestChannelMissing)
	}
	if err := validateChannel(channel, info); err != nil {
		return nil, err
	}
	return &info, nil
}

func (m *Manifest) GetDownloadInfo(channel toolchain.Channel, version, tuple string) (*DownloadInfo, error) {
	if minVer := channelMinVersion(channel); minVer != "" && !channel.SupportsVersion(version) {
		return nil, &cjverr.UnsupportedChannelVersionError{
			Channel:    channel.String(),
			Version:    version,
			MinVersion: minVer,
		}
	}
	ch, err := m.getChannel(channel)
	if err != nil {
		return nil, err
	}

	platforms, ok := ch.Versions[version]
	if !ok {
		return nil, &cjverr.VersionNotFoundError{Version: version}
	}

	info, ok := platforms[tuple]
	if !ok {
		return nil, &cjverr.VersionNotAvailableError{Version: version, Target: tuple}
	}

	return &info, nil
}

// ComponentDownload returns the download link for a component archive. comp is
// the component name ("stdx", "docs", "stdx-docs"); stdxPlatform is the stdx
// archive platform token (e.g. "linux-x64") and is consulted only for stdx,
// with bidirectional mac-* <-> darwin-* fallback for macOS artifacts.
func (m *Manifest) ComponentDownload(channel toolchain.Channel, version, comp, stdxPlatform string) (*ComponentInfo, error) {
	if minVer := channelMinVersion(channel); minVer != "" && !channel.SupportsVersion(version) {
		return nil, &cjverr.UnsupportedChannelVersionError{
			Channel:    channel.String(),
			Version:    version,
			MinVersion: minVer,
		}
	}
	ch, err := m.getChannel(channel)
	if err != nil {
		return nil, err
	}
	set, ok := ch.Components[version]
	if !ok {
		return nil, &cjverr.ComponentNotPublishedError{Component: comp, Version: version}
	}
	switch comp {
	case "stdx":
		info, found := set.Stdx[stdxPlatform]
		if !found {
			if alt := stdxPlatformFallback(stdxPlatform); alt != "" {
				info, found = set.Stdx[alt]
			}
		}
		if !found {
			return nil, &cjverr.ComponentNotPublishedError{Component: comp, Version: version, Target: stdxPlatform}
		}
		return &info, nil
	case "docs":
		if set.Docs == nil {
			return nil, &cjverr.ComponentNotPublishedError{Component: comp, Version: version}
		}
		return set.Docs, nil
	case "stdx-docs":
		if set.StdxDocs == nil {
			return nil, &cjverr.ComponentNotPublishedError{Component: comp, Version: version}
		}
		return set.StdxDocs, nil
	default:
		return nil, &cjverr.UnknownComponentError{Name: comp}
	}
}

// HasComponents reports whether the channel publishes any component for version.
func (m *Manifest) HasComponents(channel toolchain.Channel, version string) bool {
	ch, err := m.getChannel(channel)
	if err != nil {
		return false
	}
	_, ok := ch.Components[version]
	return ok
}

// HasChannel reports whether the manifest provides metadata for channel.
func (m *Manifest) HasChannel(channel toolchain.Channel) bool {
	if m == nil {
		return false
	}
	switch channel {
	case toolchain.LTS, toolchain.STS:
		return true
	case toolchain.Nightly:
		return m.Channels.Nightly != nil
	case toolchain.CJCJ:
		return m.Channels.CJCJ != nil
	default:
		return false
	}
}

func (m *Manifest) GetLatestVersion(channel toolchain.Channel) (string, error) {
	ch, err := m.getChannel(channel)
	if err != nil {
		return "", err
	}
	if ch.Latest == "" {
		return "", fmt.Errorf("channel %s has no latest version", channel)
	}
	return ch.Latest, nil
}

// ListVersions returns the versions of the given channel, sorted descending by
// semver. When tuple is non-empty, only versions with a build for that key are
// returned.
func (m *Manifest) ListVersions(channel toolchain.Channel, tuple string) ([]string, error) {
	ch, err := m.getChannel(channel)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(ch.Versions))
	for v, platforms := range ch.Versions {
		if tuple != "" {
			if _, ok := platforms[tuple]; !ok {
				continue
			}
		}
		out = append(out, v)
	}
	sortVersionsDesc(out)
	return out, nil
}

// VersionsByTuple returns a map from each observed target tuple in the
// channel to the descending semver-sorted list of versions that ship a build
// for it.
func (m *Manifest) VersionsByTuple(channel toolchain.Channel) (map[string][]string, error) {
	ch, err := m.getChannel(channel)
	if err != nil {
		return nil, err
	}
	result := make(map[string][]string)
	for v, tuples := range ch.Versions {
		for tuple := range tuples {
			result[tuple] = append(result[tuple], v)
		}
	}
	for tuple := range result {
		sortVersionsDesc(result[tuple])
	}
	return result, nil
}

func sortVersionsDesc(versions []string) {
	sort.SliceStable(versions, func(i, j int) bool {
		if cmp := toolchain.CompareVersions(versions[i], versions[j]); cmp != 0 {
			return cmp > 0
		}
		return versions[i] > versions[j]
	})
}

// FindVersionChannel searches for a bare version across bare-version-eligible channels.
func (m *Manifest) FindVersionChannel(version string) (toolchain.Channel, error) {
	for _, ch := range toolchain.BareVersionChannels() {
		info, err := m.getChannel(ch)
		if err != nil {
			continue
		}
		if _, ok := info.Versions[version]; ok {
			return ch, nil
		}
	}
	return toolchain.UnknownChannel, &cjverr.VersionNotFoundError{Version: version}
}

func (m *Manifest) getChannel(ch toolchain.Channel) (*ChannelInfo, error) {
	switch ch {
	case toolchain.LTS:
		return &m.Channels.LTS, nil
	case toolchain.STS:
		return &m.Channels.STS, nil
	case toolchain.Nightly:
		if m.Channels.Nightly == nil {
			return nil, fmt.Errorf("channel %s: %w", ch, ErrManifestChannelMissing)
		}
		return m.Channels.Nightly, nil
	case toolchain.CJCJ:
		if m.Channels.CJCJ == nil {
			return nil, fmt.Errorf("channel %s: %w", ch, ErrManifestChannelMissing)
		}
		return m.Channels.CJCJ, nil
	default:
		return nil, &cjverr.UnknownChannelError{Channel: ch.String()}
	}
}

func (m *Manifest) normalizeAndValidate() error {
	if err := validateChannel(toolchain.LTS, m.Channels.LTS); err != nil {
		return err
	}
	if err := validateChannel(toolchain.STS, m.Channels.STS); err != nil {
		return err
	}
	if m.Channels.Nightly != nil {
		filterMinVersion(m.Channels.Nightly, channelMinVersion(toolchain.Nightly))
		if err := validateChannel(toolchain.Nightly, *m.Channels.Nightly); err != nil {
			return err
		}
	}
	if m.Channels.CJCJ != nil {
		hadVersions := len(m.Channels.CJCJ.Versions) > 0
		filterMinVersion(m.Channels.CJCJ, channelMinVersion(toolchain.CJCJ))
		if hadVersions && len(m.Channels.CJCJ.Versions) == 0 {
			m.Channels.CJCJ = nil
		} else if err := validateChannel(toolchain.CJCJ, *m.Channels.CJCJ); err != nil {
			return err
		}
	}
	return nil
}

func validateChannel(channel toolchain.Channel, ch ChannelInfo) error {
	label := channel.String()
	if ch.Latest == "" {
		return fmt.Errorf("channel %s has no latest version", label)
	}
	if len(ch.Versions) == 0 {
		return fmt.Errorf("channel %s has no versions", label)
	}
	if _, ok := ch.Versions[ch.Latest]; !ok {
		return fmt.Errorf("channel %s latest version %s is missing from versions", label, ch.Latest)
	}
	for version, platforms := range ch.Versions {
		if len(platforms) == 0 {
			return fmt.Errorf("channel %s version %s has no platforms", label, version)
		}
		for platform, info := range platforms {
			if info.URL != "" {
				if err := validateArtifactReference(info.URL); err != nil {
					return fmt.Errorf("channel %s version %s platform %s: %w", label, version, platform, err)
				}
			}
			if channel == toolchain.Nightly && info.SHA256 == "" {
				if info.Name == "" {
					return fmt.Errorf("channel %s version %s platform %s has empty name", label, version, platform)
				}
				if info.URL == "" {
					return fmt.Errorf("channel %s version %s platform %s has empty url", label, version, platform)
				}
				continue
			}
			if err := validateDownloadInfo(label, version, platform, info); err != nil {
				return err
			}
		}
	}
	for version, set := range ch.Components {
		if set.Docs != nil {
			if err := validateComponentInfo(label, version, "docs", *set.Docs); err != nil {
				return err
			}
		}
		if set.StdxDocs != nil {
			if err := validateComponentInfo(label, version, "stdx-docs", *set.StdxDocs); err != nil {
				return err
			}
		}
		for platform, info := range set.Stdx {
			if err := validateComponentInfo(label, version, "stdx/"+platform, info); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateComponentInfo(channel, version, component string, info ComponentInfo) error {
	if info.URL == "" {
		return fmt.Errorf("channel %s version %s component %s has empty url", channel, version, component)
	}
	if err := validateArtifactReference(info.URL); err != nil {
		return fmt.Errorf("channel %s version %s component %s: %w", channel, version, component, err)
	}
	if info.SHA256 == "" {
		return nil
	}
	if len(info.SHA256) != 64 {
		return fmt.Errorf("channel %s version %s component %s has invalid sha256 length", channel, version, component)
	}
	if _, err := hex.DecodeString(info.SHA256); err != nil {
		return fmt.Errorf("channel %s version %s component %s has invalid sha256: %w", channel, version, component, err)
	}
	return nil
}

func validateArtifactReference(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("invalid artifact URL: %w", err)
	}
	if strings.TrimSpace(raw) == "" || u.IsAbs() && (u.Host == "" || u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("invalid artifact URL %q: expected an HTTP(S) URL or relative reference", raw)
	}
	return nil
}

func validateDownloadInfo(channel, version, platform string, info DownloadInfo) error {
	if info.Name == "" {
		return fmt.Errorf("channel %s version %s platform %s has empty name", channel, version, platform)
	}
	if info.URL == "" {
		return fmt.Errorf("channel %s version %s platform %s has empty url", channel, version, platform)
	}
	if len(info.SHA256) != 64 {
		return fmt.Errorf("channel %s version %s platform %s has invalid sha256 length", channel, version, platform)
	}
	if _, err := hex.DecodeString(info.SHA256); err != nil {
		return fmt.Errorf("channel %s version %s platform %s has invalid sha256: %w", channel, version, platform, err)
	}
	return nil
}
