// Package target names platforms. It parses and normalizes host tuples
// (linux-x64, win32-x64, ...) and target variants (<host>-ohos, <host>-wasm),
// maps them to SDK and stdx artifacts, and lists the host platforms cjv
// supports.
package target

//go:generate go run ../../scripts/gen-platform-surfaces.go

import (
	"fmt"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/Zxilly/cjv/internal/cjverr"
)

// HostPlatform is a (GOOS, GOARCH) pair cjv ships a host binary for.
type HostPlatform struct {
	GOOS   string
	GOARCH string
}

type hostEntry struct {
	goos   string
	goarch string
	parts  TupleParts
}

var (
	hostCatalog = []hostEntry{
		{goos: "windows", goarch: "amd64", parts: TupleParts{Host: "win32-x64", StdxOS: "windows", StdxArch: "x64"}},
		{goos: "darwin", goarch: "arm64", parts: TupleParts{Host: "darwin-arm64", StdxOS: "mac", StdxArch: "aarch64"}},
		{goos: "darwin", goarch: "amd64", parts: TupleParts{Host: "darwin-x64", StdxOS: "mac", StdxArch: "x64"}},
		{goos: "linux", goarch: "arm64", parts: TupleParts{Host: "linux-arm64", StdxOS: "linux", StdxArch: "aarch64"}},
		{goos: "linux", goarch: "amd64", parts: TupleParts{Host: "linux-x64", StdxOS: "linux", StdxArch: "x64"}},
		{goos: "openharmony", goarch: "arm64", parts: TupleParts{Host: "ohos-arm64", StdxOS: "ohos", StdxArch: "aarch64"}},
		{goos: "openharmony", goarch: "amd64", parts: TupleParts{Host: "ohos-x64", StdxOS: "ohos", StdxArch: "x64"}},
	}

	hostByGo    = make(map[string]TupleParts, len(hostCatalog))
	hostByTuple = make(map[string]TupleParts, len(hostCatalog))

	targetRE            = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
	stdxArchByEnvSuffix = map[string]string{"aarch64": "aarch64", "arm64": "aarch64", "x64": "x64", "arm32": "arm32"}
)

func init() {
	for _, entry := range hostCatalog {
		hostByGo[entry.goos+"-"+entry.goarch] = entry.parts
		hostByTuple[entry.parts.Host] = entry.parts
	}
}

// SupportedHostPlatforms returns the (GOOS, GOARCH) pairs cjv builds host
// binaries for, sorted for determinism. This is the single source of truth for
// the shipped platform set; generated release/web surfaces and the sync tests
// flow from this catalogue.
func SupportedHostPlatforms() []HostPlatform {
	out := make([]HostPlatform, 0, len(hostCatalog))
	for _, entry := range hostCatalog {
		out = append(out, HostPlatform{GOOS: entry.goos, GOARCH: entry.goarch})
	}
	slices.SortFunc(out, func(a, b HostPlatform) int {
		if a.GOOS != b.GOOS {
			return strings.Compare(a.GOOS, b.GOOS)
		}
		return strings.Compare(a.GOARCH, b.GOARCH)
	})
	return out
}

// TupleParts decomposes a target tuple into its host portion plus an optional
// cross-compile target suffix and the stdx archive platform token.
type TupleParts struct {
	Host        string
	Environment string
	StdxOS      string
	StdxArch    string
}

// Identity is a parsed SDK target tuple. It gives callers a structured view of
// the host tuple, optional cross-target environment, and stdx platform token.
type Identity struct {
	tuple string
	parts TupleParts
}

// ParseIdentity parses a full target tuple into a structured identity.
func ParseIdentity(tuple string) (Identity, error) {
	parts, err := ParseTuple(tuple)
	if err != nil {
		return Identity{}, err
	}
	return Identity{tuple: tuple, parts: parts}, nil
}

// Tuple returns the canonical tuple string used as manifest index key.
func (id Identity) Tuple() string {
	return id.tuple
}

// IsTargetVariant reports whether this identity points at a cross-target SDK.
func (id Identity) IsTargetVariant() bool {
	return id.parts.Environment != ""
}

// StdxPlatform returns the cangjie_stdx archive platform token for this target.
// Host SDKs use the host OS/arch token; target variants use the target
// environment suffix (with an aarch64 default when no arch suffix is present).
func (id Identity) StdxPlatform() (string, error) {
	if id.parts.Environment == "" {
		return id.parts.StdxOS + "-" + id.parts.StdxArch, nil
	}
	return StdxPlatformForEnvironment(id.parts.Environment)
}

// WithEnvironment returns a target-variant identity for environment. The
// receiver must be a host identity; pass an empty environment to keep it as-is.
func (id Identity) WithEnvironment(environment string) (Identity, error) {
	if id.IsTargetVariant() {
		return Identity{}, fmt.Errorf("host tuple %q must not include an environment suffix", id.tuple)
	}
	normalized, err := Normalize(environment)
	if err != nil {
		return Identity{}, err
	}
	if normalized == "" {
		return id, nil
	}
	return ParseIdentity(id.parts.Host + "-" + normalized)
}

// Normalize canonicalises a single environment value (the trailing component
// of a target tuple, e.g. "ohos", "wasm", "gnu", "musl") to the manifest's
// expected lowercase-with-dashes form. An empty input returns "" with no error.
func Normalize(input string) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(input))
	normalized = strings.ReplaceAll(normalized, "_", "-")
	if normalized == "" {
		return "", nil
	}
	if !targetRE.MatchString(normalized) {
		return "", fmt.Errorf("invalid environment %q: must match /^[a-z0-9]+(?:-[a-z0-9]+)*$/", input)
	}
	if _, err := ParseTuple(normalized); err == nil {
		return "", fmt.Errorf("invalid environment %q: provide an environment such as 'ohos', not a full target tuple", input)
	}
	return normalized, nil
}

