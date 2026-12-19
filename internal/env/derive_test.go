package env

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeDir(t *testing.T, parts ...string) string {
	t.Helper()
	p := filepath.Join(parts...)
	require.NoError(t, os.MkdirAll(p, 0o755))
	return p
}

func TestDeriveToolchainEnv_SetsCangjieHome(t *testing.T) {
	sdk := t.TempDir()
	cfg := deriveToolchainEnv(sdk)
	assert.Equal(t, sdk, cfg.Vars["CANGJIE_HOME"])
}

func TestDeriveToolchainEnv_OnlyExistingDirsAdded(t *testing.T) {
	sdk := t.TempDir()
	writeDir(t, sdk, "bin")
	writeDir(t, sdk, "tools", "bin")

	cfg := deriveToolchainEnv(sdk)

	assert.Contains(t, cfg.PathPrepend, filepath.Join(sdk, "bin"))
	assert.Contains(t, cfg.PathPrepend, filepath.Join(sdk, "tools", "bin"))
	assert.NotContains(t, cfg.PathPrepend, filepath.Join(sdk, "tools", "lib"),
		"missing tools/lib should not be added")
}

func TestDeriveToolchainEnv_NoBackendDirReturnsNoLibPaths(t *testing.T) {
	sdk := t.TempDir()
	writeDir(t, sdk, "bin")

	cfg := deriveToolchainEnv(sdk)

	for _, p := range cfg.PathPrepend {
		assert.NotContains(t, p, "_cjnative")
		assert.NotContains(t, p, "_llvm")
	}
	for _, p := range cfg.LibraryPathPrepend {
		assert.NotContains(t, p, "_cjnative")
		assert.NotContains(t, p, "_llvm")
	}
}

func TestHostBackendDir_DetectsCjnative(t *testing.T) {
	sdk := t.TempDir()
	backend := "linux_x86_64_cjnative"
	writeDir(t, sdk, "runtime", "lib", backend)

	assert.Equal(t, backend, hostBackendDir(sdk, "linux", "x86_64"))
}

func TestHostBackendDir_DetectsLlvm(t *testing.T) {
	sdk := t.TempDir()
	backend := "linux_x86_64_llvm"
	writeDir(t, sdk, "runtime", "lib", backend)

	assert.Equal(t, backend, hostBackendDir(sdk, "linux", "x86_64"))
}

func TestHostBackendDir_IgnoresCrossTargets(t *testing.T) {
	sdk := t.TempDir()
	host := "linux_x86_64_cjnative"
	writeDir(t, sdk, "runtime", "lib", host)
	writeDir(t, sdk, "runtime", "lib", "linux_ohos_aarch64_cjnative")

	assert.Equal(t, host, hostBackendDir(sdk, "linux", "x86_64"))
}

func TestHostBackendDir_PrefersHostOSOverMultiOSCrossOverlay(t *testing.T) {
	t.Run("windows-x64-android overlay", func(t *testing.T) {
		sdk := t.TempDir()
		writeDir(t, sdk, "runtime", "lib", "linux_x86_64_cjnative")
		writeDir(t, sdk, "runtime", "lib", "windows_x86_64_cjnative")
		writeDir(t, sdk, "runtime", "lib", "linux_android_aarch64_cjnative")

		assert.Equal(t, "windows_x86_64_cjnative", hostBackendDir(sdk, "windows", "x86_64"))
	})

	t.Run("darwin-arm64-ios overlay", func(t *testing.T) {
		sdk := t.TempDir()
		writeDir(t, sdk, "runtime", "lib", "ios_aarch64_cjnative")
		writeDir(t, sdk, "runtime", "lib", "mac_aarch64_cjnative")

		assert.Equal(t, "mac_aarch64_cjnative", hostBackendDir(sdk, "darwin", "aarch64"))
	})
}

func TestHostBackendDir_OSPrefixAgnostic(t *testing.T) {
	sdk := t.TempDir()
	custom := "someos_x86_64_cjnative"
	writeDir(t, sdk, "runtime", "lib", custom)

	assert.Equal(t, custom, hostBackendDir(sdk, "linux", "x86_64"))
}

