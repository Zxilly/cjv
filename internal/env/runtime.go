// Package env builds the environment Cangjie SDK tools run in. Runtime merges
// a toolchain's paths and component variables into an explicitly supplied
// base environment and exposes it as a child-process environment, as the SDK
// contributions alone, or as a shell script. Choosing the toolchain is the
// caller's job; see resolve.ActiveRuntime.
package env

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/Zxilly/cjv/internal/component"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/sdktools"
)

// Toolchain identifies the installed SDK a Runtime is built from.
type Toolchain struct {
	Dir  string
	Name string
}

// Runtime is the deep module for Cangjie runtime environment assembly. It
// carries the toolchain plus the derived SDK environment and exposes narrow
// views for proxy children, direct toolchain execution, and shell output.
type Runtime struct {
	Toolchain Toolchain
	CjvBinDir string
	cfg       *envConfig
}

// Contributions describes the SDK changes without including inherited
// variables or paths. Each view owns its maps and slices so callers cannot
// change subsequent environments built from the Runtime.
type Contributions struct {
	Vars               map[string]string
	PathPrepend        []string
	PathAppend         []string
	LibraryPathKey     string
	LibraryPathPrepend []string
}

type envConfig struct {
	Vars               map[string]string
	PathPrepend        []string
	PathAppend         []string
	LibraryPathKey     string
	LibraryPathPrepend []string
}

func newEnvConfig() *envConfig {
	return &envConfig{Vars: make(map[string]string)}
}

type proxyEnvContext struct {
	Cfg             *envConfig
	CjvBinDir       string
	ToolchainBinDir string
	Recursion       int
	ToolchainName   string
}

func RuntimeForToolchain(dir, name string) (Runtime, error) {
	cfg := loadToolchainEnv(dir)
	binDir, err := config.BinDir()
	if err != nil {
		return Runtime{}, fmt.Errorf("failed to determine bin directory: %w", err)
	}
	return Runtime{
		Toolchain: Toolchain{Dir: dir, Name: name},
		CjvBinDir: binDir,
		cfg:       cfg,
	}, nil
}

func (r Runtime) ProxyEnv(baseEnv []string, recursion int) []string {
	return buildProxyEnv(baseEnv, proxyEnvContext{
		Cfg:             r.cfg,
		CjvBinDir:       r.CjvBinDir,
		ToolchainBinDir: filepath.Join(r.Toolchain.Dir, "bin"),
		Recursion:       recursion,
		ToolchainName:   r.Toolchain.Name,
	})
}

func (r Runtime) ToolchainEnv(baseEnv []string) []string {
	return buildToolchainEnv(baseEnv, r.cfg)
}

// Contributions reports the SDK ingredients and platform defaults needed for
// baseEnv. It does not include proxy-internal variables or merge inherited paths.
func (r Runtime) Contributions(baseEnv []string) Contributions {
	return environmentContributions(r.cfg, baseEnv)
}

// ShellScript formats only the changes needed to prepare baseEnv for direct
// SDK use. Proxy selection and recursion state are left out of shell setup.
func (r Runtime) ShellScript(baseEnv []string, shell ShellType) string {
	return formatEnvDiff(computeEnvDiff(baseEnv, r.ToolchainEnv(baseEnv)), shell)
}

func loadToolchainEnv(tcDir string) *envConfig {
	cfg := deriveToolchainEnv(tcDir)
	if cfg.Vars == nil {
		cfg.Vars = make(map[string]string)
	}
	component.ApplyEnv(cfg.Vars, tcDir)
	return cfg
}

func environmentContributions(cfg *envConfig, baseEnv []string) Contributions {
	libKey := libraryPathKey(runtime.GOOS)
	if cfg != nil && cfg.LibraryPathKey != "" {
		libKey = cfg.LibraryPathKey
	} else if runtime.GOOS == "windows" {
		libKey = ""
	}
	result := Contributions{
		Vars:           make(map[string]string),
		LibraryPathKey: libKey,
	}
	if cfg != nil {
		result.PathPrepend = slices.Clone(cfg.PathPrepend)
		result.PathAppend = slices.Clone(cfg.PathAppend)
		result.LibraryPathPrepend = libraryPathEntries(cfg)
		for key, value := range cfg.Vars {
			canonical := canonicalEnvKey(key)
			if key == "" || canonical == canonicalEnvKey(config.EnvToolchain) || canonical == canonicalEnvKey(config.EnvRecursionCount) {
				continue
			}
			if key == result.LibraryPathKey {
				result.LibraryPathPrepend = append(result.LibraryPathPrepend, filepath.SplitList(value)...)
				continue
			}
			result.Vars[key] = value
		}
	}
	applyPlatformVars(result.Vars, baseEnv)
	return result
}