func NormalizeList(values []string) ([]string, error) {
	var targets []string
	seen := make(map[string]bool)
	for _, value := range values {
		for part := range strings.SplitSeq(value, ",") {
			if strings.TrimSpace(part) == "" {
				return nil, fmt.Errorf("target list contains an empty target")
			}
			normalized, err := Normalize(part)
			if err != nil {
				return nil, err
			}
			if normalized == "" {
				return nil, fmt.Errorf("target list contains an empty target")
			}
			if !seen[normalized] {
				seen[normalized] = true
				targets = append(targets, normalized)
			}
		}
	}
	return targets, nil
}

// HostIdentity returns the structured target identity for a (goos, goarch)
// host pair.
func HostIdentity(goos, goarch string) (Identity, error) {
	parts, ok := hostByGo[goos+"-"+goarch]
	if !ok {
		return Identity{}, &cjverr.UnsupportedPlatformError{OS: goos, Arch: goarch}
	}
	return Identity{tuple: parts.Host, parts: parts}, nil
}

// CurrentHostTuple returns the host target tuple for the current process,
// honoring the optional defaultHost override (in goos-goarch form).
func CurrentHostTuple(defaultHost string) (string, error) {
	id, err := CurrentHostIdentity(defaultHost)
	if err != nil {
		return "", err
	}
	return id.Tuple(), nil
}

// CurrentHostIdentity returns the structured host target identity for the
// current process, honoring the optional defaultHost override (in goos-goarch
// form).
func CurrentHostIdentity(defaultHost string) (Identity, error) {
	if defaultHost != "" {
		parts := strings.SplitN(defaultHost, "-", 2)
		if len(parts) != 2 {
			return Identity{}, fmt.Errorf("invalid default_host format: %q (expected goos-goarch)", defaultHost)
		}
		return HostIdentity(parts[0], parts[1])
	}
	return HostIdentity(runtime.GOOS, runtime.GOARCH)
}

// CurrentTargetIdentity resolves the current/default host and applies an
// optional cross-target environment to it.
func CurrentTargetIdentity(defaultHost, environment string) (Identity, error) {
	host, err := CurrentHostIdentity(defaultHost)
	if err != nil {
		return Identity{}, err
	}
	return host.WithEnvironment(environment)
}

// CurrentTargetTuple is CurrentTargetIdentity as a manifest index key: the
// current/default host tuple with an optional environment applied.
func CurrentTargetTuple(defaultHost, environment string) (string, error) {
	id, err := CurrentTargetIdentity(defaultHost, environment)
	if err != nil {
		return "", err
	}
	return id.Tuple(), nil
}

// ParseTuple splits a target tuple into its host portion and optional target
// suffix. The result also carries the stdx archive platform token.
func ParseTuple(tuple string) (TupleParts, error) {
	for _, entry := range hostCatalog {
		host := entry.parts.Host
		if tuple == host || strings.HasPrefix(tuple, host+"-") {
			parts := hostByTuple[host]
			parts.Environment = strings.TrimPrefix(strings.TrimPrefix(tuple, host), "-")
			if tuple != host {
				if parts.Environment == "" || !targetRE.MatchString(parts.Environment) {
					return TupleParts{}, fmt.Errorf("invalid target suffix in target tuple: %s", tuple)
				}
			}
			return parts, nil
		}
	}
	return TupleParts{}, fmt.Errorf("unsupported target tuple: %s", tuple)
}

// SplitVariantSuffix peels a trailing target tuple off a version-like string
// (e.g. "1.0.5-linux-x64-ohos" -> ("1.0.5", "linux-x64-ohos")). It returns the
// original input and an empty tuple when no recognised suffix is present.
func SplitVariantSuffix(versionWithMaybeTuple string) (version, tuple string) {
	for _, entry := range hostCatalog {
		marker := "-" + entry.parts.Host
		if i := strings.LastIndex(versionWithMaybeTuple, marker); i >= 0 {
			candidate := versionWithMaybeTuple[i+1:]
			if _, err := ParseTuple(candidate); err == nil {
				return versionWithMaybeTuple[:i], candidate
			}
		}
	}
	return versionWithMaybeTuple, ""
}

// StdxPlatformForEnvironment maps a cross-compile target environment (the
// trailing suffix of a target tuple, e.g. "ohos", "ohos-x64", "wasm") to the
// stdx archive platform token "{os}-{arch}". Environments with no recognised
// trailing arch default to aarch64.
func StdxPlatformForEnvironment(environment string) (string, error) {
	env := strings.ToLower(strings.TrimSpace(environment))
	switch env {
	case "":
		return "", fmt.Errorf("stdx target environment cannot be empty")
	case "wasm", "wasm32-wasi":
		return "wasm32-wasi", nil
	}
	osPart, arch := env, "aarch64"
	if i := strings.LastIndex(env, "-"); i >= 0 {
		if a, ok := stdxArchByEnvSuffix[env[i+1:]]; ok {
			osPart, arch = env[:i], a
		}
	}
	if osPart == "" {
		return "", fmt.Errorf("invalid stdx target environment %q", environment)
	}
	return osPart + "-" + arch, nil
}

// StdxPlatformForTuple maps a full SDK target tuple to the stdx archive
// platform token.
func StdxPlatformForTuple(tuple string) (string, error) {
	id, err := ParseIdentity(tuple)
	if err != nil {
		return "", err
	}
	return id.StdxPlatform()
}
