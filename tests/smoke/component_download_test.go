//go:build smoke

package smoke

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/component"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/dist"
	sdktarget "github.com/Zxilly/cjv/internal/target"
	"github.com/Zxilly/cjv/internal/toolchain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSmokeRealComponentDownloads_LTSSTS(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
	defer cancel()

	// The production distribution source against the default manifest: the
	// same resolution `cjv component add` performs.
	settings := config.DefaultSettings()
	source, err := dist.NewSource(&settings)
	require.NoError(t, err)
	mf, err := source.Manifest(ctx)
	require.NoError(t, err)
	platformKey, err := sdktarget.CurrentTargetTuple("", "")
	require.NoError(t, err)

	downloadsDir := t.TempDir()
	for _, ch := range []toolchain.Channel{toolchain.LTS, toolchain.STS} {
		versions, err := mf.ListVersions(ch, platformKey)
		require.NoError(t, err)
		for _, name := range component.KnownComponents() {
			componentTuple, stdxPlatform := "", ""
			if name == component.Stdx {
				componentTuple = platformKey
				stdxPlatform, err = sdktarget.StdxPlatformForTuple(platformKey)
				require.NoError(t, err)
			}

			// Optional archives can be published independently within a channel.
			// Find the newest SDK that advertises this specific component for the
			// runner. Do not fall back after a published archive fails to install.
			var version string
			for _, candidate := range versions {
				_, err := mf.ComponentDownload(ch, candidate, string(name), stdxPlatform)
				if err == nil {
					version = candidate
					break
				}
				var unpublished *cjverr.ComponentNotPublishedError
				require.ErrorAs(t, err, &unpublished)
			}
			require.NotEmpty(t, version, "%s has no %s component release for %s", ch, name, platformKey)
			tc := toolchain.ToolchainName{Channel: ch, Version: version}

			t.Run(fmt.Sprintf("%s/%s", tc.String(), name), func(t *testing.T) {
				roots := component.Roots{
					TcDir:   t.TempDir(),
					DocsDir: t.TempDir(),
					StdxDir: t.TempDir(),
				}

				require.NoError(t, component.InstallFromSource(ctx, roots, tc, name, componentTuple, downloadsDir, false, source, nil))
				assert.True(t, component.IsInstalled(roots.TcDir, name))

				manifest, err := component.ReadManifest(roots.TcDir, name)
				require.NoError(t, err)
				assert.NotEmpty(t, manifest)
				assertSmokeComponentFileExists(t, roots, name, manifest[0])
			})
		}
	}
}

func assertSmokeComponentFileExists(t *testing.T, roots component.Roots, name component.Name, relPath string) {
	t.Helper()

	base := roots.DocsDir
	switch name {
	case component.Stdx:
		base = roots.StdxDir
	case component.Docs:
		base = filepath.Join(roots.DocsDir, "main")
	case component.StdxDocs:
		base = filepath.Join(roots.DocsDir, "stdx")
	}
	assert.FileExists(t, filepath.Join(base, filepath.FromSlash(relPath)))
}
