package config

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/BurntSushi/toml"
	"github.com/Zxilly/cjv/internal/fsops"
	"github.com/Zxilly/cjv/internal/i18n"
)

const (
	AutoSelfUpdateEnable  = "enable"
	AutoSelfUpdateDisable = "disable"
	AutoSelfUpdateCheck   = "check"

	currentSettingsVersion = 1
)

func ValidAutoSelfUpdate(s string) bool {
	return s == AutoSelfUpdateEnable || s == AutoSelfUpdateDisable || s == AutoSelfUpdateCheck
}

type Settings struct {
	Version          int               `toml:"version"`
	Home             string            `toml:"home,omitempty"`
	DefaultToolchain string            `toml:"default_toolchain"`
	ManifestURL      string            `toml:"manifest_url"`
	DistServer       string            `toml:"dist_server,omitempty"`
	AutoSelfUpdate   string            `toml:"auto_self_update"`
	AutoInstall      bool              `toml:"auto_install"`
	LinkMode         string            `toml:"link_mode,omitempty"`
	DefaultHost      string            `toml:"default_host,omitempty"`
	GitCodeAPIKey    string            `toml:"gitcode_api_key,omitempty"`
	Overrides        map[string]string `toml:"overrides,omitempty"`

	// baseline retains the effective values loaded by SettingsFile.Load so
	// SettingsFile.Save only persists fields the caller actually modified,
	// without baking inherited fallback settings into the user's file.
	baseline *Settings
}

// SettingsUpdate records explicit user choices. Nil fields are unchanged;
// non-nil fields are persisted even when equal to an inherited fallback value.
type SettingsUpdate struct {
	Home             *string
	DefaultToolchain *string
	ManifestURL      *string
	DistServer       *string
	AutoSelfUpdate   *string
	AutoInstall      *bool
	LinkMode         *string
	DefaultHost      *string
	Overrides        map[string]string
	OverrideChanges  map[string]*string
}

func DefaultSettings() Settings {
	return Settings{
		Version:        currentSettingsVersion,
		ManifestURL:    DefaultManifestURL,
		AutoSelfUpdate: AutoSelfUpdateCheck,
		AutoInstall:    true,
		LinkMode:       "hardlink",
		Overrides:      make(map[string]string),
	}
}

func copySettings(s *Settings) *Settings {
	if s == nil {
		return nil
	}
	cp := *s
	cp.Overrides = maps.Clone(s.Overrides)
	return &cp
}

// DefaultFallbackPath returns the system fallback settings path, honoring CJV_FALLBACK_SETTINGS.
func DefaultFallbackPath() string {
	if p := os.Getenv(EnvFallbackSettings); p != "" {
		return p
	}
	if runtime.GOOS == "windows" {
		return filepath.Join(os.Getenv("ProgramData"), "cjv", "settings.toml")
	}
	return "/etc/cjv/settings.toml"
}

// LoadSettings loads settings from path, returning defaults if the file does not exist.
func LoadSettings(path string) (*Settings, error) {
	s, _, err := loadSettingsWithMeta(path)
	return s, err
}

// LoadSettingsWithFallback loads user settings and merges undefined fields from the fallback file.
func LoadSettingsWithFallback(userPath string) (*Settings, toml.MetaData, error) {
	s, meta, err := loadSettingsWithMeta(userPath)
	if err != nil {
		return nil, toml.MetaData{}, err
	}
	applyFallback(s, meta)
	return s, meta, nil
}

func loadSettingsWithMeta(path string) (*Settings, toml.MetaData, error) {
	s := DefaultSettings()
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &s, toml.MetaData{}, nil
		}
		return nil, toml.MetaData{}, fmt.Errorf("failed to read settings from %s: %w", path, err)
	}
	s, md, err := decodeSettingsTOML(data)
	if err != nil {
		return nil, toml.MetaData{}, fmt.Errorf("failed to parse settings from %s: %w", path, err)
	}
	if err := applyDecodedSettings(&s, md); err != nil {
		return nil, toml.MetaData{}, err
	}
	return &s, md, nil
}

