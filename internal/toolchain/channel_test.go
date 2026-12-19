package toolchain

import (
	"os"
	"testing"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	config.ResetDefaultSettingsFileCache()
	os.Exit(m.Run())
}

func TestChannelSpecsAndCatalog(t *testing.T) {
	assert.Equal(t, []Channel{LTS, STS, Nightly, CJCJ}, AllChannels())
	assert.Equal(t, []Channel{LTS, STS, Nightly}, BareVersionChannels())

	cjcjSpec, ok := CJCJ.Spec()
	require.True(t, ok)
	assert.Equal(t, "cjcj", cjcjSpec.Name)
	assert.Equal(t, "cjcj.json", cjcjSpec.SplitManifest)
	assert.True(t, cjcjSpec.OptionalInAll)
	assert.Equal(t, "0.0.2", cjcjSpec.MinVersion)
	assert.False(t, cjcjSpec.AllowBareVersion)
	assert.False(t, cjcjSpec.HistoryCompatSolve)
	assert.False(t, cjcjSpec.AllowEmptySHA256)

	nightlySpec, ok := Nightly.Spec()
	require.True(t, ok)
	assert.Equal(t, "nightly.json", nightlySpec.SplitManifest)
	assert.True(t, nightlySpec.AllowBareVersion)
	assert.True(t, nightlySpec.HistoryCompatSolve)
	assert.True(t, nightlySpec.AllowEmptySHA256)

	_, ok = UnknownChannel.Spec()
	assert.False(t, ok)
	assert.Equal(t, "unknown", UnknownChannel.String())

	assert.True(t, CJCJ.SupportsVersion("0.0.2"))
	assert.True(t, CJCJ.SupportsVersion("0.0.3"))
	assert.True(t, CJCJ.SupportsVersion("0.1.0"))
	assert.True(t, CJCJ.SupportsVersion("1.0.0"))
	assert.False(t, CJCJ.SupportsVersion("0.0.1"))
	assert.False(t, CJCJ.SupportsVersion("0.0.0"))
	assert.False(t, CJCJ.SupportsVersion("0.0.2-alpha.1"))
	assert.False(t, CJCJ.SupportsVersion("not-a-semver"))
	assert.True(t, LTS.SupportsVersion("0.0.1"))
	assert.True(t, Nightly.SupportsVersion("1.2.0-alpha.20260306010001"))
}

func TestParseChannel(t *testing.T) {
	cases := []struct {
		input string
		want  Channel
	}{
		{"lts", LTS}, {"LTS", LTS}, {"Lts", LTS},
		{"sts", STS}, {"STS", STS},
		{"nightly", Nightly}, {"NIGHTLY", Nightly},
		{"cjcj", CJCJ}, {"CJCJ", CJCJ}, {"Cjcj", CJCJ},
	}
	for _, tt := range cases {
		ch, ok := ParseChannel(tt.input)
		assert.True(t, ok, tt.input)
		assert.Equal(t, tt.want, ch, tt.input)
	}
	for _, bad := range []string{"", "stable", "beta", "cjcj-", "LTS "} {
		ch, ok := ParseChannel(bad)
		assert.False(t, ok, bad)
		assert.Equal(t, UnknownChannel, ch)
	}
}

