package env

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/Zxilly/cjv/internal/component"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/config/configtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var sep = string(os.PathListSeparator)

func TestLoadToolchainEnvAppliesComponentEnv(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	tcDir := filepath.Join(home, "toolchains", "lts-1.0.5")
	require.NoError(t, os.MkdirAll(tcDir, 0o755))
	require.NoError(t, component.WriteManifest(tcDir, component.Stdx, []string{"dynamic/libfoo.so"}))
	stdxRoot, err := config.StdxDirFor("lts-1.0.5")
	require.NoError(t, err)

	got := loadToolchainEnv(tcDir)

	assert.Equal(t, tcDir, got.Vars["CANGJIE_HOME"])
	assert.Equal(t, filepath.Join(stdxRoot, "dynamic"), got.Vars[component.EnvStdxDynamic])
}

func TestLoadToolchainEnv_DerivesCangjieHome(t *testing.T) {
	tcDir := t.TempDir()
	cfg := loadToolchainEnv(tcDir)
	assert.Equal(t, tcDir, cfg.Vars["CANGJIE_HOME"])
}

func TestBuildProxyEnv(t *testing.T) {
	baseEnv := []string{
		"PATH=/usr/bin" + sep + "/home/user/.cjv/bin",
		"HOME=/home/user",
	}

	cfg := &envConfig{
		Vars:        map[string]string{"CANGJIE_HOME": "/sdk"},
		PathPrepend: []string{"/sdk/bin", "/sdk/tools/bin"},
	}

	result := buildProxyEnv(baseEnv, proxyEnvContext{
		Cfg: cfg, CjvBinDir: "/home/user/.cjv/bin", ToolchainBinDir: "/sdk/bin",
	})

	assertEnvContains(t, result, "CANGJIE_HOME=/sdk")

	pathVal := findEnvValue(result, "PATH")
	parts := strings.Split(pathVal, sep)
	assert.Equal(t, "/home/user/.cjv/bin", parts[0])
	assert.Contains(t, pathVal, "/sdk/bin")
	assertEnvContains(t, result, "CJV_RECURSION_COUNT=1")
}

func TestBuildProxyEnvPreservesExisting(t *testing.T) {
	baseEnv := []string{
		"PATH=/usr/bin",
		"HOME=/home/user",
		"CUSTOM_VAR=hello",
	}

	cfg := &envConfig{
		Vars: map[string]string{"NEW_VAR": "world"},
	}

	result := buildProxyEnv(baseEnv, proxyEnvContext{
		Cfg: cfg, CjvBinDir: "/home/user/.cjv/bin", ToolchainBinDir: "/sdk/bin",
	})

	assertEnvContains(t, result, "HOME=/home/user")
	assertEnvContains(t, result, "CUSTOM_VAR=hello")
	assertEnvContains(t, result, "NEW_VAR=world")
}

func TestBuildProxyEnvIncrementsRecursion(t *testing.T) {
	baseEnv := []string{"PATH=/usr/bin"}
	cfg := newEnvConfig()

	result := buildProxyEnv(baseEnv, proxyEnvContext{Cfg: cfg, Recursion: 5})
	assertEnvContains(t, result, "CJV_RECURSION_COUNT=6")
}

func assertEnvContains(t *testing.T, env []string, expected string) {
	t.Helper()
	if slices.Contains(env, expected) {
		return
	}
	t.Errorf("env does not contain %q, got: %v", expected, env)
}

func findEnvValue(env []string, key string) string {
	val, _ := LookupValue(env, key)
	return val
}

func TestBuildProxyEnv_EmptyBaseEnv(t *testing.T) {
	cfg := newEnvConfig()
	cfg.PathPrepend = []string{"/sdk/bin"}

	result := buildProxyEnv(nil, proxyEnvContext{
		Cfg: cfg, CjvBinDir: "/cjv/bin", ToolchainBinDir: "/tc/bin", ToolchainName: "lts-1.0.5",
	})

	pathValue := findEnvValue(result, "PATH")
	assert.Contains(t, pathValue, "/cjv/bin")
	assert.Contains(t, pathValue, "/sdk/bin")
}