func decodeSettingsTOML(data []byte) (Settings, toml.MetaData, error) {
	s := DefaultSettings()
	md, err := toml.NewDecoder(bytes.NewReader(data)).Decode(&s)
	return s, md, err
}

func applyDecodedSettings(s *Settings, md toml.MetaData) error {
	for _, key := range md.Undecoded() {
		slog.Warn(i18n.T("UnknownSettingsField", i18n.MsgData{"Field": key.String()}))
	}
	if s.Overrides == nil {
		s.Overrides = make(map[string]string)
	}
	if s.ManifestURL == "" {
		s.ManifestURL = DefaultManifestURL
	}
	if s.LinkMode == "" {
		s.LinkMode = "hardlink"
	}
	if s.LinkMode != "hardlink" && s.LinkMode != "copy" {
		return fmt.Errorf("invalid link_mode %q: expected hardlink or copy", s.LinkMode)
	}
	if s.Version == 0 {
		s.Version = 1
	}
	if s.Version > currentSettingsVersion {
		return fmt.Errorf("%s", i18n.T("UnsupportedSettingsVersion", i18n.MsgData{
			"Version": strconv.Itoa(s.Version),
		}))
	}
	s.GitCodeAPIKey = ""
	s.Version = currentSettingsVersion
	return nil
}

func applyFallback(s *Settings, meta toml.MetaData) {
	fbPath := DefaultFallbackPath()
	fb, fbErr := loadFallbackSettings(fbPath)
	if fbErr != nil {
		if errors.Is(fbErr, os.ErrNotExist) {
			slog.Debug("fallback settings not found", "path", fbPath)
		} else {
			slog.Warn("failed to load fallback settings", "path", fbPath, "error", fbErr)
		}
		return
	}
	if !meta.IsDefined("home") && fb.Home != "" {
		s.Home = fb.Home
	}
	if !meta.IsDefined("default_toolchain") && fb.DefaultToolchain != "" {
		s.DefaultToolchain = fb.DefaultToolchain
	}
	if !meta.IsDefined("manifest_url") && fb.ManifestURL != "" {
		s.ManifestURL = fb.ManifestURL
	}
	if !meta.IsDefined("dist_server") && fb.DistServer != "" {
		s.DistServer = fb.DistServer
	}
	if !meta.IsDefined("auto_self_update") && fb.AutoSelfUpdate != "" {
		s.AutoSelfUpdate = fb.AutoSelfUpdate
	}
	if !meta.IsDefined("auto_install") {
		s.AutoInstall = fb.AutoInstall
	}
	if !meta.IsDefined("link_mode") {
		s.LinkMode = fb.LinkMode
	}
	if !meta.IsDefined("default_host") && fb.DefaultHost != "" {
		s.DefaultHost = fb.DefaultHost
	}
}

func loadFallbackSettings(path string) (*Settings, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	s, md, err := decodeSettingsTOML(data)
	if err != nil {
		return nil, err
	}
	if err := applyDecodedSettings(&s, md); err != nil {
		return nil, err
	}
	return &s, nil
}

func (s *Settings) ResolveDistServer() string {
	if v := strings.TrimSpace(os.Getenv(EnvDistServer)); v != "" {
		return v
	}
	return strings.TrimSpace(s.DistServer)
}

func ResolveAutoInstall(fallback bool) (bool, error) {
	value := strings.TrimSpace(os.Getenv(EnvAutoInstall))
	if value == "" {
		return fallback, nil
	}
	enabled, err := strconv.ParseBool(value)
	if err != nil {
		return false, fmt.Errorf("invalid %s value %q: expected 0, 1, false, or true", EnvAutoInstall, value)
	}
	return enabled, nil
}

func SaveSettings(s *Settings, path string) error {
	return NewSettingsFile(path).Save(s)
}

// SettingsFile caches reads for one invocation and serializes writes through a
// sibling lock file while tracking user-defined TOML keys separately from
// inherited fallback values.
type SettingsFile struct {
	path   string
	cached *Settings
	mu     sync.Mutex
}

func NewSettingsFile(path string) *SettingsFile {
	return &SettingsFile{path: path}
}

