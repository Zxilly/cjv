// Package dist reads the SDK distribution and fetches its artifacts. Source
// lazily loads and caches the channel manifests (versions.json for LTS and
// STS, plus per-channel split manifests such as nightly.json and cjcj.json).
// Downloads are resumable, checksum-verified, and retried on transient
// failures. Preparation owns the installation lock, staging space, and
// downloaded archives until publication.
package dist

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	pathpkg "path"
	"slices"
	"strings"
	"sync"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/toolchain"
)

const distributionManifestName = "versions.json"

// splitManifestFiles lists channels published in dedicated per-channel JSON
// documents next to versions.json.
var splitManifestFiles = map[toolchain.Channel]string{
	toolchain.Nightly: "nightly.json",
	toolchain.CJCJ:    "cjcj.json",
}

type splitManifest struct {
	url      string
	once     sync.Once
	manifest *Manifest
	err      error
}

// Source is the configured manifest-backed toolchain distribution source.
type Source struct {
	manifestURL string
	root        *url.URL

	once     sync.Once
	manifest *Manifest
	err      error

	splits map[toolchain.Channel]*splitManifest
}

// NewSource resolves the active distribution source from settings.
func NewSource(settings *config.Settings) (*Source, error) {
	if settings == nil {
		return nil, fmt.Errorf("distribution source requires settings")
	}
	var (
		root        *url.URL
		manifestURL string
		err         error
	)
	if rootValue := settings.ResolveDistServer(); rootValue == "" {
		root, err = manifestDirectory(settings.ManifestURL)
		if err != nil {
			return nil, err
		}
		manifestURL = settings.ManifestURL
	} else {
		root, err = parseDistributionRoot(rootValue)
		if err != nil {
			return nil, err
		}
		manifestURL = root.JoinPath(distributionManifestName).String()
	}

	splits := make(map[toolchain.Channel]*splitManifest, len(splitManifestFiles))
	for ch, filename := range splitManifestFiles {
		splits[ch] = &splitManifest{url: root.JoinPath(filename).String()}
	}
	return &Source{
		manifestURL: manifestURL,
		root:        root,
		splits:      splits,
	}, nil
}

// ToolchainRelease is the source-level result for one concrete toolchain
// build. Download is ready for the shared downloader.
type ToolchainRelease struct {
	Channel  toolchain.Channel
	Version  string
	Download DownloadInfo
}

// AvailableTargets lists cross SDK environments published for this exact host release.
func (s *Source) AvailableTargets(ctx context.Context, channel toolchain.Channel, version, host string) ([]string, error) {
	m, err := s.manifestForChannel(ctx, channel)
	if err != nil {
		return nil, err
	}
	ch, err := m.getChannel(channel)
	if err != nil {
		return nil, err
	}
	platforms, ok := ch.Versions[version]
	if !ok {
		return nil, &cjverr.VersionNotFoundError{Version: version}
	}
	var result []string
	for tuple := range platforms {
		if strings.HasPrefix(tuple, host+"-") {
			result = append(result, strings.TrimPrefix(tuple, host+"-"))
		}
	}
	slices.Sort(result)
	return result, nil
}

// Manifest fetches and validates the source manifest at most once.
func (s *Source) Manifest(ctx context.Context) (*Manifest, error) {
	if s == nil {
		return nil, fmt.Errorf("distribution source is nil")
	}
	s.once.Do(func() {
		s.manifest, s.err = FetchManifest(withMetadataCache(ctx), s.manifestURL)
		if s.err == nil {
			s.err = s.resolveManifestURLs(s.manifest)
		}
	})
	return s.manifest, s.err
}

func setSplitChannel(m *Manifest, ch toolchain.Channel, info *ChannelInfo) {
	switch ch {
	case toolchain.Nightly:
		m.Channels.Nightly = info
	case toolchain.CJCJ:
		m.Channels.CJCJ = info
	}
}

func (s *Source) manifestForChannel(ctx context.Context, channel toolchain.Channel) (*Manifest, error) {
	split, ok := s.splits[channel]
	if !ok {
		return s.Manifest(ctx)
	}
	split.once.Do(func() {
		channelInfo, err := FetchChannelManifest(withMetadataCache(ctx), split.url, channel)
		if err != nil {
			var fetchErr *ManifestFetchError
			if (errors.As(err, &fetchErr) && fetchErr.StatusCode == http.StatusNotFound) ||
				errors.Is(err, ErrManifestChannelMissing) ||
				(Offline(ctx) && errors.Is(err, os.ErrNotExist)) {
				split.manifest, split.err = s.Manifest(ctx)
				return
			}
			split.err = err
			return
		}
		m := &Manifest{}
		setSplitChannel(m, channel, channelInfo)
		if err := s.resolveManifestURLs(m); err != nil {
			split.err = err
			return
		}
		split.manifest = m
	})
	return split.manifest, split.err
}