func TestBuildProxyEnv_ToolchainVarsOverrideBase(t *testing.T) {
	cfg := newEnvConfig()
	cfg.Vars["CANGJIE_HOME"] = "/new/sdk"

	baseEnv := []string{"CANGJIE_HOME=/old/sdk", "OTHER=keep"}
	result := buildProxyEnv(baseEnv, proxyEnvContext{
		Cfg: cfg, CjvBinDir: "/cjv/bin", ToolchainBinDir: "/tc/bin",
	})

	assert.Equal(t, "/new/sdk", findEnvValue(result, "CANGJIE_HOME"))
}

func TestBuildProxyEnv_PathDeduplication(t *testing.T) {
	cfg := newEnvConfig()
	baseEnv := []string{"PATH=/cjv/bin" + sep + "/usr/bin"}

	result := buildProxyEnv(baseEnv, proxyEnvContext{
		Cfg: cfg, CjvBinDir: "/cjv/bin", ToolchainBinDir: "/tc/bin",
	})

	pathValue := findEnvValue(result, "PATH")
	count := 0
	for p := range strings.SplitSeq(pathValue, sep) {
		if p == "/cjv/bin" {
			count++
		}
	}
	assert.Equal(t, 1, count, "PATH should not contain duplicates")
}

func TestBuildProxyEnv_PathAppendAfterBasePath(t *testing.T) {
	cfg := newEnvConfig()
	cfg.PathPrepend = []string{"/sdk/bin"}
	cfg.PathAppend = []string{"/home/user/.cjpm/bin"}
	baseEnv := []string{"PATH=/usr/bin"}

	result := buildProxyEnv(baseEnv, proxyEnvContext{
		Cfg: cfg, CjvBinDir: "/cjv/bin", ToolchainBinDir: "/sdk/bin",
	})

	parts := strings.Split(findEnvValue(result, "PATH"), sep)
	assert.Equal(t, []string{"/cjv/bin", "/sdk/bin", "/usr/bin", "/home/user/.cjpm/bin"}, parts)
}

func TestBuildProxyEnv_SetsToolchainName(t *testing.T) {
	cfg := newEnvConfig()
	result := buildProxyEnv(nil, proxyEnvContext{
		Cfg: cfg, CjvBinDir: "/cjv/bin", ToolchainBinDir: "/tc/bin", ToolchainName: "lts-1.0.5",
	})

	assert.Contains(t, result, "CJV_TOOLCHAIN=lts-1.0.5")
}

func TestBuildProxyEnv_PreservesHiddenWindowsVars(t *testing.T) {
	baseEnv := []string{
		"=C:=C:\\Users\\user",
		"=D:=D:\\Projects",
		"PATH=/usr/bin",
		"HOME=/home/user",
	}

	cfg := newEnvConfig()
	result := buildProxyEnv(baseEnv, proxyEnvContext{
		Cfg: cfg, CjvBinDir: "/cjv/bin", ToolchainBinDir: "/tc/bin",
	})

	assert.Contains(t, result, "=C:=C:\\Users\\user")
	assert.Contains(t, result, "=D:=D:\\Projects")
	assertEnvContains(t, result, "HOME=/home/user")
}

func TestLookPathInEnv_ExtensionHandling(t *testing.T) {
	dir := t.TempDir()
	environ := []string{"PATH=" + dir}

	if runtime.GOOS == "windows" {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "tool"), []byte("data"), 0o644))
		exe := filepath.Join(dir, "tool.exe")
		require.NoError(t, os.WriteFile(exe, []byte("MZ"), 0o644))
		environ = append(environ, "PATHEXT=.COM;.EXE;.BAT;.CMD")

		got, found := LookPathInEnv("tool", environ)
		require.True(t, found)
		assert.Equal(t, exe, got)
	} else {
		exe := filepath.Join(dir, "tool")
		require.NoError(t, os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755))

		got, found := LookPathInEnv("tool", environ)
		require.True(t, found)
		assert.Equal(t, exe, got)
	}

	got, found := LookPathInEnv("definitely-not-present-xyz", environ)
	assert.False(t, found)
	assert.Equal(t, "definitely-not-present-xyz", got)
}