func (sf *SettingsFile) Path() string { return sf.path }

func (sf *SettingsFile) Invalidate() {
	sf.mu.Lock()
	defer sf.mu.Unlock()
	sf.cached = nil
}

func (sf *SettingsFile) Load() (*Settings, error) {
	sf.mu.Lock()
	defer sf.mu.Unlock()
	if sf.cached == nil {
		s, _, err := loadUserAndEffective(sf.path)
		if err != nil {
			return nil, err
		}
		sf.cached = s
	}
	cp := copySettings(sf.cached)
	cp.baseline = copySettings(sf.cached)
	cp.baseline.baseline = nil
	return cp, nil
}

// Save persists changes made to a loaded Settings snapshot, or writes a complete
// settings document when s was constructed from scratch.
func (sf *SettingsFile) Save(s *Settings) error {
	return sf.SaveContext(context.Background(), s)
}

// SaveContext persists changes while honoring ctx when acquiring the file lock.
func (sf *SettingsFile) SaveContext(ctx context.Context, s *Settings) error {
	_, err := sf.mutateValues(ctx, func(_ *Settings, values map[string]any) error {
		if s.baseline == nil {
			clear(values)
			maps.Copy(values, fullSettingsValues(s))
			return nil
		}
		applyStructDiff(values, s.baseline, s)
		return nil
	})
	return err
}

// Update persists explicit user choices without copying inherited fallback values.
func (sf *SettingsFile) Update(update SettingsUpdate) (bool, error) {
	return sf.UpdateContext(context.Background(), update)
}

// UpdateContext persists explicit user choices while honoring ctx when acquiring the file lock.
func (sf *SettingsFile) UpdateContext(ctx context.Context, update SettingsUpdate) (bool, error) {
	return sf.MutateContext(ctx, func(*Settings) (SettingsUpdate, error) { return update, nil })
}

// Mutate computes a SettingsUpdate from the latest effective settings under the file lock.
func (sf *SettingsFile) Mutate(fn func(*Settings) (SettingsUpdate, error)) (bool, error) {
	return sf.MutateContext(context.Background(), fn)
}

// MutateContext computes a SettingsUpdate from the latest effective settings under the file lock,
// honoring ctx while waiting on settings.toml.lock or writing atomically.
func (sf *SettingsFile) MutateContext(ctx context.Context, fn func(*Settings) (SettingsUpdate, error)) (bool, error) {
	return sf.mutateValues(ctx, func(latest *Settings, values map[string]any) error {
		update, err := fn(copySettings(latest))
		if err != nil {
			return err
		}
		update.apply(values)
		return nil
	})
}

func (sf *SettingsFile) mutateValues(ctx context.Context, fn func(*Settings, map[string]any) error) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	sf.mu.Lock()
	defer sf.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(sf.path), 0o755); err != nil {
		return false, err
	}
	lock, err := fsops.LockFile(ctx, sf.path+".lock")
	if err != nil {
		return false, err
	}
	defer lock.Close() //nolint:errcheck

	latest, before, err := loadUserAndEffective(sf.path)
	if err != nil {
		return false, err
	}
	values := cloneSettingsMap(before)
	if err := fn(latest, values); err != nil {
		return false, err
	}
	if maps.EqualFunc(values, before, settingsValueEqual) {
		sf.cached = latest
		return false, nil
	}
	data, next, err := prepareSettingsValues(values)
	if err != nil {
		return false, err
	}
	if err := fsops.WriteFileAtomicContext(ctx, sf.path, data, 0o644); err != nil {
		return false, err
	}
	sf.cached = next
	return true, nil
}

func loadUserAndEffective(path string) (*Settings, map[string]any, error) {
	s, meta, err := LoadSettingsWithFallback(path)
	if err != nil {
		return nil, nil, err
	}
	persisted := settingsValues(s)
	for key := range persisted {
		if key != "version" && !meta.IsDefined(key) {
			delete(persisted, key)
		}
	}
	if len(s.Overrides) == 0 {
		delete(persisted, "overrides")
	}
	return s, persisted, nil
}

