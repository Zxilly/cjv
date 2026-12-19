package component

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/toolchain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRootsSpecAndAvailableComponents(t *testing.T) {
	home := t.TempDir()
	t.Setenv(config.EnvHome, home)

	roots, err := RootsFor("cjcj-0.0.2")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(home, "toolchains", "cjcj-0.0.2"), roots.TcDir)
	assert.Equal(t, filepath.Join(home, "docs", "cjcj-0.0.2"), roots.DocsDir)
	assert.Equal(t, filepath.Join(home, "stdx", "cjcj-0.0.2"), roots.StdxDir)

	docsSpec, err := SpecFor(Docs)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(roots.DocsDir, "main"), docsSpec.InstallRoot(roots))

	stdxSpec, err := SpecFor(Stdx)
	require.NoError(t, err)
	assert.Equal(t, roots.StdxDir, stdxSpec.InstallRoot(roots))

	// Unresolved channel returns empty
	assert.Empty(t, AvailableComponents(toolchain.ToolchainName{Channel: toolchain.LTS}, "linux-x64"))

	// LTS supports docs, stdx, stdx-docs
	assert.Equal(t, []Name{Docs, Stdx, StdxDocs}, AvailableComponents(toolchain.ToolchainName{Channel: toolchain.LTS, Version: "1.0.5"}, "linux-x64"))

	// CJCJ supports ONLY stdx (not docs or stdx-docs)
	assert.Equal(t, []Name{Stdx}, AvailableComponents(toolchain.ToolchainName{Channel: toolchain.CJCJ, Version: "0.0.2"}, "linux-x64"))

	got, err := NormalizeList([]string{"stdx", "docs,stdx-docs", "stdx"})
	require.NoError(t, err)
	assert.Equal(t, []Name{Stdx, Docs, StdxDocs}, got)
	_, err = NormalizeList([]string{"unknown"})
	assert.Error(t, err)
}

func TestApplyEnv(t *testing.T) {
	home := t.TempDir()
	t.Setenv(config.EnvHome, home)
	tcName := "cjcj-0.0.2"
	tcDir := filepath.Join(home, "toolchains", tcName)
	require.NoError(t, os.MkdirAll(tcDir, 0o755))

	vars := map[string]string{}
	ApplyEnv(vars, tcDir)
	assert.Empty(t, vars)

	require.NoError(t, WriteManifest(tcDir, Stdx, []string{"dynamic/libfoo.so"}))
	ApplyEnv(vars, tcDir)

	stdxRoot, err := config.StdxDirFor(tcName)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(stdxRoot, "dynamic"), vars[EnvStdxDynamic])
	assert.Equal(t, filepath.Join(stdxRoot, "static"), vars[EnvStdxStatic])
}

func TestManifestAndSharedAssetRemoval(t *testing.T) {
	tcDir := t.TempDir()
	docsRoot := t.TempDir()
	stdxDir := t.TempDir()
	roots := Roots{TcDir: tcDir, DocsDir: docsRoot, StdxDir: stdxDir}

	require.NoError(t, os.MkdirAll(filepath.Join(stdxDir, "dynamic"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(stdxDir, "static"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(stdxDir, "dynamic", "libfoo.so"), []byte("x"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(stdxDir, "static", "libfoo.a"), []byte("y"), 0o644))
	require.NoError(t, WriteManifest(tcDir, Stdx, []string{"dynamic/libfoo.so", "static/libfoo.a"}))

	got, err := ReadManifest(tcDir, Stdx)
	require.NoError(t, err)
	assert.Equal(t, []string{"dynamic/libfoo.so", "static/libfoo.a"}, got)
	installed, err := ListInstalled(tcDir)
	require.NoError(t, err)
	assert.Equal(t, []Name{Stdx}, installed)

	require.NoError(t, Remove(roots, Stdx))
	assert.NoDirExists(t, filepath.Join(stdxDir, "dynamic"))
	assert.NoDirExists(t, filepath.Join(stdxDir, "static"))
	assert.False(t, IsInstalled(tcDir, Stdx))

	// Shared assets under the same root stay alive when another component claims them
	sharedName := Name("docs-copy")
	specs[sharedName] = Spec{
		Name:              sharedName,
		Location:          InstallLocation{Anchor: AnchorDocs, Subdir: "main"},
		SupportedChannels: specs[Docs].SupportedChannels,
	}
	t.Cleanup(func() { delete(specs, sharedName) })

	mainDir := filepath.Join(docsRoot, "main")
	require.NoError(t, os.MkdirAll(mainDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(mainDir, "shared.css"), []byte("shared"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(mainDir, "docs-only.js"), []byte("docs"), 0o644))
	require.NoError(t, WriteManifest(tcDir, Docs, []string{"shared.css", "docs-only.js"}))
	require.NoError(t, WriteManifest(tcDir, sharedName, []string{"shared.css"}))

	require.NoError(t, Remove(roots, Docs))
	assert.FileExists(t, filepath.Join(mainDir, "shared.css"))
	assert.NoFileExists(t, filepath.Join(mainDir, "docs-only.js"))
	assert.True(t, IsInstalled(tcDir, sharedName))
	assert.False(t, IsInstalled(tcDir, Docs))
}
