package env

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/Zxilly/cjv/internal/toolchain"
)

func hostArchName(goarch string) string {
	switch goarch {
	case "amd64":
		return "x86_64"
	case "arm64":
		return "aarch64"
	}
	return goarch
}

func hostOSPrefixes(goos string) []string {
	switch goos {
	case "windows":
		return []string{"windows"}
	case "darwin":
		return []string{"darwin", "mac"}
	case "linux":
		return []string{"linux"}
	case "openharmony":
		return []string{"linux_ohos", "ohos"}
	default:
		return []string{goos}
	}
}

// hostBackendDir finds the native runtime for the host architecture. Most
// SDKs use <os>_<arch>_<backend>; native HarmonyOS SDKs also use linux_ohos
// as the OS prefix, which denotes a cross target on other hosts. Host OS
// prefixes are matched first so multi-OS cross overlays (e.g. windows +
// linux_x86_64 on Windows Android cross SDKs, or mac + ios_aarch64 on macOS
// iOS cross SDKs) never select a non-host runtime alphabetically.
func hostBackendDir(sdkDir, goos, arch string) string {
	suffixes := []string{
		"_" + arch + "_cjnative",
		"_" + arch + "_llvm",
	}
	entries, err := os.ReadDir(filepath.Join(sdkDir, "runtime", "lib"))
	if err != nil {
		return ""
	}
	osPrefixes := hostOSPrefixes(goos)
	for _, suffix := range suffixes {
		for _, wantPrefix := range osPrefixes {
			want := wantPrefix + suffix
			for _, e := range entries {
				if e.IsDir() && e.Name() == want {
					return want
				}
			}
		}
	}
	if goos == "openharmony" {
		return ""
	}
	for _, suffix := range suffixes {
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			name := e.Name()
			if !strings.HasSuffix(name, suffix) {
				continue
			}
			prefix := strings.TrimSuffix(name, suffix)
			if !strings.Contains(prefix, "_") {
				return name
			}
		}
	}
	return ""
}

func isCJCJSDK(sdkDir string) bool {
	var meta struct {
		Release string `toml:"release"`
	}
	if _, err := toml.DecodeFile(filepath.Join(sdkDir, ".cjv", "toolchain.toml"), &meta); err == nil && meta.Release != "" {
		if parsed, err := toolchain.ParseToolchainName(meta.Release); err == nil && parsed.Channel != toolchain.UnknownChannel {
			return parsed.Channel == toolchain.CJCJ
		}
	}
	if identity, err := toolchain.ParseToolchainName(filepath.Base(sdkDir)); err == nil && identity.Channel != toolchain.UnknownChannel {
		return identity.Channel == toolchain.CJCJ
	}
	info, err := os.Stat(filepath.Join(sdkDir, "third_party", "python"))
	return err == nil && info.IsDir()
}

// deriveToolchainEnv computes the runtime environment for a Cangjie or cjcj
// SDK installed at sdkDir purely from the on-disk layout without spawning a
// shell.
func deriveToolchainEnv(sdkDir string) *envConfig {
	home, _ := os.UserHomeDir()
	return deriveToolchainEnvForHost(sdkDir, runtime.GOOS, runtime.GOARCH, home)
}

func deriveToolchainEnvForHost(sdkDir, goos, goarch, homeDir string) *envConfig {
	cfg := newEnvConfig()
	cfg.Vars["CANGJIE_HOME"] = sdkDir

	appendIfDir := func(entries *[]string, p string) {
		if info, err := os.Stat(p); err == nil && info.IsDir() {
			*entries = append(*entries, p)
		}
	}

	arch := hostArchName(goarch)
	backendDir := hostBackendDir(sdkDir, goos, arch)
	isCJCJ := isCJCJSDK(sdkDir)
	cfg.LibraryPathKey = libraryPathKeyForSDK(goos, isCJCJ)

	if goos == "windows" {
		appendIfDir(&cfg.PathPrepend, filepath.Join(sdkDir, "tools", "lib"))
		appendIfDir(&cfg.PathPrepend, filepath.Join(sdkDir, "tools", "bin"))
		appendIfDir(&cfg.PathPrepend, filepath.Join(sdkDir, "bin"))
		if backendDir != "" {
			appendIfDir(&cfg.PathPrepend, filepath.Join(sdkDir, "lib", backendDir))
			appendIfDir(&cfg.PathPrepend, filepath.Join(sdkDir, "runtime", "lib", backendDir))
		}
		if isCJCJ {
			appendIfDir(&cfg.PathPrepend, filepath.Join(sdkDir, "third_party", "llvm", "bin"))
			appendIfDir(&cfg.PathPrepend, filepath.Join(sdkDir, "third_party", "python"))
		}
	} else {
		appendIfDir(&cfg.PathPrepend, filepath.Join(sdkDir, "bin"))
		appendIfDir(&cfg.PathPrepend, filepath.Join(sdkDir, "tools", "bin"))
		if backendDir != "" {
			appendIfDir(&cfg.LibraryPathPrepend, filepath.Join(sdkDir, "runtime", "lib", backendDir))
			appendIfDir(&cfg.LibraryPathPrepend, filepath.Join(sdkDir, "lib", backendDir))
		}
		appendIfDir(&cfg.LibraryPathPrepend, filepath.Join(sdkDir, "tools", "lib"))
		if goos == "darwin" && isCJCJ {
			appendIfDir(&cfg.LibraryPathPrepend, filepath.Join(sdkDir, "third_party", "llvm", "lib"))
			appendIfDir(&cfg.LibraryPathPrepend, filepath.Join(sdkDir, "third_party", "python", "lib"))
		}
	}

	if homeDir != "" {
		cfg.PathAppend = append(cfg.PathAppend, filepath.Join(homeDir, ".cjpm", "bin"))
	}

	return cfg
}