// ResolveToolchain selects one concrete toolchain artifact from the manifest.
func (s *Source) ResolveToolchain(ctx context.Context, channel toolchain.Channel, version, tuple string) (ToolchainRelease, error) {
	if minVer := channelMinVersion(channel); minVer != "" && version != "" && !toolchain.IsVersionSelector(version) && !channel.SupportsVersion(version) {
		return ToolchainRelease{}, &cjverr.UnsupportedChannelVersionError{
			Channel:    channel.String(),
			Version:    version,
			MinVersion: minVer,
		}
	}
	var (
		manifest *Manifest
		err      error
	)
	if channel != toolchain.UnknownChannel {
		manifest, err = s.manifestForChannel(ctx, channel)
		if err != nil {
			return ToolchainRelease{}, err
		}
	}
	if toolchain.IsVersionSelector(version) {
		channels := []toolchain.Channel{channel}
		if channel == toolchain.UnknownChannel {
			// Bare version selectors never resolve against isolated channels such as cjcj.
			channels = toolchain.BareVersionChannels()
		}
		found := false
		for _, candidate := range channels {
			candidateManifest, err := s.manifestForChannel(ctx, candidate)
			if err != nil {
				if channel == toolchain.UnknownChannel && errors.Is(err, ErrManifestChannelMissing) {
					continue
				}
				return ToolchainRelease{}, err
			}
			versions, listErr := candidateManifest.ListVersions(candidate, tuple)
			if listErr != nil {
				continue
			}
			for _, concrete := range versions {
				if toolchain.MatchesVersionSelector(version, concrete) {
					manifest = candidateManifest
					channel, version, found = candidate, concrete, true
					break
				}
			}
			if found {
				break
			}
		}
		if !found {
			return ToolchainRelease{}, &cjverr.VersionNotFoundError{Version: version}
		}
	}
	if channel == toolchain.UnknownChannel {
		found := false
		for _, candidate := range toolchain.BareVersionChannels() {
			candidateManifest, err := s.manifestForChannel(ctx, candidate)
			if err != nil {
				if errors.Is(err, ErrManifestChannelMissing) {
					continue
				}
				return ToolchainRelease{}, err
			}
			chInfo, chErr := candidateManifest.getChannel(candidate)
			if chErr != nil {
				continue
			}
			if _, ok := chInfo.Versions[version]; ok {
				manifest = candidateManifest
				channel = candidate
				found = true
				break
			}
		}
		if !found {
			return ToolchainRelease{}, &cjverr.VersionNotFoundError{Version: version}
		}
	}
	if version == "" {
		version, err = latestVersionForTuple(manifest, channel, tuple)
		if err != nil {
			return ToolchainRelease{}, err
		}
	}
	info, err := manifest.GetDownloadInfo(channel, version, tuple)
	if err != nil {
		return ToolchainRelease{}, err
	}
	download := *info
	if channel == toolchain.Nightly && download.SHA256 == "" {
		download.SHA256, err = FetchNightlySHA256(ctx, download.URL)
		if err != nil {
			return ToolchainRelease{}, err
		}
	}
	return ToolchainRelease{
		Channel:  channel,
		Version:  version,
		Download: download,
	}, nil
}

// ResolveComponent returns the manifest component artifact for a concrete
// toolchain release.
func (s *Source) ResolveComponent(ctx context.Context, channel toolchain.Channel, version, component, platform string) (ComponentInfo, error) {
	manifest, err := s.manifestForChannel(ctx, channel)
	if err != nil {
		return ComponentInfo{}, err
	}
	info, err := manifest.ComponentDownload(channel, version, component, platform)
	if err != nil {
		return ComponentInfo{}, err
	}
	return *info, nil
}

