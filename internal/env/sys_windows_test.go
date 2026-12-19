//go:build windows

package env

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Zxilly/cjv/internal/config/configtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildProxyEnvCollapsesWindowsEnvKeyCasing(t *testing.T) {
	baseEnv := []string{
		"Path=C:\\Windows",
		"path=C:\\Tools",
		"cjv_toolchain=old",
	}
	cfg := &envConfig{
		Vars:        map[string]string{},
		PathPrepend: []string{"C:\\SDK\\tools\\bin"},
	}

	result := buildProxyEnv(baseEnv, proxyEnvContext{
		Cfg: cfg, CjvBinDir: `C:\Users\user\.cjv\bin`, ToolchainBinDir: `C:\SDK\bin`,
		Recursion: 1, ToolchainName: "lts-1.0.5",
	})

	assert.Equal(t, 1, countEnvKeys(result, "PATH"))
	assert.Equal(t, 1, countEnvKeys(result, "CJV_TOOLCHAIN"))
	assert.Equal(t, 1, countEnvKeys(result, "CJV_RECURSION_COUNT"))

	val, _ := LookupValue(result, "PATH")
	pathParts := strings.Split(val, ";")
	assert.Equal(t, `C:\Users\user\.cjv\bin`, pathParts[0])
	assert.Equal(t, `C:\SDK\bin`, pathParts[len(pathParts)-1])
	assert.Contains(t, pathParts, `C:\SDK\tools\bin`)

	tcVal, _ := LookupValue(result, "CJV_TOOLCHAIN")
	assert.Equal(t, "lts-1.0.5", tcVal)
}

func TestRuntimePreservesWindowsEnvironmentCasing(t *testing.T) {
	configtest.Isolate(t, t.TempDir())
	rt, err := RuntimeForToolchain(t.TempDir(), "lts-1.0.5")
	require.NoError(t, err)
	base := []string{"Path=C:\\old", "path=C:\\caller", "cangjie_home=C:\\old-sdk", "=D:=D:\\work"}
	for _, got := range [][]string{rt.ProxyEnv(base, 0), rt.ToolchainEnv(base)} {
		assert.Equal(t, 1, countEnvKeys(got, "PATH"))
		assert.Equal(t, 1, countEnvKeys(got, "CANGJIE_HOME"))
		path, _ := LookupValue(got, "PATH")
		assert.Contains(t, filepath.SplitList(path), "C:\\caller")
		assert.NotContains(t, filepath.SplitList(path), "C:\\old")
		assert.Contains(t, got, "=D:=D:\\work")
	}
}

func TestProcessNameFindsCurrentProcessAndRejectsMissingPID(t *testing.T) {
	name, err := processName(os.Getpid())
	require.NoError(t, err)
	assert.NotEmpty(t, name)

	_, err = processName(-1)
	require.Error(t, err)
}

func countEnvKeys(env []string, key string) int {
	count := 0
	for _, entry := range env {
		k, _, ok := strings.Cut(entry, "=")
		if ok && strings.EqualFold(k, key) {
			count++
		}
	}
	return count
}