func libraryPathEntries(cfg *envConfig) []string {
	if cfg == nil {
		return nil
	}
	var entries []string
	seen := make(map[string]bool)
	for _, entry := range cfg.LibraryPathPrepend {
		if entry == "" {
			continue
		}
		key := canonicalEnvKey(filepath.Clean(entry))
		if seen[key] {
			continue
		}
		info, err := os.Stat(entry)
		if err != nil || !info.IsDir() {
			continue
		}
		seen[key] = true
		entries = append(entries, entry)
	}
	return entries
}

func libraryPathKey(goos string) string {
	return libraryPathKeyForSDK(goos, false)
}

func libraryPathKeyForSDK(goos string, isCJCJ bool) string {
	switch goos {
	case "windows":
		return ""
	case "darwin":
		if isCJCJ {
			return "DYLD_FALLBACK_LIBRARY_PATH"
		}
		return "DYLD_LIBRARY_PATH"
	default:
		return "LD_LIBRARY_PATH"
	}
}

func applyDarwinSDKRoot(vars map[string]string, current string, lookup func() (string, error)) {
	if current != "" || vars["SDKROOT"] != "" || lookup == nil {
		return
	}
	value, err := lookup()
	if err != nil || value == "" {
		return
	}
	vars["SDKROOT"] = value
}

func buildProxyEnv(baseEnv []string, ctx proxyEnvContext) []string {
	return buildEnvironment(baseEnv, ctx.Cfg, &ctx)
}

func buildToolchainEnv(baseEnv []string, cfg *envConfig) []string {
	return buildEnvironment(baseEnv, cfg, nil)
}

var (
	managedComponentEnvVars = []string{
		component.EnvStdxDynamic,
		component.EnvStdxStatic,
	}
	managedLibraryPathVars = []string{
		"LD_LIBRARY_PATH",
		"DYLD_LIBRARY_PATH",
		"DYLD_FALLBACK_LIBRARY_PATH",
	}
)

func buildEnvironment(baseEnv []string, cfg *envConfig, proxy *proxyEnvContext) []string {
	contributed := environmentContributions(cfg, baseEnv)
	oldCangjieHome, _ := LookupValue(baseEnv, "CANGJIE_HOME")
	envMap := make(map[string]string)
	displayKeys := make(map[string]string)
	pathKey := canonicalEnvKey("PATH")
	var order []string
	var hiddenEntries []string

	setEnv := func(key, value string) {
		canonical := canonicalEnvKey(key)
		if _, exists := displayKeys[canonical]; !exists {
			displayKeys[canonical] = key
			order = append(order, canonical)
		}
		envMap[canonical] = value
	}
	deleteEnv := func(key string) {
		canonical := canonicalEnvKey(key)
		if _, exists := displayKeys[canonical]; !exists {
			return
		}
		delete(envMap, canonical)
		delete(displayKeys, canonical)
		order = slices.DeleteFunc(order, func(k string) bool { return k == canonical })
	}

	for _, e := range baseEnv {
		k, v, ok := strings.Cut(e, "=")
		if !ok {
			continue
		}
		if k == "" {
			hiddenEntries = append(hiddenEntries, e)
			continue
		}
		setEnv(k, v)
	}

	contributedCanon := make(map[string]bool, len(contributed.Vars))
	for _, k := range slices.Sorted(maps.Keys(contributed.Vars)) {
		contributedCanon[canonicalEnvKey(k)] = true
		setEnv(k, contributed.Vars[k])
	}
	for _, managedKey := range managedComponentEnvVars {
		if !contributedCanon[canonicalEnvKey(managedKey)] {
			deleteEnv(managedKey)
		}
	}

	var proxyPrepend, proxyAppend []string
	if proxy != nil {
		proxyPrepend = []string{proxy.CjvBinDir}
		if runtime.GOOS == "windows" {
			proxyAppend = []string{proxy.ToolchainBinDir}
		}
	}
	basePathEntries, _ := scrubSDKPaths(strings.Split(envMap[pathKey], string(os.PathListSeparator)), oldCangjieHome)
	setEnv("PATH", mergePathLists(proxyPrepend, contributed.PathPrepend,
		basePathEntries, contributed.PathAppend, proxyAppend))

	for _, libVar := range managedLibraryPathVars {
		canonLib := canonicalEnvKey(libVar)
		currentVal, hadLib := envMap[canonLib]
		scrubbedEntries, removedAny := scrubSDKPaths(strings.Split(currentVal, string(os.PathListSeparator)), oldCangjieHome)
		if libVar == contributed.LibraryPathKey && len(contributed.LibraryPathPrepend) > 0 {
			setEnv(libVar, mergePathLists(contributed.LibraryPathPrepend, scrubbedEntries))
			continue
		}
		if hadLib && removedAny {
			merged := mergePathLists(scrubbedEntries)
			if merged == "" {
				deleteEnv(libVar)
			} else {
				setEnv(libVar, merged)
			}
		}
	}
	if proxy != nil {
		setEnv(config.EnvRecursionCount, strconv.Itoa(proxy.Recursion+1))
		if proxy.ToolchainName != "" {
			setEnv(config.EnvToolchain, proxy.ToolchainName)
		}
	}

	result := make([]string, 0, len(order)+len(hiddenEntries))
	for _, k := range order {
		result = append(result, displayKeys[k]+"="+envMap[k])
	}
	result = append(result, hiddenEntries...)
	return result
}