func TestParseToolchainNameAndCJCJVersionFloor(t *testing.T) {
	valid := []struct {
		input   string
		want    ToolchainName
		wantStr string
	}{
		{"lts", ToolchainName{Channel: LTS}, "lts"},
		{"sts", ToolchainName{Channel: STS}, "sts"},
		{"nightly", ToolchainName{Channel: Nightly}, "nightly"},
		{"cjcj", ToolchainName{Channel: CJCJ}, "cjcj"},
		{"CJCJ", ToolchainName{Channel: CJCJ}, "cjcj"},
		{"lts-1.0.5", ToolchainName{Channel: LTS, Version: "1.0.5"}, "lts-1.0.5"},
		{"sts-1.1.0-beta.23", ToolchainName{Channel: STS, Version: "1.1.0-beta.23"}, "sts-1.1.0-beta.23"},
		{"nightly-1.1.0-alpha.20260306010001", ToolchainName{Channel: Nightly, Version: "1.1.0-alpha.20260306010001"}, "nightly-1.1.0-alpha.20260306010001"},
		{"cjcj-0.0.2", ToolchainName{Channel: CJCJ, Version: "0.0.2"}, "cjcj-0.0.2"},
		{"CJCJ-0.0.10", ToolchainName{Channel: CJCJ, Version: "0.0.10"}, "cjcj-0.0.10"},
		{"cjcj-0.0", ToolchainName{Channel: CJCJ, Version: "0.0"}, "cjcj-0.0"},
		{"cjcj-win32-x64", ToolchainName{Channel: CJCJ, Host: "win32-x64"}, "cjcj-win32-x64"},
		{"cjcj-linux-x64-wasm", ToolchainName{Channel: CJCJ, Target: "linux-x64-wasm"}, "cjcj-linux-x64-wasm"},
		{"cjcj-0.0.2-linux-x64-wasm", ToolchainName{Channel: CJCJ, Version: "0.0.2", Target: "linux-x64-wasm"}, "cjcj-0.0.2-linux-x64-wasm"},
		{"cjcj-0.0.2-win32-x64", ToolchainName{Channel: CJCJ, Version: "0.0.2", Host: "win32-x64"}, "cjcj-0.0.2-win32-x64"},
		{"sts-1.1.0-beta.23-linux-x64-ohos", ToolchainName{Channel: STS, Version: "1.1.0-beta.23", Target: "linux-x64-ohos"}, "sts-1.1.0-beta.23-linux-x64-ohos"},
		{"1.0.5", ToolchainName{Channel: UnknownChannel, Version: "1.0.5"}, "1.0.5"},
		{"0.0.2", ToolchainName{Channel: UnknownChannel, Version: "0.0.2"}, "0.0.2"},
		{"my-sdk", ToolchainName{Custom: "my-sdk"}, "my-sdk"},
		{"cjc-custom", ToolchainName{Custom: "cjc-custom"}, "cjc-custom"},
	}
	for _, tt := range valid {
		t.Run(tt.input, func(t *testing.T) {
			got, err := ParseToolchainName(tt.input)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.wantStr, got.String())
		})
	}

	// Reject cjcj versions < 0.0.2 or malformed concrete cjcj versions
	for _, rejected := range []string{
		"cjcj-0.0.1",
		"cjcj-0.0.0",
		"cjcj-0.0.2-alpha.1",
		"cjcj-0.0.1-linux-x64",
		"cjcj-0.0.1-linux-x64-wasm",
		"cjcj-customtag",
	} {
		t.Run("reject_"+rejected, func(t *testing.T) {
			_, err := ParseToolchainName(rejected)
			var unsupportedErr *cjverr.UnsupportedChannelVersionError
			require.ErrorAs(t, err, &unsupportedErr)
			assert.Equal(t, cjverr.ErrorCodeUnsupportedChannelVersion, unsupportedErr.Code())
			assert.Equal(t, "cjcj", unsupportedErr.Channel)
			assert.Equal(t, "0.0.2", unsupportedErr.MinVersion)
			require.ErrorContains(t, err, "0.0.2")
		})
	}

	for _, invalid := range []string{"", "+lts", "foo/bar", ".", "..", "cjcj-"} {
		_, err := ParseToolchainName(invalid)
		assert.Error(t, err, invalid)
	}

	for _, scratch := range []string{"dev.staging", "dev.old", ".fstx-dev", "cjcj-0.0.2.staging", "DEV.OLD..."} {
		_, err := ParseToolchainName(scratch)
		require.ErrorContains(t, err, "reserved for installation recovery", scratch)
	}

	// Valid edge-case custom names (leading dot, non-reserved prefix)
	for _, okCustom := range []string{".local-sdk", "con-sdk", "com10", "lpt0"} {
		got, err := ParseToolchainName(okCustom)
		require.NoError(t, err, okCustom)
		assert.Equal(t, ToolchainName{Custom: okCustom}, got)
	}

	// Reject Windows illegal filename chars (NTFS ADS ':', <>"|?*), control chars,
	// trailing dots/spaces, and reserved DOS device basenames.
	for _, illegal := range []string{
		"lts:ads",
		"my-sdk:stream",
		"bad<name",
		"bad>name",
		`bad"name`,
		"bad|name",
		"bad?name",
		"bad*name",
		"bad\x00name",
		"bad\x07name",
		"bad\nname",
		"my-sdk.",
		"my-sdk...",
		"my-sdk /",
		"CON",
		"con",
		"PRN",
		"AUX",
		"NUL",
		"nul.sdk",
		"COM1",
		"com9",
		"LPT1",
		"lpt9.custom",
	} {
		_, err := ParseToolchainName(illegal)
		require.Error(t, err, "expected error for %q", illegal)
	}
}

func TestSelectorsAndVersionComparison(t *testing.T) {
	assert.True(t, IsVersionSelector("0.0"))
	assert.True(t, IsVersionSelector("1.2"))
	assert.True(t, IsVersionSelector("2026-10-04"))
	assert.False(t, IsVersionSelector("0.0.2"))

	assert.True(t, MatchesVersionSelector("0.0", "0.0.2"))
	assert.False(t, MatchesVersionSelector("0.0", "0.0.2-alpha.1"))
	assert.True(t, MatchesVersionSelector("2026-10-04", "1.3.0-alpha.20261004001050"))
	assert.False(t, MatchesVersionSelector("2026-02-30", "1.3.0-alpha.20260230000000"))

	assert.Equal(t, 0, CompareVersions("0.0.2", "0.0.2"))
	assert.Equal(t, -1, CompareVersions("0.0.1", "0.0.2"))
	assert.Equal(t, 1, CompareVersions("0.0.2", "0.0.2-beta.1"))
	assert.Equal(t, 1, CompareVersions("1.0.0", "not-a-version"))
	assert.Equal(t, -1, CompareVersions("aaa", "bbb"))
}