func TestLookPathInEnv_WindowsDottedCommand(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("PATHEXT lookup is Windows-specific")
	}
	dir := t.TempDir()
	exe := filepath.Join(dir, "tool.v1.exe")
	require.NoError(t, os.WriteFile(exe, []byte("MZ"), 0o644))
	environ := []string{"PATH=" + dir, "PATHEXT=.EXE;.CMD"}
	got, found := LookPathInEnv("tool.v1", environ)
	require.True(t, found, "a dot in a command name must not disable PATHEXT lookup")
	assert.Equal(t, exe, got)

	require.NoError(t, os.WriteFile(filepath.Join(dir, "tool.v1.exe.cmd"), []byte("stub"), 0o644))
	got, found = LookPathInEnv("tool.v1.exe", environ)
	require.True(t, found)
	assert.Equal(t, exe, got)
}

func TestRuntimeHonorsBaseLibraryPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows loads SDK libraries through PATH")
	}
	configtest.Isolate(t, t.TempDir())
	key := "LD_LIBRARY_PATH"
	if runtime.GOOS == "darwin" {
		key = "DYLD_LIBRARY_PATH"
	}
	t.Setenv(key, "/construction-process-library")
	sdk := t.TempDir()
	libraryDir := filepath.Join(sdk, "tools", "lib")
	require.NoError(t, os.MkdirAll(libraryDir, 0o755))
	rt, err := RuntimeForToolchain(sdk, "review-sdk")
	require.NoError(t, err)

	for _, mode := range []struct {
		name  string
		build func([]string) []string
	}{
		{"proxy", func(base []string) []string { return rt.ProxyEnv(base, 3) }},
		{"toolchain", rt.ToolchainEnv},
		{"shell", func(base []string) []string {
			script := "unset " + key + "\n"
			if value, ok := LookupValue(base, key); ok {
				quoted := "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
				script = "export " + key + "=" + quoted + "\n"
			}
			script += rt.ShellScript(base, ShellPosix) + "echo \"$" + key + "\""
			cmd := exec.Command("/bin/sh", "-c", script)
			cmd.Env = append([]string{}, base...)
			out, err := cmd.Output()
			require.NoError(t, err)
			return []string{key + "=" + strings.TrimSuffix(string(out), "\n")}
		}},
	} {
		t.Run(mode.name, func(t *testing.T) {
			base := []string{"PATH=/caller/bin", key + "=/caller-library"}
			got := mode.build(base)
			value, ok := LookupValue(got, key)
			require.True(t, ok)
			assert.Equal(t, libraryDir+string(os.PathListSeparator)+"/caller-library", value)
			assert.Equal(t, []string{"PATH=/caller/bin", key + "=/caller-library"}, base)

			repeated, _ := LookupValue(mode.build(got), key)
			assert.Equal(t, value, repeated)
			emptyBase, _ := LookupValue(mode.build(nil), key)
			assert.Equal(t, libraryDir, emptyBase)
		})
	}
}

func TestRuntimeContributionsExcludeInheritedEnvironment(t *testing.T) {
	configtest.Isolate(t, t.TempDir())
	sdk := t.TempDir()
	bin := filepath.Join(sdk, "bin")
	libraryDir := filepath.Join(sdk, "tools", "lib")
	require.NoError(t, os.MkdirAll(bin, 0o755))
	require.NoError(t, os.MkdirAll(libraryDir, 0o755))
	rt, err := RuntimeForToolchain(sdk, "lts-1.0.5")
	require.NoError(t, err)
	base := []string{
		"PATH=/caller/bin", "OTHER=keep", "CJV_TOOLCHAIN=old", "CJV_RECURSION_COUNT=5",
		"LD_LIBRARY_PATH=/caller-library", "DYLD_LIBRARY_PATH=/caller-library",
	}
	contributed := rt.Contributions(base)
	assert.Equal(t, sdk, contributed.Vars["CANGJIE_HOME"])
	assert.NotContains(t, contributed.Vars, "OTHER")
	assert.NotContains(t, contributed.Vars, "CJV_TOOLCHAIN")
	assert.NotContains(t, contributed.Vars, "CJV_RECURSION_COUNT")
	assert.NotContains(t, contributed.Vars, "LD_LIBRARY_PATH")
	assert.NotContains(t, contributed.Vars, "DYLD_LIBRARY_PATH")
	assert.Contains(t, contributed.PathPrepend, bin)
	assert.NotContains(t, contributed.PathPrepend, "/caller/bin")
	if runtime.GOOS == "windows" {
		assert.Empty(t, contributed.LibraryPathKey)
		assert.Empty(t, contributed.LibraryPathPrepend)
		assert.Contains(t, contributed.PathPrepend, libraryDir)
	} else {
		assert.Equal(t, []string{libraryDir}, contributed.LibraryPathPrepend)
	}

	contributed.Vars["CANGJIE_HOME"] = "/changed"
	contributed.PathPrepend[0] = "/changed"
	if len(contributed.LibraryPathPrepend) > 0 {
		contributed.LibraryPathPrepend[0] = "/changed"
	}
	again := rt.Contributions(base)
	assert.Equal(t, sdk, again.Vars["CANGJIE_HOME"])
	assert.NotContains(t, again.PathPrepend, "/changed")
	assert.NotContains(t, again.LibraryPathPrepend, "/changed")
	prepared := rt.ToolchainEnv(base)
	assert.Empty(t, rt.ShellScript(prepared, DefaultShellType()))
}

