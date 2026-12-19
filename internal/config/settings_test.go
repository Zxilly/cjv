package config

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/Zxilly/cjv/internal/fsops"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMutateContextHonorsCancellationOnLock(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.toml")
	sf := NewSettingsFile(path)

	held, err := fsops.LockFile(t.Context(), path+".lock")
	require.NoError(t, err)
	t.Cleanup(func() { _ = held.Close() })

	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Millisecond)
	defer cancel()
	choice := "lts"
	_, err = sf.MutateContext(ctx, func(*Settings) (SettingsUpdate, error) {
		return SettingsUpdate{DefaultToolchain: &choice}, nil
	})
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestSettingsDefaultsAndRoundTrip(t *testing.T) {
	s := DefaultSettings()
	assert.Empty(t, s.DefaultToolchain)
	assert.Empty(t, s.DistServer)
	assert.Equal(t, DefaultManifestURL, s.ManifestURL)
	assert.Equal(t, "check", s.AutoSelfUpdate)
	assert.True(t, s.AutoInstall)
	assert.Equal(t, "hardlink", s.LinkMode)

	assert.True(t, ValidAutoSelfUpdate("enable"))
	assert.True(t, ValidAutoSelfUpdate("disable"))
	assert.True(t, ValidAutoSelfUpdate("check"))
	assert.False(t, ValidAutoSelfUpdate("Enable"))
	assert.False(t, ValidAutoSelfUpdate("true"))

	path := filepath.Join(t.TempDir(), "settings.toml")
	s.DefaultToolchain = "lts-1.0.5"
	s.DistServer = "https://dist.example.com/cjv"
	s.Overrides["/home/user/project"] = "cjcj-0.0.2"
	require.NoError(t, SaveSettings(&s, path))

	loaded, err := LoadSettings(path)
	require.NoError(t, err)
	assert.Equal(t, 1, loaded.Version)
	assert.Equal(t, "lts-1.0.5", loaded.DefaultToolchain)
	assert.Equal(t, "https://dist.example.com/cjv", loaded.DistServer)
	assert.Equal(t, "cjcj-0.0.2", loaded.Overrides["/home/user/project"])
}

func TestSettingsValidationAndEnvOverrides(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.toml")

	// Missing returns defaults
	missing, err := LoadSettings(filepath.Join(t.TempDir(), "missing.toml"))
	require.NoError(t, err)
	assert.Equal(t, DefaultSettings(), *missing)

	// Empty manifest_url restored; legacy gitcode_api_key stripped
	require.NoError(t, os.WriteFile(path, []byte("manifest_url = \"\"\ngitcode_api_key = \"secret\"\n"), 0o644))
	s, err := LoadSettings(path)
	require.NoError(t, err)
	assert.Equal(t, DefaultManifestURL, s.ManifestURL)
	assert.Empty(t, s.GitCodeAPIKey)
	require.NoError(t, SaveSettings(s, path))
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "gitcode_api_key")

	// Invalid link_mode, future version, malformed TOML
	for _, bad := range []string{
		"version = 1\nlink_mode = \"symlink\"\n",
		"version = 999\n",
		"[broken\nno closing",
	} {
		require.NoError(t, os.WriteFile(path, []byte(bad), 0o644))
		_, err = LoadSettings(path)
		assert.Error(t, err)
	}

	// DistServer & AutoInstall env overrides
	ds := DefaultSettings()
	ds.DistServer = " https://settings.example.com/cjv/ "
	t.Setenv(EnvDistServer, " https://env.example.com/cjv/ ")
	assert.Equal(t, "https://env.example.com/cjv/", ds.ResolveDistServer())
	t.Setenv(EnvDistServer, "")
	assert.Equal(t, "https://settings.example.com/cjv/", ds.ResolveDistServer())

	t.Setenv(EnvAutoInstall, "0")
	enabled, err := ResolveAutoInstall(true)
	require.NoError(t, err)
	assert.False(t, enabled)
	t.Setenv(EnvAutoInstall, "invalid")
	_, err = ResolveAutoInstall(true)
	require.ErrorContains(t, err, EnvAutoInstall)
}

func TestFallbackMergingAndNonBaking(t *testing.T) {
	base := t.TempDir()
	user := filepath.Join(base, "user.toml")
	fallback := filepath.Join(base, "fallback.toml")
	t.Setenv(EnvFallbackSettings, fallback)
	assert.Equal(t, fallback, DefaultFallbackPath())

	require.NoError(t, os.WriteFile(fallback, []byte(`
default_toolchain = "lts-1.0.0"
dist_server = "https://dist.example.com/cjv"
auto_self_update = "disable"
auto_install = false
link_mode = "copy"
`), 0o644))
	require.NoError(t, os.WriteFile(user, []byte(`manifest_url = "https://user.example.com"`+"\n"), 0o644))

	sf := NewSettingsFile(user)
	s, err := sf.Load()
	require.NoError(t, err)
	assert.Equal(t, "https://user.example.com", s.ManifestURL)
	assert.Equal(t, "lts-1.0.0", s.DefaultToolchain)
	assert.Equal(t, "https://dist.example.com/cjv", s.DistServer)
	assert.False(t, s.AutoInstall)
	assert.Equal(t, "copy", s.LinkMode)

	// Updating one user choice must NOT bake fallback values into user.toml.
	choice := "cjcj"
	changed, err := sf.Update(SettingsUpdate{DefaultToolchain: &choice})
	require.NoError(t, err)
	assert.True(t, changed)
	changed, err = sf.Update(SettingsUpdate{DefaultToolchain: &choice})
	require.NoError(t, err)
	assert.False(t, changed)

	loaded, err := sf.Load()
	require.NoError(t, err)
	require.NoError(t, sf.Save(loaded))

	var stored map[string]any
	_, err = toml.DecodeFile(user, &stored)
	require.NoError(t, err)
	assert.Equal(t, "cjcj", stored["default_toolchain"])
	assert.NotContains(t, stored, "dist_server")
	assert.NotContains(t, stored, "auto_install")
	assert.NotContains(t, stored, "link_mode")

	// Corrupted fallback does not block user settings.
	require.NoError(t, os.WriteFile(fallback, []byte("[[[invalid"), 0o644))
	sf.Invalidate()
	loaded, err = sf.Load()
	require.NoError(t, err)
	assert.Equal(t, "cjcj", loaded.DefaultToolchain)
}

