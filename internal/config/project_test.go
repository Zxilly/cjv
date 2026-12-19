package config

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseToolchainFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), ToolchainFileName)
	require.NoError(t, os.WriteFile(path, []byte("[toolchain]\nchannel = \"cjcj\"\ncomponents = [\"stdx\"]\ntargets = [\"wasm\"]\n"), 0o644))

	tc, err := ParseToolchainFile(path)
	require.NoError(t, err)
	assert.Equal(t, "cjcj", tc.Toolchain.Channel)
	assert.Equal(t, []string{"stdx"}, tc.Toolchain.Components)
	assert.Equal(t, []string{"wasm"}, tc.Toolchain.Targets)

	require.NoError(t, os.WriteFile(path, []byte("[toolchain\nchannel"), 0o644))
	_, err = ParseToolchainFile(path)
	assert.Error(t, err)

	_, err = ParseToolchainFile(filepath.Join(t.TempDir(), "nonexistent.toml"))
	assert.Error(t, err)
}

func TestResolveToolchainPriorityAndPath(t *testing.T) {
	isolateForTest(t, t.TempDir())
	t.Setenv(EnvToolchain, "")

	// 1. Default toolchain
	dir := t.TempDir()
	s := DefaultSettings()
	_, _, err := ResolveToolchain(&s, dir)
	require.Error(t, err)

	s.DefaultToolchain = "lts-1.0.5"
	name, src, err := ResolveToolchain(&s, dir)
	require.NoError(t, err)
	assert.Equal(t, "lts-1.0.5", name)
	assert.Equal(t, SourceDefault, src)

	// 2. cangjie-sdk.toml with targets & empty channel hint
	require.NoError(t, os.WriteFile(filepath.Join(dir, ToolchainFileName), []byte("[toolchain]\nchannel = \"\"\n"), 0o644))
	_, err = ResolveToolchainConfig(&s, dir)
	require.ErrorContains(t, err, "cjcj")

	require.NoError(t, os.WriteFile(filepath.Join(dir, ToolchainFileName), []byte("[toolchain]\nchannel = \"sts\"\ntargets = [\"ohos\", \"android\"]\n"), 0o644))
	cfg, err := ResolveToolchainConfig(&s, dir)
	require.NoError(t, err)
	assert.Equal(t, "sts", cfg.Name)
	assert.Equal(t, SourceToolchainFile, cfg.Source)
	assert.Equal(t, []string{"ohos", "android"}, cfg.Targets)

	// 3. Directory override beats cangjie-sdk.toml at same level
	s.Overrides[NormalizePath(dir)] = "cjcj-0.0.2"
	name, src, err = ResolveToolchain(&s, dir)
	require.NoError(t, err)
	assert.Equal(t, "cjcj-0.0.2", name)
	assert.Equal(t, SourceOverride, src)

	// 4. Env beats directory override
	t.Setenv(EnvToolchain, "nightly")
	name, src, err = ResolveToolchain(&s, dir)
	require.NoError(t, err)
	assert.Equal(t, "nightly", name)
	assert.Equal(t, SourceEnv, src)
	t.Setenv(EnvToolchain, "")

	// 5. Absolute toolchain.path in cangjie-sdk.toml
	project, sdk := t.TempDir(), t.TempDir()
	tfPath := filepath.Join(project, ToolchainFileName)
	require.NoError(t, os.WriteFile(tfPath, []byte(fmt.Sprintf("[toolchain]\npath = '%s'\n", sdk)), 0o644))
	selected, err := ResolveToolchainConfig(&s, project)
	require.NoError(t, err)
	assert.Equal(t, filepath.Clean(sdk), selected.Name)
	assert.Equal(t, SourceToolchainFile, selected.Source)

	for _, body := range []string{"[toolchain]\npath = 'relative/sdk'\n", fmt.Sprintf("[toolchain]\npath = '%s'\nchannel = 'sts'\n", sdk)} {
		require.NoError(t, os.WriteFile(tfPath, []byte(body), 0o644))
		_, err = ParseToolchainFile(tfPath)
		require.Error(t, err)
	}

	assert.True(t, filepath.IsAbs(NormalizePath(".")))
	assert.Equal(t, "environment (CJV_TOOLCHAIN)", SourceEnv.String())
	assert.Equal(t, "directory override", SourceOverride.String())
	assert.Equal(t, "cangjie-sdk.toml", SourceToolchainFile.String())
	assert.Equal(t, "default toolchain", SourceDefault.String())
	assert.Equal(t, "unknown", OverrideSource(99).String())
}
