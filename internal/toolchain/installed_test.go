package toolchain

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Zxilly/cjv/internal/config/configtest"
	"github.com/Zxilly/cjv/internal/target"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestListInstalledAndFindInstalled(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)

	// Nil before toolchains dir exists
	installed, err := ListInstalled()
	require.NoError(t, err)
	assert.Nil(t, installed)

	tcDir := filepath.Join(home, "toolchains")
	for _, name := range []string{"sts-2.0.0", "lts-1.0.5", "cjcj-0.0.2", "lts-1.0.6.staging", "lts-1.0.4.old"} {
		require.NoError(t, os.MkdirAll(filepath.Join(tcDir, name), 0o755))
	}
	require.NoError(t, os.WriteFile(filepath.Join(tcDir, "stray.txt"), []byte("x"), 0o644))

	installed, err = ListInstalled()
	require.NoError(t, err)
	assert.Equal(t, []string{"cjcj-0.0.2", "lts-1.0.5", "sts-2.0.0"}, installed)

	// Bare version finds LTS/STS/Nightly
	bare, err := ParseToolchainName("1.0.5")
	require.NoError(t, err)
	dir, err := FindInstalled(bare)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(tcDir, "lts-1.0.5"), dir)
}

func TestCJCJBareVersionAndBareSelectorIsolation(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)

	tcDir := filepath.Join(home, "toolchains")
	require.NoError(t, os.MkdirAll(filepath.Join(tcDir, "cjcj-0.0.2"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(tcDir, "cjcj-0.0.5"), 0o755))

	// Explicit cjcj-0.0.2 and cjcj-0.0 succeed
	explicit, err := ParseToolchainName("cjcj-0.0.2")
	require.NoError(t, err)
	dir, err := FindInstalled(explicit)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(tcDir, "cjcj-0.0.2"), dir)

	explicitSelector, err := ParseToolchainName("cjcj-0.0")
	require.NoError(t, err)
	dir, err = FindInstalled(explicitSelector)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(tcDir, "cjcj-0.0.5"), dir)

	// Bare "0.0.2" MUST NOT match cjcj-0.0.2!
	bareExact, err := ParseToolchainName("0.0.2")
	require.NoError(t, err)
	_, err = FindInstalled(bareExact)
	assert.ErrorIs(t, err, os.ErrNotExist)

	// Bare selector "0.0" MUST NOT match cjcj-0.0.2 or cjcj-0.0.5!
	bareSelector, err := ParseToolchainName("0.0")
	require.NoError(t, err)
	_, err = FindInstalled(bareSelector)
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func TestSelectorsAndExplicitHostAliases(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	for _, name := range []string{"sts-1.2.1", "sts-1.2.10", "sts-1.2.11-beta.1", "nightly-1.3.0-alpha.20261004001050"} {
		require.NoError(t, os.MkdirAll(filepath.Join(home, "toolchains", name), 0o755))
	}
	for _, tc := range []struct{ input, actual string }{
		{"1.2", "sts-1.2.10"},
		{"sts-1.2", "sts-1.2.10"},
		{"nightly-2026-10-04", "nightly-1.3.0-alpha.20261004001050"},
	} {
		parsed, err := ParseToolchainName(tc.input)
		require.NoError(t, err)
		dir, err := FindInstalled(parsed)
		require.NoError(t, err)
		assert.Equal(t, tc.actual, filepath.Base(dir))
	}

	host, err := target.CurrentHostTuple("")
	require.NoError(t, err)
	dir := filepath.Join(home, "toolchains", "sts-1.0.0")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, WriteInstallation(dir, Installation{Release: "sts-1.0.0", Tuple: host}))
	for _, input := range []string{"sts-1.0.0-" + host, "sts-1.0-" + host, "1.0.0-" + host, "1.0-" + host} {
		parsed, err := ParseToolchainName(input)
		require.NoError(t, err)
		actual, err := FindInstalled(parsed)
		require.NoError(t, err)
		assert.Equal(t, dir, actual)
	}
}

func TestHostTargetsWithCJCJ(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	host, err := target.CurrentHostTuple("")
	require.NoError(t, err)

	hostDir := filepath.Join(home, "toolchains", "cjcj")
	require.NoError(t, os.MkdirAll(hostDir, 0o755))
	require.NoError(t, WriteInstallation(hostDir, Installation{Release: "cjcj-0.0.2", Tuple: host}))

	targetIdentity := "cjcj-" + host + "-wasm"
	targetDir := filepath.Join(home, "toolchains", targetIdentity)
	require.NoError(t, os.MkdirAll(targetDir, 0o755))
	require.NoError(t, WriteInstallation(targetDir, Installation{Release: "cjcj-0.0.2-" + host + "-wasm", Tuple: host + "-wasm"}))

	ht, err := ReadHostTargets(hostDir)
	require.NoError(t, err)
	envs, err := ht.Installed()
	require.NoError(t, err)
	assert.Equal(t, []string{"wasm"}, envs)
}