func TestRuntimePreservesUnixPathKeyCasing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("environment keys are case insensitive on Windows")
	}
	configtest.Isolate(t, t.TempDir())
	sdk := t.TempDir()
	bin := filepath.Join(sdk, "bin")
	require.NoError(t, os.MkdirAll(bin, 0o755))
	rt, err := RuntimeForToolchain(sdk, "lts-1.0.5")
	require.NoError(t, err)
	base := []string{"PATH=/caller/bin", "path=/unrelated-variable"}
	for _, got := range [][]string{rt.ProxyEnv(base, 0), rt.ToolchainEnv(base)} {
		path, _ := LookupValue(got, "PATH")
		assert.Contains(t, filepath.SplitList(path), bin)
		assert.Contains(t, filepath.SplitList(path), "/caller/bin")
		lowercase, _ := LookupValue(got, "path")
		assert.Equal(t, "/unrelated-variable", lowercase)
	}
}

func TestRuntimePreservesProxyAndToolchainEnvironmentModes(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)
	sdk := filepath.Join(home, "toolchains", "lts-1.0.5")
	bin := filepath.Join(sdk, "bin")
	require.NoError(t, os.MkdirAll(bin, 0o755))
	require.NoError(t, component.WriteManifest(sdk, component.Stdx, []string{"dynamic/libfoo.so"}))
	stdxRoot, err := config.StdxDirFor("lts-1.0.5")
	require.NoError(t, err)
	rt, err := RuntimeForToolchain(sdk, "lts-1.0.5")
	require.NoError(t, err)

	base := []string{"PATH=/caller/bin", "OTHER=keep", "=C:=C:\\work"}
	for _, mode := range []struct {
		name  string
		build func([]string) []string
	}{
		{"proxy", func(base []string) []string { return rt.ProxyEnv(base, 3) }},
		{"toolchain", rt.ToolchainEnv},
	} {
		t.Run(mode.name, func(t *testing.T) {
			got := mode.build(base)
			path, _ := LookupValue(got, "PATH")
			parts := filepath.SplitList(path)
			assert.Contains(t, parts, "/caller/bin")
			assert.Contains(t, got, "OTHER=keep")
			assert.Contains(t, got, "=C:=C:\\work")
			assert.Contains(t, got, component.EnvStdxDynamic+"="+filepath.Join(stdxRoot, "dynamic"))
			if mode.name == "proxy" {
				assert.Equal(t, filepath.Join(home, "bin"), parts[0])
				assert.Contains(t, got, "CJV_RECURSION_COUNT=4")
				assert.Contains(t, got, "CJV_TOOLCHAIN=lts-1.0.5")
			} else {
				assert.Equal(t, bin, parts[0])
				_, recursionSet := LookupValue(got, "CJV_RECURSION_COUNT")
				_, toolchainSet := LookupValue(got, "CJV_TOOLCHAIN")
				assert.False(t, recursionSet)
				assert.False(t, toolchainSet)
			}
		})
	}
}