func TestSettingsFileCacheMergeAndValidation(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(EnvFallbackSettings, filepath.Join(dir, "no-fallback.toml"))
	path := filepath.Join(dir, "settings.toml")
	first, second := NewSettingsFile(path), NewSettingsFile(path)

	old, err := first.Load()
	require.NoError(t, err)
	secondCopy, err := first.Load()
	require.NoError(t, err)
	assert.NotSame(t, old, secondCopy)

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { _, _ = first.Load() })
	}
	wg.Wait()

	defaultName, projectName := "lts", "sts"
	_, err = first.Update(SettingsUpdate{DefaultToolchain: &defaultName, OverrideChanges: map[string]*string{"first": &projectName}})
	require.NoError(t, err)
	autoInstall := false
	_, err = second.Update(SettingsUpdate{AutoInstall: &autoInstall, OverrideChanges: map[string]*string{"second": &defaultName}})
	require.NoError(t, err)

	old.AutoSelfUpdate = AutoSelfUpdateDisable
	old.Overrides["third"] = "nightly"
	require.NoError(t, first.Save(old))

	got, err := NewSettingsFile(path).Load()
	require.NoError(t, err)
	assert.Equal(t, "lts", got.DefaultToolchain)
	assert.False(t, got.AutoInstall)
	assert.Equal(t, AutoSelfUpdateDisable, got.AutoSelfUpdate)
	assert.Equal(t, map[string]string{"first": "sts", "second": "lts", "third": "nightly"}, got.Overrides)

	// Invalid UTF-8 rejected before publishing
	invalid := "sdk-\xff"
	changed, err := first.Update(SettingsUpdate{DefaultToolchain: &invalid})
	require.Error(t, err)
	assert.False(t, changed)
	cached, err := first.Load()
	require.NoError(t, err)
	assert.Equal(t, "lts", cached.DefaultToolchain)
}

func TestSettingsFileProcessHelper(t *testing.T) {
	path := os.Getenv("CJV_TEST_SETTINGS_PATH")
	if path == "" {
		return
	}
	name := os.Getenv("CJV_TEST_SETTINGS_WRITER")
	sf := NewSettingsFile(path)
	_, err := sf.Load()
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path+".ready-"+name, nil, 0o600))
	deadline := time.Now().Add(15 * time.Second)
	for {
		if _, err := os.Stat(path + ".start"); err == nil {
			break
		}
		require.True(t, time.Now().Before(deadline), "parent did not release writers")
		time.Sleep(10 * time.Millisecond)
	}
	_, err = sf.Mutate(func(latest *Settings) (SettingsUpdate, error) {
		value := fmt.Sprintf("seen-%d", len(latest.Overrides))
		return SettingsUpdate{OverrideChanges: map[string]*string{name: &value}}, nil
	})
	require.NoError(t, err)
}

func TestSettingsFileConcurrentProcessesUseSettingsPathLock(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "shared-settings.toml")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	type worker struct {
		cmd    *exec.Cmd
		output bytes.Buffer
	}
	workers := make([]*worker, 4)
	for i := range workers {
		name := fmt.Sprint(i)
		w := &worker{cmd: exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSettingsFileProcessHelper$")}
		w.cmd.Env = append(os.Environ(),
			"CJV_TEST_SETTINGS_PATH="+path,
			"CJV_TEST_SETTINGS_WRITER="+name,
			EnvHome+"="+filepath.Join(dir, "data-"+name),
			EnvFallbackSettings+"="+filepath.Join(dir, "no-fallback.toml"))
		w.cmd.Stdout, w.cmd.Stderr = &w.output, &w.output
		require.NoError(t, w.cmd.Start())
		workers[i] = w
	}
	require.Eventually(t, func() bool {
		ready, _ := filepath.Glob(path + ".ready-*")
		return len(ready) == len(workers)
	}, 10*time.Second, 10*time.Millisecond)
	require.NoError(t, os.WriteFile(path+".start", nil, 0o600))
	for _, w := range workers {
		require.NoError(t, w.cmd.Wait(), w.output.String())
	}
	got, err := LoadSettings(path)
	require.NoError(t, err)
	require.Len(t, got.Overrides, len(workers))
	values := make([]string, 0, len(got.Overrides))
	for _, value := range got.Overrides {
		values = append(values, value)
	}
	assert.ElementsMatch(t, []string{"seen-0", "seen-1", "seen-2", "seen-3"}, values)
}
