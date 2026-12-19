// Package config resolves where cjv keeps its data and which settings apply:
// CJV_HOME resolution and directory layout (config.go), user and fallback
// settings persistence (settings.go), toolchain selection from environment,
// directory overrides, and cangjie-sdk.toml files (project.go), and the
// built-in manifest URL for regular and mirror builds.
package config

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"

	"github.com/Zxilly/cjv/internal/i18n"
)

// HomeSource indicates which mechanism resolved the active CJV_HOME.
type HomeSource int

const (
	HomeSourceUnknown HomeSource = iota
	HomeSourceDefault
	HomeSourcePersisted
	HomeSourceEnv
)

func (s HomeSource) String() string {
	switch s {
	case HomeSourceEnv:
		return "env"
	case HomeSourcePersisted:
		return "persisted"
	case HomeSourceDefault:
		return "default"
	default:
		return "unknown"
	}
}

func (s HomeSource) MarshalText() ([]byte, error) {
	return []byte(s.String()), nil
}

const (
	EnvHome                  = "CJV_HOME"
	EnvToolchain             = "CJV_TOOLCHAIN"
	EnvRecursionCount        = "CJV_RECURSION_COUNT"
	EnvLog                   = "CJV_LOG"
	EnvLang                  = "CJV_LANG"
	EnvMaxRetries            = "CJV_MAX_RETRIES"
	EnvDownloadTimeout       = "CJV_DOWNLOAD_TIMEOUT"
	EnvNoPathSetup           = "CJV_NO_PATH_SETUP"
	EnvDistServer            = "CJV_DIST_SERVER"
	EnvFallbackSettings      = "CJV_FALLBACK_SETTINGS"
	EnvConfigFile            = "CJV_CONFIG_FILE"
	EnvAutoInstall           = "CJV_AUTO_INSTALL"
	EnvAllowInsecureManifest = "CJV_ALLOW_INSECURE_MANIFEST"
)

const (
	ToolchainsSubdir = "toolchains"
	DocsSubdir       = "docs"
	StdxSubdir       = "stdx"
	HistorySubdir    = "history"
	binSubdir        = "bin"
	downloadsSubdir  = "downloads"

	// StagingSuffix marks a directory tree being materialized beside its destination.
	StagingSuffix = ".staging"
	// BackupSuffix marks a temporary backup held during an atomic directory swap.
	BackupSuffix = ".old"
)