func TestHostBackendDir_PrefersCjnativeOverLlvm(t *testing.T) {
	sdk := t.TempDir()
	cj := "linux_x86_64_cjnative"
	writeDir(t, sdk, "runtime", "lib", cj)
	writeDir(t, sdk, "runtime", "lib", "linux_x86_64_llvm")

	assert.Equal(t, cj, hostBackendDir(sdk, "linux", "x86_64"))
}

func TestHostArchMapsGoArch(t *testing.T) {
	assert.Equal(t, "x86_64", hostArchName("amd64"))
	assert.Equal(t, "aarch64", hostArchName("arm64"))
	assert.Equal(t, "riscv64", hostArchName("riscv64"))
}

func TestDeriveToolchainEnvForHostMatchesLinuxEnvsetup(t *testing.T) {
	sdk := t.TempDir()
	home := t.TempDir()
	backend := "linux_x86_64_cjnative"

	bin := writeDir(t, sdk, "bin")
	toolsBin := writeDir(t, sdk, "tools", "bin")
	toolsLib := writeDir(t, sdk, "tools", "lib")
	runtimeLib := writeDir(t, sdk, "runtime", "lib", backend)
	libBackend := writeDir(t, sdk, "lib", backend)
	lldbLib := writeDir(t, sdk, "third_party", "llvm", "lldb", "lib")
	cjpmBin := writeDir(t, home, ".cjpm", "bin")

	cfg := deriveToolchainEnvForHost(sdk, "linux", "amd64", home)

	assert.Equal(t, sdk, cfg.Vars["CANGJIE_HOME"])
	assert.Equal(t, []string{bin, toolsBin}, cfg.PathPrepend)
	assert.Equal(t, []string{cjpmBin}, cfg.PathAppend)
	assert.Equal(t, []string{runtimeLib, libBackend, toolsLib}, cfg.LibraryPathPrepend)
	assert.NotContains(t, cfg.PathPrepend, toolsLib)
	assert.NotContains(t, cfg.PathPrepend, runtimeLib)
	assert.NotContains(t, cfg.PathPrepend, libBackend)
	assert.NotContains(t, cfg.PathPrepend, lldbLib)
}

func TestDeriveToolchainEnvForHostMatchesDarwinEnvsetupAndCJCJLibs(t *testing.T) {
	sdk := t.TempDir()
	home := t.TempDir()
	backend := "mac_aarch64_cjnative"

	bin := writeDir(t, sdk, "bin")
	toolsBin := writeDir(t, sdk, "tools", "bin")
	toolsLib := writeDir(t, sdk, "tools", "lib")
	runtimeLib := writeDir(t, sdk, "runtime", "lib", backend)
	libBackend := writeDir(t, sdk, "lib", backend)
	llvmLib := writeDir(t, sdk, "third_party", "llvm", "lib")
	pythonLib := writeDir(t, sdk, "third_party", "python", "lib")
	cjpmBin := writeDir(t, home, ".cjpm", "bin")

	cfg := deriveToolchainEnvForHost(sdk, "darwin", "arm64", home)

	assert.Equal(t, sdk, cfg.Vars["CANGJIE_HOME"])
	assert.Equal(t, "DYLD_FALLBACK_LIBRARY_PATH", cfg.LibraryPathKey)
	assert.Equal(t, []string{bin, toolsBin}, cfg.PathPrepend)
	assert.Equal(t, []string{cjpmBin}, cfg.PathAppend)
	assert.Equal(t, []string{runtimeLib, libBackend, toolsLib, llvmLib, pythonLib}, cfg.LibraryPathPrepend)
	assert.NotContains(t, cfg.PathPrepend, toolsLib)
	assert.NotContains(t, cfg.PathPrepend, runtimeLib)
	assert.NotContains(t, cfg.PathPrepend, libBackend)
}