// ChannelVersions returns the channel's latest version and the versions
// available for tuple.
func (s *Source) ChannelVersions(ctx context.Context, channel toolchain.Channel, tuple string) (string, []string, error) {
	manifest, err := s.manifestForChannel(ctx, channel)
	if err != nil {
		return "", nil, err
	}
	latest, err := manifest.GetLatestVersion(channel)
	if err != nil {
		return "", nil, err
	}
	versions, err := manifest.ListVersions(channel, tuple)
	if err != nil {
		return "", nil, err
	}
	return latest, versions, nil
}

// LatestAvailableVersion returns the newest channel version available for the
// requested tuple using metadata only.
func (s *Source) LatestAvailableVersion(ctx context.Context, channel toolchain.Channel, tuple string) (string, error) {
	manifest, err := s.manifestForChannel(ctx, channel)
	if err != nil {
		return "", err
	}
	return latestVersionForTuple(manifest, channel, tuple)
}

// ChannelVersionsByTuple returns all manifest versions grouped by tuple.
func (s *Source) ChannelVersionsByTuple(ctx context.Context, channel toolchain.Channel) (latest string, versions map[string][]string, err error) {
	manifest, err := s.manifestForChannel(ctx, channel)
	if err != nil {
		return "", nil, err
	}
	latest, err = manifest.GetLatestVersion(channel)
	if err != nil {
		return "", nil, err
	}
	versions, err = manifest.VersionsByTuple(channel)
	return latest, versions, err
}

func latestVersionForTuple(manifest *Manifest, channel toolchain.Channel, tuple string) (string, error) {
	latest, err := manifest.GetLatestVersion(channel)
	if err != nil {
		return "", err
	}
	if tuple == "" {
		return latest, nil
	}
	ch, err := manifest.getChannel(channel)
	if err != nil {
		return "", err
	}
	if platforms, ok := ch.Versions[latest]; ok {
		if _, hasTuple := platforms[tuple]; hasTuple {
			return latest, nil
		}
	}
	versions, err := manifest.ListVersions(channel, tuple)
	if err != nil {
		return "", err
	}
	if len(versions) > 0 {
		if isStableVersion(latest) {
			for _, v := range versions {
				if isStableVersion(v) {
					return v, nil
				}
			}
		}
		return versions[0], nil
	}
	return "", &cjverr.VersionNotAvailableError{Version: latest, Target: tuple}
}

func parseDistributionRoot(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("invalid distribution server URL: %w", err)
	}
	if err := validateHTTPURL(u, "distribution server"); err != nil {
		return nil, err
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("distribution server URL requires an empty query and fragment")
	}
	u.Path = strings.TrimSuffix(u.Path, "/") + "/"
	return u, nil
}

func manifestDirectory(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("invalid manifest URL: %w", err)
	}
	u.Path = strings.TrimSuffix(pathpkg.Dir(u.Path), "/") + "/"
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	return u, nil
}

func (s *Source) resolveManifestURLs(m *Manifest) error {
	channels := []*ChannelInfo{&m.Channels.LTS, &m.Channels.STS}
	if m.Channels.Nightly != nil {
		channels = append(channels, m.Channels.Nightly)
	}
	if m.Channels.CJCJ != nil {
		channels = append(channels, m.Channels.CJCJ)
	}
	for _, channel := range channels {
		for version, platforms := range channel.Versions {
			for platform, info := range platforms {
				resolved, err := s.resolveArtifactURL(info.URL)
				if err != nil {
					return fmt.Errorf("toolchain %s for %s: %w", version, platform, err)
				}
				info.URL = resolved
				info.SHA256 = strings.ToLower(info.SHA256)
				platforms[platform] = info
			}
		}
		for version, components := range channel.Components {
			if components.Docs != nil {
				resolved, err := s.resolveArtifactURL(components.Docs.URL)
				if err != nil {
					return fmt.Errorf("docs %s: %w", version, err)
				}
				components.Docs.URL = resolved
				components.Docs.SHA256 = strings.ToLower(components.Docs.SHA256)
			}
			if components.StdxDocs != nil {
				resolved, err := s.resolveArtifactURL(components.StdxDocs.URL)
				if err != nil {
					return fmt.Errorf("stdx-docs %s: %w", version, err)
				}
				components.StdxDocs.URL = resolved
				components.StdxDocs.SHA256 = strings.ToLower(components.StdxDocs.SHA256)
			}
			for platform, info := range components.Stdx {
				resolved, err := s.resolveArtifactURL(info.URL)
				if err != nil {
					return fmt.Errorf("stdx %s for %s: %w", version, platform, err)
				}
				info.URL = resolved
				info.SHA256 = strings.ToLower(info.SHA256)
				components.Stdx[platform] = info
			}
			channel.Components[version] = components
		}
	}
	return nil
}

