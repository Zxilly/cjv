package lifecycle

import (
	"context"
	"sync"

	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/dist"
	"github.com/Zxilly/cjv/internal/progress"
	sdktarget "github.com/Zxilly/cjv/internal/target"
	"github.com/Zxilly/cjv/internal/toolchain"
)

// Options carries what an operation needs from its caller. The install
// implementation is shared by CLI commands and proxy auto-install;
// presentation stays outside the core module.
type Options struct {
	Progress       progress.Sink
	ConfigurePath  bool
	AllowMissing   bool
	AllowDowngrade bool

	dependencies    map[string]toolchain.Installation
	preserveDefault bool
	history         *preparedHistory
}

func (o Options) sink() progress.Sink {
	return progress.Or(o.Progress)
}

func (o Options) emit(e progress.Event) {
	o.sink().Report(e)
}

// ResolvedToolchain holds the result of toolchain resolution.
type ResolvedToolchain struct {
	Name        string
	URL         string
	SHA256      string
	ArchiveName string
	Tuple       string
}

// Distribution is what one operation resolves against: the user settings it
// was opened from, the distribution source those settings select, and the
// host tuple. Source metadata is fetched at most once per Distribution, and
// the manifest progress note is emitted at most once.
type Distribution struct {
	File      *config.SettingsFile
	Settings  *config.Settings
	Source    *dist.Source
	HostTuple string

	progress progress.Sink
	noteOnce sync.Once
}

// OpenDistribution loads user settings and resolves the distribution source
// and host tuple they select. Remote catalog reads neither lock nor recover
// local installations.
func OpenDistribution(opts Options) (*Distribution, error) {
	sf, settings, err := config.LoadDefaultSettings()
	if err != nil {
		return nil, err
	}
	source, err := dist.NewSource(settings)
	if err != nil {
		return nil, err
	}
	hostTuple, err := sdktarget.CurrentHostTuple(settings.DefaultHost)
	if err != nil {
		return nil, err
	}
	return &Distribution{
		File:      sf,
		Settings:  settings,
		Source:    source,
		HostTuple: hostTuple,
		progress:  opts.sink(),
	}, nil
}

type installationDistribution struct {
	*Distribution
	names     []string
	installed map[string]toolchain.Installation
}

func openInstallationDistribution(ctx context.Context, opts Options) (*installationDistribution, error) {
	lock, err := toolchain.LockHome(ctx)
	if err != nil {
		return nil, err
	}
	defer lock.Close() //nolint:errcheck
	if err := lock.Recover(); err != nil {
		return nil, err
	}
	if err := lock.MigrateLegacy(); err != nil {
		return nil, err
	}
	d, err := OpenDistribution(opts)
	if err != nil {
		return nil, err
	}
	names, err := toolchain.ListInstalled()
	if err != nil {
		return nil, err
	}
	installed := make(map[string]toolchain.Installation, len(names))
	for _, name := range names {
		dir, err := config.ToolchainDirFor(name)
		if err != nil {
			return nil, err
		}
		if record, err := toolchain.ReadInstallation(dir); err == nil {
			installed[name] = record
		}
	}
	return &installationDistribution{
		Distribution: d,
		names:        names,
		installed:    installed,
	}, nil
}

// TargetTuple composes the host tuple with a cross-compile environment such
// as "ohos". An empty environment yields the host tuple.
func (d *Distribution) TargetTuple(environment string) (string, error) {
	return sdktarget.CurrentTargetTuple(d.Settings.DefaultHost, environment)
}

func (d *Distribution) note() {
	d.noteOnce.Do(func() {
		d.progress.Report(progress.Event{Kind: progress.FetchingManifest})
	})
}

// Resolve turns a channel, version, or channel-version request into the
// concrete release the source publishes for tuple.
func (d *Distribution) Resolve(ctx context.Context, name toolchain.ToolchainName, tuple string) (ResolvedToolchain, error) {
	if tuple == "" {
		tuple = d.HostTuple
		if name.Host != "" {
			tuple = name.Host
		}
	}
	canonical, err := toolchain.CanonicalHostName(name, d.HostTuple)
	if err != nil {
		return ResolvedToolchain{}, err
	}
	name = canonical
	d.note()
	release, err := d.Source.ResolveToolchain(ctx, name.Channel, name.Version, tuple)
	if err != nil {
		return ResolvedToolchain{}, err
	}
	resolved := toolchain.ToolchainName{Channel: release.Channel, Version: release.Version}
	if name.Host != "" {
		resolved.Host = name.Host
	}
	if id, parseErr := sdktarget.ParseIdentity(tuple); parseErr == nil && id.IsTargetVariant() {
		resolved.Host = ""
		resolved.Target = tuple
	}
	resolved, err = toolchain.CanonicalHostName(resolved, d.HostTuple)
	if err != nil {
		return ResolvedToolchain{}, err
	}
	if spec, ok := release.Channel.Spec(); ok && spec.AllowEmptySHA256 && release.Download.SHA256 == "" {
		d.progress.Report(progress.Event{Kind: progress.NightlyNoChecksum})
	}
	return ResolvedToolchain{
		Name:        resolved.String(),
		URL:         release.Download.URL,
		SHA256:      release.Download.SHA256,
		ArchiveName: release.Download.Name,
		Tuple:       tuple,
	}, nil
}