func TestDeriveToolchainEnvForHostOfficialSDKsOmitBundledThirdPartyPaths(t *testing.T) {
	t.Run("windows official SDK omits third_party/llvm/bin", func(t *testing.T) {
		root := t.TempDir()
		sdk := writeDir(t, root, "lts-1.0.5")
		home := t.TempDir()
		backend := "windows_x86_64_cjnative"

		toolsLib := writeDir(t, sdk, "tools", "lib")
		toolsBin := writeDir(t, sdk, "tools", "bin")
		bin := writeDir(t, sdk, "bin")
		libBackend := writeDir(t, sdk, "lib", backend)
		runtimeLib := writeDir(t, sdk, "runtime", "lib", backend)
		llvmBin := writeDir(t, sdk, "third_party", "llvm", "bin")

		cfg := deriveToolchainEnvForHost(sdk, "windows", "amd64", home)
		assert.Equal(t, []string{toolsLib, toolsBin, bin, libBackend, runtimeLib}, cfg.PathPrepend)
		assert.NotContains(t, cfg.PathPrepend, llvmBin)
	})

	t.Run("darwin official SDK omits third_party/llvm/lib and uses DYLD_LIBRARY_PATH", func(t *testing.T) {
		root := t.TempDir()
		sdk := writeDir(t, root, "lts-1.0.5")
		home := t.TempDir()
		backend := "mac_aarch64_cjnative"

		bin := writeDir(t, sdk, "bin")
		toolsBin := writeDir(t, sdk, "tools", "bin")
		toolsLib := writeDir(t, sdk, "tools", "lib")
		runtimeLib := writeDir(t, sdk, "runtime", "lib", backend)
		libBackend := writeDir(t, sdk, "lib", backend)
		llvmLib := writeDir(t, sdk, "third_party", "llvm", "lib")

		cfg := deriveToolchainEnvForHost(sdk, "darwin", "arm64", home)
		assert.Equal(t, "DYLD_LIBRARY_PATH", cfg.LibraryPathKey)
		assert.Equal(t, []string{bin, toolsBin}, cfg.PathPrepend)
		assert.Equal(t, []string{runtimeLib, libBackend, toolsLib}, cfg.LibraryPathPrepend)
		assert.NotContains(t, cfg.LibraryPathPrepend, llvmLib)
	})

	t.Run("cjcj release record in toolchain.toml enables cjcj paths", func(t *testing.T) {
		sdk := t.TempDir()
		home := t.TempDir()
		writeDir(t, sdk, ".cjv")
		require.NoError(t, os.WriteFile(filepath.Join(sdk, ".cjv", "toolchain.toml"), []byte("release = \"cjcj-0.0.2\"\n"), 0o644))
		llvmLib := writeDir(t, sdk, "third_party", "llvm", "lib")

		cfg := deriveToolchainEnvForHost(sdk, "darwin", "arm64", home)
		assert.Equal(t, "DYLD_FALLBACK_LIBRARY_PATH", cfg.LibraryPathKey)
		assert.Equal(t, []string{llvmLib}, cfg.LibraryPathPrepend)
	})
}

func TestDeriveToolchainEnvForHostMatchesWindowsEnvsetupAndCJCJDLLs(t *testing.T) {
	sdk := t.TempDir()
	home := t.TempDir()
	backend := "windows_x86_64_cjnative"

	toolsLib := writeDir(t, sdk, "tools", "lib")
	toolsBin := writeDir(t, sdk, "tools", "bin")
	bin := writeDir(t, sdk, "bin")
	libBackend := writeDir(t, sdk, "lib", backend)
	runtimeLib := writeDir(t, sdk, "runtime", "lib", backend)
	llvmBin := writeDir(t, sdk, "third_party", "llvm", "bin")
	pythonDir := writeDir(t, sdk, "third_party", "python")
	cjpmBin := writeDir(t, home, ".cjpm", "bin")

	cfg := deriveToolchainEnvForHost(sdk, "windows", "amd64", home)

	assert.Equal(t, sdk, cfg.Vars["CANGJIE_HOME"])
	assert.Equal(t, []string{toolsLib, toolsBin, bin, libBackend, runtimeLib, llvmBin, pythonDir}, cfg.PathPrepend)
	assert.Equal(t, []string{cjpmBin}, cfg.PathAppend)
	assert.Empty(t, cfg.LibraryPathPrepend)
}

func TestDeriveToolchainEnvForHostAppendsCjpmBinEvenWhenMissing(t *testing.T) {
	sdk := t.TempDir()
	home := t.TempDir()

	cfg := deriveToolchainEnvForHost(sdk, "linux", "amd64", home)

	assert.Equal(t, []string{filepath.Join(home, ".cjpm", "bin")}, cfg.PathAppend)
}