func (s *Source) resolveArtifactURL(raw string) (string, error) {
	ref, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("invalid artifact URL %q: %w", raw, err)
	}
	if ref.IsAbs() {
		return ref.String(), nil
	}
	return s.root.ResolveReference(ref).String(), nil
}

// FetchManifest downloads and validates a toolchain manifest.
func FetchManifest(ctx context.Context, manifestURL string) (*Manifest, error) {
	u, err := url.Parse(manifestURL)
	if err != nil {
		return nil, fmt.Errorf("invalid manifest URL: %w", err)
	}
	if err := validateHTTPURL(u, "manifest"); err != nil {
		return nil, err
	}
	if u.Scheme == "http" {
		slog.Warn("fetching manifest over insecure HTTP", "url", manifestURL)
	}

	data, err := fetchValidatedMetadata(ctx, manifestURL, func(data []byte) error {
		_, err := ParseManifest(data)
		return err
	})
	if err != nil {
		return nil, err
	}
	return ParseManifest(data)
}

// FetchChannelManifest downloads and validates a single-channel manifest.
func FetchChannelManifest(ctx context.Context, manifestURL string, channel toolchain.Channel) (*ChannelInfo, error) {
	u, err := url.Parse(manifestURL)
	if err != nil {
		return nil, fmt.Errorf("invalid manifest URL: %w", err)
	}
	if err := validateHTTPURL(u, "manifest"); err != nil {
		return nil, err
	}
	if u.Scheme == "http" {
		slog.Warn("fetching manifest over insecure HTTP", "url", manifestURL)
	}
	data, err := fetchValidatedMetadata(ctx, manifestURL, func(data []byte) error {
		_, err := parseChannelOrAggregate(data, channel)
		return err
	})
	if err != nil {
		return nil, err
	}
	return parseChannelOrAggregate(data, channel)
}

func parseChannelOrAggregate(data []byte, channel toolchain.Channel) (*ChannelInfo, error) {
	channelInfo, channelErr := ParseChannelManifest(data, channel)
	if channelErr == nil {
		return channelInfo, nil
	}
	aggregated, aggregatedErr := ParseManifest(data)
	if aggregatedErr == nil {
		return aggregated.getChannel(channel)
	}
	return nil, channelErr
}

func parseSHA256(content string) string {
	digest := strings.TrimSpace(content)
	if len(digest) != 64 {
		return ""
	}
	if _, err := hex.DecodeString(digest); err != nil {
		return ""
	}
	return strings.ToLower(digest)
}

var errChecksumSidecarMalformed = errors.New("nightly checksum sidecar is malformed (expected 64 hex chars)")

const nightlyChecksumMissingCache = `{"status_code":404}`

func nightlySidecarURL(assetURL string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(assetURL))
	if err != nil {
		return "", fmt.Errorf("invalid nightly asset URL: %w", err)
	}
	u.Path += ".sha256"
	if u.RawPath != "" {
		u.RawPath += ".sha256"
	}
	return u.String(), nil
}

// FetchNightlySHA256 fetches the optional sha256 sidecar for assetURL. A 404
// represents an upstream release that relies on TLS transport integrity.
func FetchNightlySHA256(ctx context.Context, assetURL string) (string, error) {
	sidecarURL, err := nightlySidecarURL(assetURL)
	if err != nil {
		return "", err
	}
	body, err := cachedMetadata(ctx, sidecarURL, func() ([]byte, error) {
		data, err := fetchMetadata(ctx, sidecarURL)
		if err != nil {
			var fetchErr *ManifestFetchError
			if errors.As(err, &fetchErr) && fetchErr.StatusCode == http.StatusNotFound {
				return []byte(nightlyChecksumMissingCache), nil
			}
			return nil, err
		}
		if parseSHA256(string(data)) == "" {
			return nil, errChecksumSidecarMalformed
		}
		return data, nil
	})
	if err != nil {
		return "", fmt.Errorf("failed to fetch nightly checksum: %w", err)
	}
	if string(body) == nightlyChecksumMissingCache {
		return "", nil
	}
	sha := parseSHA256(string(body))
	if sha == "" {
		return "", errChecksumSidecarMalformed
	}
	return sha, nil
}