func TestRuntimeSwitchingToolchainsScrubsOldHomeAndUnsetsManagedVars(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)

	sdk1 := filepath.Join(home, "toolchains", "lts-1.0.5")
	sdk1Bin := filepath.Join(sdk1, "bin")
	sdk1Lib := filepath.Join(sdk1, "tools", "lib")
	require.NoError(t, os.MkdirAll(sdk1Bin, 0o755))
	require.NoError(t, os.MkdirAll(sdk1Lib, 0o755))
	require.NoError(t, component.WriteManifest(sdk1, component.Stdx, []string{"dynamic/libfoo.so"}))

	sdk2 := filepath.Join(home, "toolchains", "cjcj-0.0.2")
	sdk2Bin := filepath.Join(sdk2, "bin")
	require.NoError(t, os.MkdirAll(sdk2Bin, 0o755))

	rt1, err := RuntimeForToolchain(sdk1, "lts-1.0.5")
	require.NoError(t, err)
	rt2, err := RuntimeForToolchain(sdk2, "cjcj-0.0.2")
	require.NoError(t, err)

	base := []string{
		"PATH=" + filepath.Join(home, "caller-bin"),
		"DYLD_FALLBACK_LIBRARY_PATH=" + filepath.Join(sdk1, "third_party", "llvm", "lib"),
	}
	env1 := rt1.ToolchainEnv(base)
	_, hasStdx1 := LookupValue(env1, component.EnvStdxDynamic)
	require.True(t, hasStdx1)

	env2 := rt2.ToolchainEnv(env1)
	path2, _ := LookupValue(env2, "PATH")
	assert.Contains(t, filepath.SplitList(path2), sdk2Bin)
	assert.NotContains(t, filepath.SplitList(path2), sdk1Bin)
	if runtime.GOOS == "windows" {
		assert.NotContains(t, filepath.SplitList(path2), sdk1Lib)
	}
	_, hasStdx2 := LookupValue(env2, component.EnvStdxDynamic)
	assert.False(t, hasStdx2)
	_, hasStdxStatic2 := LookupValue(env2, component.EnvStdxStatic)
	assert.False(t, hasStdxStatic2)
	_, hasDyldFallback2 := LookupValue(env2, "DYLD_FALLBACK_LIBRARY_PATH")
	assert.False(t, hasDyldFallback2)

	scriptPosix := rt2.ShellScript(env1, ShellPosix)
	assert.Contains(t, scriptPosix, "unset "+component.EnvStdxDynamic+"\n")
	assert.Contains(t, scriptPosix, "unset "+component.EnvStdxStatic+"\n")
}

func TestResolveToolPathRejectsDirsDotsAndPathSeparators(t *testing.T) {
	tcDir := t.TempDir()
	binDir := filepath.Join(tcDir, "bin")
	toolsBinDir := filepath.Join(tcDir, "tools", "bin")
	require.NoError(t, os.MkdirAll(binDir, 0o755))
	require.NoError(t, os.MkdirAll(toolsBinDir, 0o755))

	// Directory named like an unknown tool inside bin/ must be rejected.
	require.NoError(t, os.MkdirAll(filepath.Join(binDir, "dirtool"), 0o755))
	if runtime.GOOS == "windows" {
		require.NoError(t, os.MkdirAll(filepath.Join(binDir, "dirtool.exe"), 0o755))
	}

	for _, bad := range []string{"", ".", "..", "bin/cjc", `bin\cjc`, "./cjc", "dirtool"} {
		got, ok := ResolveToolPath(tcDir, bad)
		assert.False(t, ok, "expected ResolveToolPath(%q) to fail, got %q", bad, got)
		assert.Equal(t, bad, got)
	}

	customTool := filepath.Join(toolsBinDir, "helper")
	if runtime.GOOS == "windows" {
		customTool += ".exe"
	}
	require.NoError(t, os.WriteFile(customTool, []byte("stub"), 0o755))
	got, ok := ResolveToolPath(tcDir, "helper")
	require.True(t, ok)
	assert.Equal(t, customTool, got)
	if runtime.GOOS == "windows" {
		gotExe, okExe := ResolveToolPath(tcDir, "helper.exe")
		require.True(t, okExe)
		assert.Equal(t, customTool, gotExe)
	}
}