func TestLibraryPathKeyForHost(t *testing.T) {
	assert.Equal(t, "DYLD_LIBRARY_PATH", libraryPathKey("darwin"))
	assert.Equal(t, "DYLD_FALLBACK_LIBRARY_PATH", libraryPathKeyForSDK("darwin", true))
	assert.Equal(t, "LD_LIBRARY_PATH", libraryPathKey("linux"))
	assert.Equal(t, "LD_LIBRARY_PATH", libraryPathKeyForSDK("linux", true))
	assert.Equal(t, "", libraryPathKey("windows"))
	assert.Equal(t, "", libraryPathKeyForSDK("windows", true))
}

func TestOpenHarmonyRuntimeEnvironment(t *testing.T) {
	sdk, home := t.TempDir(), t.TempDir()
	bin := writeDir(t, sdk, "bin")
	tools := writeDir(t, sdk, "tools", "bin")
	libs := writeDir(t, sdk, "tools", "lib")
	runtimeLib := writeDir(t, sdk, "runtime", "lib", "ohos_aarch64_cjnative")
	cfg := deriveToolchainEnvForHost(sdk, "openharmony", "arm64", home)
	assert.Equal(t, "LD_LIBRARY_PATH", libraryPathKey("openharmony"))
	assert.Equal(t, []string{bin, tools}, cfg.PathPrepend)
	assert.Equal(t, []string{runtimeLib, libs}, cfg.LibraryPathPrepend)
	assert.Equal(t, []string{filepath.Join(home, ".cjpm", "bin")}, cfg.PathAppend)
}

func TestNativeOpenHarmonySDKRuntimeDirectory(t *testing.T) {
	for _, arch := range []string{"arm64", "amd64"} {
		t.Run(arch, func(t *testing.T) {
			sdk, home := t.TempDir(), t.TempDir()
			backendArch := hostArchName(arch)
			linuxLib := writeDir(t, sdk, "runtime", "lib", "linux_"+backendArch+"_cjnative")
			ohosLib := writeDir(t, sdk, "runtime", "lib", "linux_ohos_"+backendArch+"_cjnative")
			toolsLib := writeDir(t, sdk, "tools", "lib")

			ohos := deriveToolchainEnvForHost(sdk, "openharmony", arch, home)
			assert.Equal(t, []string{ohosLib, toolsLib}, ohos.LibraryPathPrepend)

			linux := deriveToolchainEnvForHost(sdk, "linux", arch, home)
			assert.Equal(t, []string{linuxLib, toolsLib}, linux.LibraryPathPrepend)
		})
	}
}

func TestLibraryPathEntriesReturnsExistingLibraryPaths(t *testing.T) {
	sdk := t.TempDir()
	runtimeLib := writeDir(t, sdk, "runtime", "lib", "linux_x86_64_cjnative")
	toolsLib := writeDir(t, sdk, "tools", "lib")

	cfg := &envConfig{
		LibraryPathPrepend: []string{
			runtimeLib,
			toolsLib,
			filepath.Join(sdk, "missing"),
		},
	}

	assert.Equal(t, []string{runtimeLib, toolsLib}, libraryPathEntries(cfg))
}

func TestApplyDarwinSDKRootSetsMissingValue(t *testing.T) {
	cfg := newEnvConfig()

	applyDarwinSDKRoot(cfg.Vars, "", func() (string, error) {
		return "/Library/Developer/CommandLineTools/SDKs/MacOSX.sdk", nil
	})

	assert.Equal(t, "/Library/Developer/CommandLineTools/SDKs/MacOSX.sdk", cfg.Vars["SDKROOT"])
}

func TestApplyDarwinSDKRootPreservesExistingValue(t *testing.T) {
	cfg := newEnvConfig()

	applyDarwinSDKRoot(cfg.Vars, "/custom/sdk", func() (string, error) {
		t.Fatal("lookup should not run when SDKROOT is already set")
		return "", nil
	})

	assert.NotContains(t, cfg.Vars, "SDKROOT")
}