var historyIDPattern = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}\.[0-9]{9}Z-[0-9a-f]{12}$`)

// IsHistoryID permits generated snapshot identifiers, never paths or aliases.
func IsHistoryID(id string) bool { return historyIDPattern.MatchString(id) }

// StagingDir returns the sibling staging directory for dest.
func StagingDir(dest string) string { return dest + StagingSuffix }

// BackupDir returns the sibling backup directory for dest.
func BackupDir(dest string) string { return dest + BackupSuffix }

// IsScratchName reports whether a directory name under toolchains/ is
// installation scratch (.staging or .old) rather than an installed toolchain.
func IsScratchName(name string) bool {
	lower := strings.ToLower(name)
	return strings.HasSuffix(lower, StagingSuffix) || strings.HasSuffix(lower, BackupSuffix)
}

var (
	userHomeDirOnce       sync.Once
	userHomeDirVal        string
	errUserHomeDir        error
	userHomeDirOverrideMu sync.RWMutex
	userHomeDirOverride   string

	defaultSettingsFileMu sync.Mutex
	defaultSettingsFiles  = make(map[string]*SettingsFile)
)

func cachedUserHomeDir() (string, error) {
	userHomeDirOverrideMu.RLock()
	override := userHomeDirOverride
	userHomeDirOverrideMu.RUnlock()
	if override != "" {
		return override, nil
	}
	userHomeDirOnce.Do(func() {
		userHomeDirVal, errUserHomeDir = os.UserHomeDir()
		if errUserHomeDir == nil {
			errUserHomeDir = validateUserHome(userHomeDirVal, runtime.GOOS)
		}
	})
	return userHomeDirVal, errUserHomeDir
}

func validateUserHome(home, goos string) error {
	if goos == "openharmony" && (!filepath.IsAbs(home) || filepath.Dir(filepath.Clean(home)) == filepath.Clean(home)) {
		return errors.New("OpenHarmony requires an absolute user HOME distinct from the filesystem root; run cjv in the user's terminal environment")
	}
	return nil
}

// Home returns the CJV_HOME path (CJV_HOME env > settings.home > <user-home>/.cjv).
func Home() (string, error) {
	path, _, err := ResolveHomeWithSource()
	return path, err
}

// ResolveHomeWithSource returns the CJV_HOME path and the source that supplied it.
func ResolveHomeWithSource() (string, HomeSource, error) {
	if raw := os.Getenv(EnvHome); strings.TrimSpace(raw) != "" {
		h := strings.TrimSpace(raw)
		if !filepath.IsAbs(h) {
			return "", HomeSourceEnv, errors.New(i18n.T("HomeMustBeAbsolute", i18n.MsgData{"Path": h}))
		}
		return filepath.Clean(h), HomeSourceEnv, nil
	}
	if raw := loadHomeFromSettings(); strings.TrimSpace(raw) != "" {
		h := strings.TrimSpace(raw)
		if filepath.IsAbs(h) {
			return filepath.Clean(h), HomeSourcePersisted, nil
		}
		slog.Warn("ignoring non-absolute home from settings; using default", "home", h)
	}
	home, err := cachedUserHomeDir()
	if err != nil {
		return "", HomeSourceDefault, err
	}
	return filepath.Join(home, ".cjv"), HomeSourceDefault, nil
}

func loadHomeFromSettings() string {
	sf, err := DefaultSettingsFile()
	if err != nil {
		slog.Warn("failed to resolve settings file path while loading home", "error", err)
		return ""
	}
	s, err := sf.Load()
	if err != nil {
		slog.Warn("failed to load settings file while resolving home", "path", sf.Path(), "error", err)
		return ""
	}
	return s.Home
}

// SettingsPath returns CJV_CONFIG_FILE or <user-home>/.cjv/settings.toml,
// independently of CJV_HOME.
func SettingsPath() (string, error) {
	if path := strings.TrimSpace(os.Getenv(EnvConfigFile)); path != "" {
		return filepath.Abs(path)
	}
	h, err := cachedUserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, ".cjv", "settings.toml"), nil
}

// DefaultSettingsFile returns a cached SettingsFile backed by SettingsPath().
func DefaultSettingsFile() (*SettingsFile, error) {
	path, err := SettingsPath()
	if err != nil {
		return nil, err
	}
	defaultSettingsFileMu.Lock()
	defer defaultSettingsFileMu.Unlock()
	sf, ok := defaultSettingsFiles[path]
	if !ok {
		sf = NewSettingsFile(path)
		defaultSettingsFiles[path] = sf
	}
	return sf, nil
}

// LoadDefaultSettings opens the user's settings file and loads its current snapshot.
func LoadDefaultSettings() (*SettingsFile, *Settings, error) {
	sf, err := DefaultSettingsFile()
	if err != nil {
		return nil, nil, err
	}
	settings, err := sf.Load()
	if err != nil {
		return nil, nil, err
	}
	return sf, settings, nil
}

func ResetDefaultSettingsFileCache() {
	defaultSettingsFileMu.Lock()
	defer defaultSettingsFileMu.Unlock()
	clear(defaultSettingsFiles)
}

func ResetCachedUserHomeDir() {
	userHomeDirOnce = sync.Once{}
	userHomeDirVal = ""
	errUserHomeDir = nil
}

func SetUserHomeDirOverrideForTest(path string) {
	userHomeDirOverrideMu.Lock()
	userHomeDirOverride = path
	userHomeDirOverrideMu.Unlock()
}

func EnsureDirs() error {
	home, err := Home()
	if err != nil {
		return err
	}
	for _, sub := range []string{ToolchainsSubdir, binSubdir, downloadsSubdir} {
		if err := os.MkdirAll(filepath.Join(home, sub), 0o755); err != nil {
			return err
		}
	}
	return nil
}

func ToolchainsDir() (string, error) {
	h, err := Home()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, ToolchainsSubdir), nil
}

func ToolchainDirFor(tcName string) (string, error) {
	root, err := ToolchainsDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, tcName), nil
}

func BinDir() (string, error) {
	h, err := Home()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, binSubdir), nil
}

func DownloadsDir() (string, error) {
	h, err := Home()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, downloadsSubdir), nil
}

func DocsDir() (string, error) {
	h, err := Home()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, DocsSubdir), nil
}

func DocsDirFor(tcName string) (string, error) {
	root, err := DocsDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, tcName), nil
}

func StdxDir() (string, error) {
	h, err := Home()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, StdxSubdir), nil
}

func StdxDirFor(tcName string) (string, error) {
	root, err := StdxDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, tcName), nil
}