func prepareSettingsValues(values map[string]any) ([]byte, *Settings, error) {
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(values); err != nil {
		return nil, nil, err
	}
	s, meta, err := decodeSettingsTOML(buf.Bytes())
	if err != nil {
		return nil, nil, fmt.Errorf("invalid settings document: %w", err)
	}
	if err := applyDecodedSettings(&s, meta); err != nil {
		return nil, nil, err
	}
	applyFallback(&s, meta)
	return buf.Bytes(), &s, nil
}

func (u SettingsUpdate) apply(values map[string]any) {
	setPtr(values, "home", u.Home)
	setPtr(values, "default_toolchain", u.DefaultToolchain)
	setPtr(values, "manifest_url", u.ManifestURL)
	setPtr(values, "dist_server", u.DistServer)
	setPtr(values, "auto_self_update", u.AutoSelfUpdate)
	setPtr(values, "auto_install", u.AutoInstall)
	setPtr(values, "default_host", u.DefaultHost)
	setPtr(values, "link_mode", u.LinkMode)
	if u.Overrides != nil {
		if len(u.Overrides) == 0 {
			delete(values, "overrides")
		} else {
			values["overrides"] = maps.Clone(u.Overrides)
		}
	}
	if len(u.OverrideChanges) > 0 {
		overrides, _ := values["overrides"].(map[string]string)
		overrides = maps.Clone(overrides)
		if overrides == nil {
			overrides = make(map[string]string)
		}
		for path, val := range u.OverrideChanges {
			if val == nil {
				delete(overrides, path)
			} else {
				overrides[path] = *val
			}
		}
		if len(overrides) == 0 {
			delete(values, "overrides")
		} else {
			values["overrides"] = overrides
		}
	}
}

func applyStructDiff(values map[string]any, base, edited *Settings) {
	before := settingsValues(base)
	after := settingsValues(edited)
	for key, val := range after {
		if key == "overrides" {
			continue
		}
		if !settingsValueEqual(val, before[key]) {
			values[key] = val
		}
	}
	if !maps.Equal(base.Overrides, edited.Overrides) {
		current, _ := values["overrides"].(map[string]string)
		merged := maps.Clone(current)
		if merged == nil {
			merged = make(map[string]string)
		}
		for k := range base.Overrides {
			if _, ok := edited.Overrides[k]; !ok {
				delete(merged, k)
			}
		}
		for k, v := range edited.Overrides {
			if old, ok := base.Overrides[k]; !ok || old != v {
				merged[k] = v
			}
		}
		if len(merged) == 0 {
			delete(values, "overrides")
		} else {
			values["overrides"] = merged
		}
	}
}

func setPtr[T string | bool](values map[string]any, key string, value *T) {
	if value != nil {
		values[key] = *value
	}
}

func settingsValues(s *Settings) map[string]any {
	return map[string]any{
		"version":           currentSettingsVersion,
		"home":              s.Home,
		"default_toolchain": s.DefaultToolchain,
		"manifest_url":      s.ManifestURL,
		"dist_server":       s.DistServer,
		"auto_self_update":  s.AutoSelfUpdate,
		"auto_install":      s.AutoInstall,
		"default_host":      s.DefaultHost,
		"link_mode":         s.LinkMode,
		"overrides":         maps.Clone(s.Overrides),
	}
}

func fullSettingsValues(s *Settings) map[string]any {
	v := settingsValues(s)
	for _, key := range []string{"home", "dist_server", "default_host"} {
		if v[key] == "" {
			delete(v, key)
		}
	}
	if len(s.Overrides) == 0 {
		delete(v, "overrides")
	}
	return v
}

func cloneSettingsMap(m map[string]any) map[string]any {
	cp := maps.Clone(m)
	if overrides, ok := cp["overrides"].(map[string]string); ok {
		cp["overrides"] = maps.Clone(overrides)
	}
	return cp
}

func settingsValueEqual(a, b any) bool {
	if overrides, ok := a.(map[string]string); ok {
		other, ok := b.(map[string]string)
		return ok && maps.Equal(overrides, other)
	}
	return a == b
}
