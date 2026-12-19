package target

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNormalize(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"", ""},
		{"  OHOS_arm32  ", "ohos-arm32"},
		{"Android", "android"},
		{"ios", "ios"},
		{"WASM", "wasm"},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got, err := Normalize(tt.input)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestNormalizeRejectsInvalidTargets(t *testing.T) {
	for _, input := range []string{"ohos/arm32", "ohos\\arm32", "linux-x64-ohos", "win32-x64", "ohos-arm64", "ohos-x64", "ohos--arm32"} {
		_, err := Normalize(input)
		assert.Error(t, err, "should reject %q", input)
	}
}

func TestNormalizeListSplitsCommaSeparatedTargets(t *testing.T) {
	got, err := NormalizeList([]string{"ohos, android", "OHOS_arm32", "wasm"})
	require.NoError(t, err)
	assert.Equal(t, []string{"ohos", "android", "ohos-arm32", "wasm"}, got)
}

func TestNormalizeListRejectsEmptyTargetEntries(t *testing.T) {
	_, err := NormalizeList([]string{"ohos,,android"})
	assert.Error(t, err)
}

func TestHostTuple(t *testing.T) {
	tests := []struct {
		goos, goarch string
		want         string
	}{
		{"windows", "amd64", "win32-x64"},
		{"darwin", "arm64", "darwin-arm64"},
		{"darwin", "amd64", "darwin-x64"},
		{"linux", "arm64", "linux-arm64"},
		{"linux", "amd64", "linux-x64"},
		{"openharmony", "arm64", "ohos-arm64"},
		{"openharmony", "amd64", "ohos-x64"},
	}
	for _, tt := range tests {
		t.Run(tt.goos+"-"+tt.goarch, func(t *testing.T) {
			got, err := HostIdentity(tt.goos, tt.goarch)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got.Tuple())
		})
	}
}

func TestCurrentHostTuple(t *testing.T) {
	tuple, err := CurrentHostTuple("linux-amd64")
	require.NoError(t, err)
	assert.Equal(t, "linux-x64", tuple)

	_, err = CurrentHostTuple("linux")
	assert.Error(t, err)
}

func TestOpenHarmonyHostIdentity(t *testing.T) {
	id, err := CurrentHostIdentity("openharmony-arm64")
	require.NoError(t, err)
	assert.Equal(t, "ohos-arm64", id.Tuple())
	stdx, err := id.StdxPlatform()
	require.NoError(t, err)
	assert.Equal(t, "ohos-aarch64", stdx)
	x64, err := CurrentHostIdentity("openharmony-amd64")
	require.NoError(t, err)
	assert.Equal(t, "ohos-x64", x64.Tuple())
	stdx, err = x64.StdxPlatform()
	require.NoError(t, err)
	assert.Equal(t, "ohos-x64", stdx)
	_, err = HostIdentity("openharmony", "386")
	assert.Error(t, err)
}

func TestParseTuple(t *testing.T) {
	parts, err := ParseTuple("linux-x64-ohos-arm32")
	require.NoError(t, err)
	assert.Equal(t, "linux-x64", parts.Host)
	assert.Equal(t, "ohos-arm32", parts.Environment)

	native, err := ParseTuple("darwin-arm64")
	require.NoError(t, err)
	assert.Equal(t, "darwin-arm64", native.Host)
	assert.Empty(t, native.Environment)

	for _, tuple := range []string{"linux-x64-wasm", "win32-x64-wasm", "darwin-arm64-wasm"} {
		id, err := ParseIdentity(tuple)
		require.NoError(t, err)
		assert.True(t, id.IsTargetVariant())
		stdx, err := id.StdxPlatform()
		require.NoError(t, err)
		assert.Equal(t, "wasm32-wasi", stdx)
	}
}

func TestParseTupleRejectsMalformedTargetSuffix(t *testing.T) {
	for _, tuple := range []string{"linux-x64-", "linux-x64-ohos--arm32"} {
		_, err := ParseTuple(tuple)
		assert.Error(t, err, "should reject %q", tuple)
	}
}

func TestStdxPlatformForEnvironment(t *testing.T) {
	tests := []struct {
		environment string
		want        string
	}{
		{"ohos", "ohos-aarch64"},
		{"ohos-x64", "ohos-x64"},
		{"android", "android-aarch64"},
		{"android-arm32", "android-arm32"},
		{"ios", "ios-aarch64"},
		{"ios-simulator", "ios-simulator-aarch64"},
		{"ios-simulator-x64", "ios-simulator-x64"},
		{"wasm", "wasm32-wasi"},
		{"wasm32-wasi", "wasm32-wasi"},
	}
	for _, tt := range tests {
		t.Run(tt.environment, func(t *testing.T) {
			got, err := StdxPlatformForEnvironment(tt.environment)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}

	_, err := StdxPlatformForEnvironment("")
	assert.Error(t, err)
}

func TestSplitVariantSuffixRequiresValidTuple(t *testing.T) {
	version, tuple := SplitVariantSuffix("1.1.0-beta-linux-x64-ohos")
	assert.Equal(t, "1.1.0-beta", version)
	assert.Equal(t, "linux-x64-ohos", tuple)

	version, tuple = SplitVariantSuffix("0.0.2-linux-x64-wasm")
	assert.Equal(t, "0.0.2", version)
	assert.Equal(t, "linux-x64-wasm", tuple)

	version, tuple = SplitVariantSuffix("1.1.0-beta-linux-x64ohos")
	assert.Equal(t, "1.1.0-beta-linux-x64ohos", version)
	assert.Empty(t, tuple)
}
