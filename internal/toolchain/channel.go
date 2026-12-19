// Package toolchain models installed toolchains: channels (lts, sts, nightly,
// cjcj), selectors and version ordering (channel.go), installation records and
// host/target ownership (installed.go), active toolchain selection (active.go),
// and the CJV_HOME mutation lock, recovery, and legacy layout migration (lock.go).
package toolchain

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/target"
	goversion "github.com/hashicorp/go-version"
)

type Channel int

const (
	UnknownChannel Channel = iota
	LTS
	STS
	Nightly
	CJCJ
)

// ChannelSpec declaratively defines the distribution, naming, and version
// policies for a first-class toolchain channel.
type ChannelSpec struct {
	Channel            Channel
	Name               string
	SplitManifest      string
	OptionalInAll      bool
	MinVersion         string
	AllowBareVersion   bool
	HistoryCompatSolve bool
	AllowEmptySHA256   bool
}

var channelSpecs = []ChannelSpec{
	{
		Channel:          LTS,
		Name:             "lts",
		AllowBareVersion: true,
	},
	{
		Channel:          STS,
		Name:             "sts",
		AllowBareVersion: true,
	},
	{
		Channel:            Nightly,
		Name:               "nightly",
		SplitManifest:      "nightly.json",
		AllowBareVersion:   true,
		HistoryCompatSolve: true,
		AllowEmptySHA256:   true,
	},
	{
		Channel:          CJCJ,
		Name:             "cjcj",
		SplitManifest:    "cjcj.json",
		OptionalInAll:    true,
		MinVersion:       "0.0.2",
		AllowBareVersion: false,
	},
}

// channelSpecsByPrefixLength orders channels longest-prefix-first for parsing.
var channelSpecsByPrefixLength = func() []ChannelSpec {
	sorted := slices.Clone(channelSpecs)
	slices.SortStableFunc(sorted, func(a, b ChannelSpec) int {
		return len(b.Name) - len(a.Name)
	})
	return sorted
}()

// AllChannels returns all first-class channels in canonical display order.
func AllChannels() []Channel {
	out := make([]Channel, len(channelSpecs))
	for i, spec := range channelSpecs {
		out[i] = spec.Channel
	}
	return out
}

// BareVersionChannels returns the channels eligible for bare-version lookups
// (such as "1.0.5" or "1.0"), excluding isolated channels like CJCJ.
func BareVersionChannels() []Channel {
	var out []Channel
	for _, spec := range channelSpecs {
		if spec.AllowBareVersion {
			out = append(out, spec.Channel)
		}
	}
	return out
}

// Spec returns the declarative specification for c.
func (c Channel) Spec() (ChannelSpec, bool) {
	for _, spec := range channelSpecs {
		if spec.Channel == c {
			return spec, true
		}
	}
	return ChannelSpec{}, false
}

func (c Channel) String() string {
	if spec, ok := c.Spec(); ok {
		return spec.Name
	}
	return "unknown"
}

// SupportsVersion reports whether v satisfies the channel's version floor.
func (c Channel) SupportsVersion(v string) bool {
	spec, ok := c.Spec()
	if !ok || spec.MinVersion == "" {
		return true
	}
	if _, err := goversion.NewVersion(v); err != nil {
		return false
	}
	return CompareVersions(v, spec.MinVersion) >= 0
}

func ParseChannel(s string) (Channel, bool) {
	lower := strings.ToLower(s)
	for _, spec := range channelSpecs {
		if lower == spec.Name {
			return spec.Channel, true
		}
	}
	return UnknownChannel, false
}

// ToolchainName represents a parsed toolchain identifier.
type ToolchainName struct {
	Channel Channel
	Version string // empty means "latest"
	Host    string // explicit host tuple, independent of cross-target SDK variants
	Target  string // non-empty for installed target SDK variants (e.g. linux-x64-ohos)
	Custom  string // non-empty for custom/linked toolchain names (e.g. "my-sdk")
}

func (n ToolchainName) IsCustom() bool {
	return n.Custom != ""
}

func (n ToolchainName) IsChannelOnly() bool {
	return n.Custom == "" && n.Version == "" && n.Target == ""
}

func (n ToolchainName) String() string {
	if n.Custom != "" {
		return n.Custom
	}
	var name string
	switch {
	case n.Channel == UnknownChannel:
		name = n.Version
	case n.Version == "":
		name = n.Channel.String()
	default:
		name = n.Channel.String() + "-" + n.Version
	}
	if n.Target != "" {
		name += "-" + n.Target
	} else if n.Host != "" {
		name += "-" + n.Host
	}
	return name
}