func scrubSDKPaths(entries []string, oldSDKHome string) ([]string, bool) {
	cleanHome := normalizePathForCompare(oldSDKHome)
	if cleanHome == "" || cleanHome == "." || filepath.Dir(cleanHome) == cleanHome {
		return entries, false
	}
	kept := make([]string, 0, len(entries))
	removed := false
	prefix := cleanHome + string(filepath.Separator)
	for _, entry := range entries {
		cleanEntry := normalizePathForCompare(entry)
		if cleanEntry != "" && (cleanEntry == cleanHome || strings.HasPrefix(cleanEntry, prefix)) {
			removed = true
			continue
		}
		kept = append(kept, entry)
	}
	return kept, removed
}

func normalizePathForCompare(p string) string {
	if runtime.GOOS == "windows" {
		p = strings.ReplaceAll(p, `"`, "")
	}
	if p == "" {
		return ""
	}
	return canonicalEnvKey(filepath.Clean(p))
}

func mergePathLists(groups ...[]string) string {
	seen := make(map[string]bool)
	var merged []string
	for _, group := range groups {
		for _, entry := range group {
			if runtime.GOOS == "windows" {
				entry = strings.ReplaceAll(entry, `"`, "")
			}
			key := canonicalEnvKey(entry)
			if entry == "" || seen[key] {
				continue
			}
			seen[key] = true
			merged = append(merged, entry)
		}
	}
	return strings.Join(merged, string(os.PathListSeparator))
}

func canonicalEnvKey(key string) string {
	if runtime.GOOS == "windows" {
		return strings.ToUpper(key)
	}
	return key
}

// LookupValue returns the value of key from a KEY=VALUE environment slice,
// matching keys case-insensitively on Windows (mirroring the OS). The last
// matching entry wins, as the OS resolves duplicate variables.
func LookupValue(environ []string, key string) (string, bool) {
	want := canonicalEnvKey(key)
	value, found := "", false
	for _, kv := range environ {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if canonicalEnvKey(k) == want {
			value, found = v, true
		}
	}
	return value, found
}

// ResolveToolPath resolves command inside tcDir, first through the known SDK
// tool layout, then by scanning bin/ and tools/bin/ for the platform binary
// name. When false, the caller may still resolve through PATH.
func ResolveToolPath(tcDir, command string) (string, bool) {
	if command == "" || command == "." || command == ".." ||
		strings.ContainsRune(command, '/') || strings.ContainsRune(command, '\\') ||
		strings.ContainsRune(command, filepath.Separator) {
		return command, false
	}
	if toolPath, err := sdktools.ResolveInstalledToolBinary(tcDir, command); err == nil {
		return toolPath, true
	}
	binaryName := sdktools.PlatformBinaryName(command)
	for _, subDir := range []string{"bin", filepath.Join("tools", "bin")} {
		candidate := filepath.Join(tcDir, subDir, binaryName)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate, true
		}
	}
	return command, false
}

// LookPathInEnv resolves a bare command name against the PATH carried in
// environ, honoring PATHEXT on Windows.
func LookPathInEnv(command string, environ []string) (string, bool) {
	if strings.ContainsRune(command, '/') || strings.ContainsRune(command, filepath.Separator) {
		return command, false
	}
	pathVal, _ := LookupValue(environ, "PATH")
	pathext, _ := LookupValue(environ, "PATHEXT")
	exts := executableExtensions(command, pathext)
	for _, dir := range filepath.SplitList(pathVal) {
		if dir == "" {
			continue
		}
		base := filepath.Join(dir, command)
		for _, ext := range exts {
			candidate := base + ext
			if isRegularExecutable(candidate) {
				return candidate, true
			}
		}
	}
	return command, false
}

func executableExtensions(command, pathext string) []string {
	if runtime.GOOS != "windows" {
		return []string{""}
	}
	if pathext == "" {
		pathext = ".COM;.EXE;.BAT;.CMD"
	}
	var exts []string
	if filepath.Ext(command) != "" {
		exts = append(exts, "")
	}
	for p := range strings.SplitSeq(pathext, ";") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if !strings.HasPrefix(p, ".") {
			p = "." + p
		}
		exts = append(exts, strings.ToLower(p))
	}
	return exts
}

func isRegularExecutable(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	if runtime.GOOS == "windows" {
		return true
	}
	return info.Mode()&0o111 != 0
}