// ParseToolchainName parses user input into a ToolchainName.
// Supported formats: lts, cjcj, lts-1.0.5, cjcj-0.0.2, cjcj-0.0, sts-1.1.0-beta.23,
// nightly-xxx, bare version 1.0.5, or custom toolchain names.
func ParseToolchainName(input string) (ToolchainName, error) {
	input = strings.TrimSpace(input)
	input = strings.TrimRight(input, "/\\")
	if input == "" {
		return ToolchainName{}, fmt.Errorf("toolchain name cannot be empty")
	}
	if strings.HasPrefix(input, "+") {
		return ToolchainName{}, fmt.Errorf("invalid toolchain name '%s': do not use '+' prefix; use the name directly", input)
	}
	if strings.ContainsAny(input, "/\\") {
		return ToolchainName{}, fmt.Errorf("invalid toolchain name '%s': must not contain path separators", input)
	}
	if input == "." || input == ".." {
		return ToolchainName{}, fmt.Errorf("invalid toolchain name '%s'", input)
	}

	trimmedScratch := strings.TrimRight(strings.ToLower(input), ". ")
	if config.IsScratchName(trimmedScratch) || strings.HasPrefix(trimmedScratch, ".fstx-") {
		return ToolchainName{}, fmt.Errorf("invalid toolchain name %q: reserved for installation recovery", input)
	}
	if strings.ContainsAny(input, `<>:"|?*`) || strings.IndexFunc(input, func(r rune) bool { return r < 0x20 }) >= 0 {
		return ToolchainName{}, fmt.Errorf("invalid toolchain name %q: contains illegal path character", input)
	}
	if strings.HasSuffix(input, ".") || strings.HasSuffix(input, " ") {
		return ToolchainName{}, fmt.Errorf("invalid toolchain name %q: must not end with a dot or space", input)
	}
	if isWindowsReservedName(input) {
		return ToolchainName{}, fmt.Errorf("invalid toolchain name %q: reserved device name", input)
	}

	lowerInput := strings.ToLower(input)
	for _, spec := range channelSpecsByPrefixLength {
		ch := spec.Channel
		prefix := spec.Name
		if lowerInput == prefix {
			return ToolchainName{Channel: ch}, nil
		}
		if strings.HasPrefix(lowerInput, prefix+"-") {
			rest := input[len(prefix)+1:]
			if rest == "" {
				return ToolchainName{}, fmt.Errorf("empty version in toolchain name '%s'", input)
			}
			parsed, err := parseChannelSuffix(ch, rest)
			if err != nil {
				return ToolchainName{}, err
			}
			return parsed, nil
		}
	}

	// Bare version number (starts with digit)
	if input[0] >= '0' && input[0] <= '9' {
		version, tuple := target.SplitVariantSuffix(input)
		if tuple != "" {
			id, _ := target.ParseIdentity(tuple)
			if !id.IsTargetVariant() {
				return ToolchainName{Channel: UnknownChannel, Version: version, Host: tuple}, nil
			}
			return ToolchainName{Channel: UnknownChannel, Version: version, Target: tuple}, nil
		}
		return ToolchainName{Channel: UnknownChannel, Version: input}, nil
	}

	return ToolchainName{Custom: input}, nil
}

func isWindowsReservedName(name string) bool {
	stem, _, _ := strings.Cut(strings.TrimRight(name, ". "), ".")
	switch strings.ToUpper(stem) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return true
	default:
		return false
	}
}

func parseChannelSuffix(ch Channel, rest string) (ToolchainName, error) {
	if id, err := target.ParseIdentity(rest); err == nil {
		if !id.IsTargetVariant() {
			return ToolchainName{Channel: ch, Host: rest}, nil
		}
		return ToolchainName{Channel: ch, Target: rest}, nil
	}

	var parsed ToolchainName
	version, tuple := target.SplitVariantSuffix(rest)
	switch {
	case tuple != "":
		if id, err := target.ParseIdentity(tuple); err == nil && !id.IsTargetVariant() {
			parsed = ToolchainName{Channel: ch, Version: version, Host: tuple}
		} else {
			parsed = ToolchainName{Channel: ch, Version: version, Target: tuple}
		}
	default:
		parsed = ToolchainName{Channel: ch, Version: version}
		for i := range version {
			if version[i] != '-' {
				continue
			}
			if id, err := target.ParseIdentity(version[i+1:]); err == nil && !id.IsTargetVariant() {
				parsed = ToolchainName{Channel: ch, Version: version[:i], Host: version[i+1:]}
				break
			}
		}
	}

	if parsed.Version != "" && !IsVersionSelector(parsed.Version) && !ch.SupportsVersion(parsed.Version) {
		spec, _ := ch.Spec()
		return ToolchainName{}, &cjverr.UnsupportedChannelVersionError{
			Channel:    spec.Name,
			Version:    parsed.Version,
			MinVersion: spec.MinVersion,
		}
	}
	return parsed, nil
}

var (
	minorSelector    = regexp.MustCompile(`^[0-9]+\.[0-9]+$`)
	dateSelector     = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
	nightlyTimestamp = regexp.MustCompile(`(?:^|\.)([0-9]{8})[0-9]{6}(?:$|-)`)
	stableVersion    = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
)

func IsVersionSelector(version string) bool {
	return minorSelector.MatchString(version) || dateSelector.MatchString(version)
}

func MatchesVersionSelector(selector, version string) bool {
	if minorSelector.MatchString(selector) {
		return strings.HasPrefix(version, selector+".") && stableVersion.MatchString(version)
	}
	if dateSelector.MatchString(selector) {
		date, err := time.Parse("2006-01-02", selector)
		if err != nil {
			return false
		}
		match := nightlyTimestamp.FindStringSubmatch(version)
		return len(match) > 1 && match[1] == date.Format("20060102")
	}
	return selector == version
}

// CompareVersions orders two version strings: -1, 0, or 1 as a is older,
// equal, or newer than b. Valid semantic versions compare numerically and
// sort above unparsable strings, which compare lexically.
func CompareVersions(a, b string) int {
	va, aErr := goversion.NewVersion(a)
	vb, bErr := goversion.NewVersion(b)
	switch {
	case aErr == nil && bErr == nil:
		return va.Compare(vb)
	case aErr == nil:
		return 1
	case bErr == nil:
		return -1
	default:
		return strings.Compare(a, b)
	}
}
