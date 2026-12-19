package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/component"
	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/dist"
	"github.com/Zxilly/cjv/internal/fsops"
	"github.com/Zxilly/cjv/internal/i18n"
	"github.com/Zxilly/cjv/internal/progress"
	"github.com/Zxilly/cjv/internal/sdktools"
	"github.com/Zxilly/cjv/internal/selfupdate"
	sdktarget "github.com/Zxilly/cjv/internal/target"
	"github.com/Zxilly/cjv/internal/toolchain"
)

// InstallRequest names what an install brings into CJV_HOME.
type InstallRequest struct {
	Toolchain  string
	Targets    []string
	Components []string
	Force      bool
	NoUpdate   bool
	Reinstall  bool
}

// Install resolves the request against the configured distribution source
// and places the host toolchain, its target variants, and their components.
func Install(ctx context.Context, req InstallRequest, opts Options) error {
	if req.NoUpdate && (req.Force || req.Reinstall) {
		return fmt.Errorf("cannot combine no-update with force or reinstall")
	}
	opts.AllowMissing = opts.AllowMissing || req.Force
	if ctx == nil {
		ctx = context.Background()
	}
	name, err := toolchain.ParseToolchainName(req.Toolchain)
	if err != nil {
		return err
	}
	if name.IsCustom() {
		return errors.New(i18n.T("InstallCustomToolchain", i18n.MsgData{"Name": req.Toolchain}))
	}
	targets, err := sdktarget.NormalizeList(req.Targets)
	if err != nil {
		return err
	}
	if name.Target != "" && len(targets) > 0 {
		return fmt.Errorf("cannot combine target variant toolchain name %q with --target; pass the host toolchain name and --target instead", req.Toolchain)
	}

	d, err := openInstallationDistribution(ctx, opts)
	if err != nil {
		return err
	}
	req.Targets = targets
	if req.Reinstall {
		if dir, err := toolchain.FindInstalled(name); err == nil {
			record, err := toolchain.ReadInstallation(dir)
			if err != nil {
				return err
			}
			release, err := toolchain.ParseToolchainName(record.Release)
			if err != nil {
				return err
			}
			resolved, err := d.Resolve(ctx, release, record.Tuple)
			if err != nil {
				return err
			}
			_, err = installGroup(ctx, d, name, resolved, req, opts)
			return err
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if req.NoUpdate {
		if dir, err := toolchain.FindInstalled(name); err == nil {
			record, err := toolchain.ReadInstallation(dir)
			if err != nil {
				return err
			}
			tuple := record.Tuple
			if tuple == "" {
				tuple = d.HostTuple
				if name.Host != "" {
					tuple = name.Host
				}
				if name.Target != "" {
					tuple = name.Target
				}
			}
			_, err = installGroup(ctx, d, name, ResolvedToolchain{Name: record.Release, Tuple: tuple, SHA256: record.SHA256}, req, opts)
			return err
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if !req.Reinstall && name.Version != "" && !toolchain.IsVersionSelector(name.Version) && len(targets) == 0 && len(req.Components) == 0 {
		if dir, err := toolchain.FindInstalled(name); err == nil {
			identity, err := toolchain.ParseToolchainName(filepath.Base(dir))
			if err != nil {
				return err
			}
			record, err := toolchain.ReadInstallation(dir)
			if err != nil {
				return err
			}
			tuple := record.Tuple
			if tuple == "" {
				tuple = d.HostTuple
				if identity.Host != "" {
					tuple = identity.Host
				}
				if identity.Target != "" {
					tuple = identity.Target
				}
			}
			_, err = installGroup(ctx, d, identity, ResolvedToolchain{Name: record.Release, Tuple: tuple, SHA256: record.SHA256}, req, opts)
			return err
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	selector := name
	if name.Target != "" && name.Version == "" {
		selector, opts, err = selectTargetHost(ctx, name, opts)
		if err != nil {
			return err
		}
	}
	resolved, err := d.Resolve(ctx, selector, name.Target)
	if err != nil {
		return err
	}
	_, err = installGroup(ctx, d, name, resolved, req, opts)
	return err
}

// InstallTargetsForToolchain installs missing cross SDKs for the release already
// inside the selected host without upgrading that host.
func InstallTargetsForToolchain(ctx context.Context, input string, targets []string, opts Options) error {
	if len(targets) == 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	targets, err := sdktarget.NormalizeList(targets)
	if err != nil {
		return err
	}
	d, err := openInstallationDistribution(ctx, opts)
	if err != nil {
		return err
	}
	dir, _, selected, err := toolchain.FindActiveDir(input)
	if err != nil {
		return err
	}
	if selected.IsCustom() {
		return fmt.Errorf("custom toolchain %s has no published targets", input)
	}
	record, opts, err := captureDependency(ctx, filepath.Base(dir), opts)
	if err != nil {
		return err
	}
	host, err := toolchain.ParseToolchainName(record.Release)
	if err != nil {
		return err
	}
	if host.IsCustom() || host.Version == "" {
		return fmt.Errorf("toolchain %s has no release for cross SDK installation", input)
	}
	identity, err := toolchain.ParseToolchainName(filepath.Base(dir))
	if err != nil {
		return err
	}
	hostTuple := record.Tuple
	if hostTuple == "" {
		hostTuple = d.HostTuple
	}
	d.note()
	opts.preserveDefault = true
	_, err = installGroup(ctx, d, identity, ResolvedToolchain{Name: record.Release, Tuple: hostTuple, SHA256: record.SHA256}, InstallRequest{
		Toolchain: filepath.Base(dir),
		Targets:   targets,
		NoUpdate:  true,
	}, opts)
	return err
}

func captureDependency(ctx context.Context, identity string, opts Options) (toolchain.Installation, Options, error) {
	lock, err := toolchain.LockHome(ctx)
	if err != nil {
		return toolchain.Installation{}, opts, err
	}
	defer lock.Close() //nolint:errcheck
	if err := lock.Recover(); err != nil {
		return toolchain.Installation{}, opts, err
	}
	dir, err := component.RootsFor(identity)
	if err != nil {
		return toolchain.Installation{}, opts, err
	}
	current, err := readOptionalInstallation(dir.TcDir)
	if err != nil {
		return toolchain.Installation{}, opts, err
	}
	var record toolchain.Installation
	if current != nil {
		record = *current
	}
	opts.dependencies = maps.Clone(opts.dependencies)
	if opts.dependencies == nil {
		opts.dependencies = make(map[string]toolchain.Installation)
	}
	opts.dependencies[identity] = record
	return record, opts, nil
}

func selectTargetHost(ctx context.Context, selector toolchain.ToolchainName, opts Options) (toolchain.ToolchainName, Options, error) {
	hostIdentity, err := targetHostIdentity(selector)
	if err != nil {
		return selector, opts, err
	}
	record, opts, err := captureDependency(ctx, hostIdentity.String(), opts)
	if err != nil {
		return selector, opts, err
	}
	selector, err = selectTargetRelease(selector, hostIdentity, record)
	return selector, opts, err
}

func targetHostIdentity(selector toolchain.ToolchainName) (toolchain.ToolchainName, error) {
	hostIdentity := toolchain.ToolchainName{Channel: selector.Channel, Host: selector.Host}
	if selector.Target != "" {
		parts, err := sdktarget.ParseTuple(selector.Target)
		if err != nil {
			return hostIdentity, err
		}
		roots, rootErr := component.RootsFor(selector.Channel.String())
		if rootErr != nil {
			return hostIdentity, rootErr
		}
		current, readErr := readOptionalInstallation(roots.TcDir)
		if readErr != nil {
			return hostIdentity, readErr
		}
		if current != nil && current.Tuple != "" && current.Tuple != parts.Host {
			hostIdentity.Host = parts.Host
		} else if current == nil {
			candidate := toolchain.ToolchainName{Channel: selector.Channel, Host: parts.Host}
			if _, err := toolchain.FindInstalled(candidate); err == nil {
				hostIdentity = candidate
			}
		}
	}
	return hostIdentity, nil
}

func selectTargetRelease(selector, hostIdentity toolchain.ToolchainName, record toolchain.Installation) (toolchain.ToolchainName, error) {
	if record.Release != "" {
		parts, err := sdktarget.ParseTuple(selector.Target)
		if err != nil {
			return selector, err
		}
		if record.Tuple != "" && record.Tuple != parts.Host {
			return selector, fmt.Errorf("toolchain %s host changed during target resolution; retry", hostIdentity.String())
		}
		host, err := toolchain.ParseToolchainName(record.Release)
		if err != nil {
			return selector, err
		}
		selector.Version = host.Version
	}
	return selector, nil
}

func validateDependencies(opts Options) error {
	for identity, expected := range opts.dependencies {
		roots, err := component.RootsFor(identity)
		if err != nil {
			return err
		}
		current, err := readOptionalInstallation(roots.TcDir)
		if expected.Release == "" && err == nil && current == nil {
			continue
		}
		if err != nil || current == nil || *current != expected {
			return fmt.Errorf("toolchain %s changed during target installation; retry", identity)
		}
	}
	return nil
}

type installationSnapshot struct {
	roots    component.Roots
	record   *toolchain.Installation
	intents  []component.Intent
	metadata string
}

func readInstallationSnapshot(identity string) (installationSnapshot, error) {
	roots, err := component.RootsFor(identity)
	if err != nil {
		return installationSnapshot{}, err
	}
	snapshot := installationSnapshot{roots: roots}
	record, err := readOptionalInstallation(roots.TcDir)
	if err != nil {
		return snapshot, err
	}
	if record == nil {
		return snapshot, nil
	}
	snapshot.record = record
	snapshot.intents, err = component.InstalledIntents(roots)
	return snapshot, err
}

func readOptionalInstallation(dir string) (*toolchain.Installation, error) {
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	record, err := toolchain.ReadInstallation(dir)
	if err != nil {
		return nil, err
	}
	return &record, nil
}

func (s *installationSnapshot) captureMetadata() error {
	if s.record == nil {
		return nil
	}
	var err error
	s.metadata, err = componentState(filepath.Join(s.roots.TcDir, component.MetaDir))
	return err
}

func (s installationSnapshot) matches() bool {
	current, err := readInstallationSnapshot(filepath.Base(s.roots.TcDir))
	if err != nil {
		return false
	}
	if s.record == nil {
		return current.record == nil
	}
	if current.record == nil || *current.record != *s.record || !slices.Equal(current.intents, s.intents) {
		return false
	}
	return current.captureMetadata() == nil && current.metadata == s.metadata
}

func snapshotGroupMember(identity string) (*groupMember, error) {
	snapshot, err := readInstallationSnapshot(identity)
	if err != nil {
		return nil, err
	}
	return &groupMember{
		identity:  identity,
		installed: snapshot,
		intents:   slices.Clone(snapshot.intents),
	}, nil
}

func componentState(dir string) (string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var state strings.Builder
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return "", err
		}
		state.WriteString(entry.Name())
		state.WriteByte(0)
		state.Write(data)
		state.WriteByte(0)
	}
	return state.String(), nil
}

func groupedTrackingTargets(names []string, records map[string]toolchain.Installation, defaultHost string) map[string]bool {
	hosts := make(map[string]bool)
	for _, identity := range names {
		name, err := toolchain.ParseToolchainName(identity)
		if err != nil || name.IsCustom() || name.Version != "" || name.Target != "" {
			continue
		}
		record, ok := records[identity]
		if !ok {
			continue
		}
		tuple := record.Tuple
		if tuple == "" {
			tuple = name.Host
		}
		if tuple == "" {
			tuple = defaultHost
		}
		hosts[name.Channel.String()+"-"+tuple] = true
	}
	grouped := make(map[string]bool)
	for _, identity := range names {
		name, err := toolchain.ParseToolchainName(identity)
		if err != nil || name.IsCustom() || name.Version != "" || name.Target == "" {
			continue
		}
		parts, err := sdktarget.ParseTuple(name.Target)
		if err == nil && hosts[name.Channel.String()+"-"+parts.Host] {
			grouped[identity] = true
		}
	}
	return grouped
}

type groupMember struct {
	identity  string
	installed installationSnapshot
	release   ResolvedToolchain
	intents   []component.Intent
	drop      bool
	reinstall bool
}

type preparedGroupMember struct {
	*groupMember
	prepared component.Roots
}

func (m *groupMember) componentsChanged() bool {
	return !slices.Equal(m.installed.intents, m.intents)
}

func (m *groupMember) canReuseSDK() bool {
	return !m.reinstall && m.installed.record != nil && m.installed.record.Release == m.release.Name &&
		(m.installed.record.Tuple == "" || m.installed.record.Tuple == m.release.Tuple) &&
		(m.release.URL == "" || strings.EqualFold(m.installed.record.SHA256, m.release.SHA256))
}

func installGroup(ctx context.Context, d *installationDistribution, name toolchain.ToolchainName, rt ResolvedToolchain, req InstallRequest, opts Options) (bool, error) {
	tracking := name.Version == ""
	trackingHost := tracking && name.Target == ""
	if name.Target != "" {
		opts.preserveDefault = true
	}
	identity := selectedIdentity(rt, tracking)
	home, err := config.Home()
	if err != nil {
		return false, err
	}
	if err := config.EnsureDirs(); err != nil {
		return false, err
	}
	downloads, err := config.DownloadsDir()
	if err != nil {
		return false, err
	}
	preparation, err := dist.BeginPreparation(ctx, downloads)
	if err != nil {
		return false, err
	}
	defer preparation.Close() //nolint:errcheck

	lock, err := toolchain.LockHome(ctx)
	if err != nil {
		return false, err
	}
	if err := lock.Recover(); err != nil {
		_ = lock.Close()
		return false, err
	}
	if err := validateDependencies(opts); err != nil {
		_ = lock.Close()
		return false, err
	}
	var members []*groupMember
	snapshot := func(memberIdentity string) (*groupMember, error) {
		m, err := snapshotGroupMember(memberIdentity)
		if err != nil {
			return nil, err
		}
		m.reinstall = req.Reinstall
		if old, existed := d.installed[memberIdentity]; existed {
			if m.installed.record == nil {
				return nil, fmt.Errorf("toolchain %s was removed during installation; retry", memberIdentity)
			}
			if old != *m.installed.record {
				return nil, fmt.Errorf("toolchain %s changed during installation; retry", memberIdentity)
			}
		}
		return m, m.installed.captureMetadata()
	}
	host, err := snapshot(identity)
	if err != nil {
		_ = lock.Close()
		return false, err
	}
	if !req.Reinstall && (req.NoUpdate || !tracking) && host.installed.record != nil {
		release, err := toolchain.ParseToolchainName(host.installed.record.Release)
		if err != nil {
			_ = lock.Close()
			return false, err
		}
		rt.Name, rt.Tuple, rt.SHA256, rt.URL = release.String(), host.installed.record.Tuple, host.installed.record.SHA256, ""
		if rt.Tuple == "" {
			rt.Tuple = release.Target
			if rt.Tuple == "" {
				rt.Tuple = release.Host
			}
			if rt.Tuple == "" {
				rt.Tuple = d.HostTuple
			}
		}
	}
	host.release = rt
	members = append(members, host)
	tracked, err := trackedGroupTargets(name.Channel, rt.Tuple, trackingHost)
	if err != nil {
		_ = lock.Close()
		return false, err
	}
	targetNames := append([]string(nil), tracked...)
	for _, target := range req.Targets {
		tuple, err := sdktargetTuple(rt.Tuple, target)
		if err != nil {
			_ = lock.Close()
			return false, err
		}
		child := name
		child.Target = tuple
		if !tracking {
			concrete, _ := toolchain.ParseToolchainName(rt.Name)
			child.Channel, child.Version = concrete.Channel, concrete.Version
		}
		targetNames = append(targetNames, child.String())
	}
	slices.Sort(targetNames)
	targetNames = slices.Compact(targetNames)
	for _, targetName := range targetNames {
		m, err := snapshot(targetName)
		if err != nil {
			_ = lock.Close()
			return false, err
		}
		members = append(members, m)
	}
	if err := lock.Close(); err != nil {
		return false, err
	}

	requested, err := component.NormalizeList(req.Components)
	if err != nil {
		return false, err
	}
	for i, m := range members {
		if len(req.Targets) > 0 && i == 0 {
			continue
		}
		for _, c := range requested {
			if !slices.ContainsFunc(m.intents, func(intent component.Intent) bool { return intent.Name == c }) {
				m.intents = append(m.intents, component.Intent{Name: c})
			}
		}
	}
	selection := name
	if req.Reinstall && host.installed.record != nil {
		concrete, err := toolchain.ParseToolchainName(host.release.Name)
		if err != nil {
			return false, err
		}
		selection.Version = concrete.Version
	}
	if err := resolveGroup(ctx, d.Distribution, selection, members, opts); err != nil {
		return false, err
	}
	stage, err := preparation.TempDir(".cjv-group-*")
	if err != nil {
		return false, err
	}
	var changed []*preparedGroupMember
	for i, member := range members {
		m := &preparedGroupMember{groupMember: member}
		if m.drop {
			if m.installed.record != nil {
				changed = append(changed, m)
			}
			continue
		}
		reuse := m.canReuseSDK()
		if reuse && !m.componentsChanged() {
			continue
		}
		base := filepath.Join(stage, fmt.Sprint(i))
		if m.installed.record != nil && m.installed.record.Release != m.release.Name {
			opts.emit(progress.Event{Kind: progress.UpdateFound, Toolchain: m.identity, Replacement: m.release.Name})
		}
		m.prepared = component.Roots{
			TcDir:   filepath.Join(base, "sdk"),
			DocsDir: filepath.Join(base, "docs"),
			StdxDir: filepath.Join(base, "stdx"),
		}
		if !reuse {
			archive, err := preparation.Download(ctx, m.release.URL, m.release.SHA256, m.release.ArchiveName, opts.sink())
			if err != nil {
				return false, err
			}
			opts.emit(progress.Event{Kind: progress.Extracting})
			if err := dist.InstallSDK(ctx, archive, m.prepared.TcDir); err != nil {
				return false, preparation.RejectArchive(archive, err)
			}
			if err := validateInstallation(m.prepared.TcDir, m.release.Tuple); err != nil {
				return false, preparation.RejectArchive(archive, err)
			}
			if err := toolchain.WriteInstallation(m.prepared.TcDir, toolchain.Installation{
				Release: m.release.Name,
				Tuple:   m.release.Tuple,
				SHA256:  m.release.SHA256,
			}); err != nil {
				return false, err
			}
		}
		concrete, _ := toolchain.ParseToolchainName(m.release.Name)
		for _, intent := range m.intents {
			if reuse && slices.ContainsFunc(m.installed.intents, func(old component.Intent) bool { return old == intent }) {
				continue
			}
			if intent.Source != "" {
				_, err = component.Link(m.prepared, intent.Name, intent.Source, false)
			} else {
				err = component.PrepareFromSource(ctx, m.prepared, concrete, intent.Name, m.release.Tuple, false, d.Source, preparation, opts.sink())
			}
			if err != nil {
				return false, err
			}
		}
		changed = append(changed, m)
	}

	lock, err = toolchain.LockHome(ctx)
	if err != nil {
		return false, err
	}
	defer lock.Close() //nolint:errcheck
	if err := lock.Recover(); err != nil {
		return false, err
	}
	if err := validateDependencies(opts); err != nil {
		return false, err
	}
	nowTargets, err := trackedGroupTargets(name.Channel, rt.Tuple, trackingHost)
	if err != nil {
		return false, err
	}
	if !slices.Equal(nowTargets, tracked) {
		return false, fmt.Errorf("toolchain %s targets changed during installation; retry", identity)
	}
	for _, m := range members {
		if !m.installed.matches() {
			return false, fmt.Errorf("toolchain %s changed during installation; retry", m.identity)
		}
	}
	publishDefault := func() error {
		if opts.preserveDefault {
			return nil
		}
		return publishFirstDefault(ctx, d.Distribution, identity, opts)
	}
	if len(changed) == 0 {
		if err := publishDefault(); err != nil {
			return false, err
		}
		kind := progress.AlreadyUpToDate
		if !tracking || req.NoUpdate {
			kind = progress.ToolchainAlreadyInstalled
		}
		opts.emit(progress.Event{Kind: kind, Toolchain: identity})
		return false, nil
	}

	var publications []toolchainPublication
	for _, m := range changed {
		roots, err := component.RootsFor(m.identity)
		if err != nil {
			return false, err
		}
		if !m.drop && !m.canReuseSDK() && d.Settings.LinkMode == "hardlink" {
			if err := deduplicateSDK(m.prepared.TcDir, m.identity); err != nil {
				return false, err
			}
		}
		publication := toolchainPublication{
			identity: m.identity,
			roots:    toolchainRoots(m.prepared, roots),
			removed:  m.drop,
		}
		if !m.drop && m.canReuseSDK() {
			publication.roots, err = prepareGroupComponents(preparation, m, roots)
			if err != nil {
				return false, err
			}
		}
		publications = append(publications, publication)
	}
	if trackingHost && !req.Reinstall && host.installed.record != nil && slices.ContainsFunc(changed, func(m *preparedGroupMember) bool {
		return m.installed.record != nil && (m.drop || !m.canReuseSDK())
	}) {
		opts.history, err = prepareHistorySnapshot(ctx, home, identity, rt.Tuple, members)
		if err != nil {
			if opts.history != nil {
				opts.history.cleanup()
			}
			return false, err
		}
	}

	publishErr := publishPrepared(ctx, home, publications, publishDefault, opts)
	if opts.history != nil {
		opts.history.cleanup()
	}
	if publishErr != nil {
		return false, publishErr
	}
	for _, m := range changed {
		if m.drop {
			delete(d.installed, m.identity)
		} else {
			d.installed[m.identity] = toolchain.Installation{
				Release: m.release.Name,
				Tuple:   m.release.Tuple,
				SHA256:  m.release.SHA256,
			}
		}
	}
	preparation.Complete()
	if opts.history != nil {
		if _, err := pruneHistoryLocked(ctx, home, identity, DefaultHistoryRetention); err != nil {
			slog.Warn("could not prune toolchain history", "toolchain", identity, "error", err)
		}
	}
	return true, nil
}

func trackedGroupTargets(channel toolchain.Channel, hostTuple string, tracking bool) ([]string, error) {
	if !tracking {
		return nil, nil
	}
	installed, err := toolchain.ListInstalled()
	if err != nil {
		return nil, err
	}
	var names []string
	for _, identity := range installed {
		name, err := toolchain.ParseToolchainName(identity)
		if err == nil && name.Channel == channel && name.Version == "" && name.Target != "" && strings.HasPrefix(name.Target, hostTuple+"-") {
			names = append(names, identity)
		}
	}
	return names, nil
}

func sdktargetTuple(host, suffix string) (string, error) {
	id, err := sdktarget.ParseIdentity(host)
	if err != nil {
		return "", err
	}
	target, err := id.WithEnvironment(suffix)
	return target.Tuple(), err
}

func resolveGroup(ctx context.Context, d *Distribution, name toolchain.ToolchainName, members []*groupMember, opts Options) error {
	return resolveGroupPlan(ctx, d, name, members, opts, nil)
}

func resolveGroupPlan(ctx context.Context, d *Distribution, name toolchain.ToolchainName, members []*groupMember, opts Options, notes *[]string) error {
	host := members[0].release
	concrete, err := toolchain.ParseToolchainName(host.Name)
	if err != nil {
		return err
	}
	versions := []string{concrete.Version}
	if spec, ok := name.Channel.Spec(); ok && spec.HistoryCompatSolve && name.Version == "" && name.Target == "" && host.URL != "" && !opts.AllowMissing {
		_, versions, err = d.Source.ChannelVersions(ctx, name.Channel, host.Tuple)
		if err != nil {
			return err
		}
	}
	var unavailable error
	for _, version := range versions {
		if before := members[0].installed.record; before != nil && !opts.AllowDowngrade {
			old, _ := toolchain.ParseToolchainName(before.Release)
			if versionLess(version, old.Version) {
				break
			}
		}
		candidate := concrete
		candidate.Version = version
		if version != concrete.Version {
			members[0].release, err = d.Resolve(ctx, candidate, host.Tuple)
			if err != nil {
				return err
			}
		}
		unavailable = nil
		for i, m := range members {
			if i > 0 {
				child, _ := toolchain.ParseToolchainName(m.identity)
				if host.URL == "" && m.installed.record != nil {
					previous, parseErr := toolchain.ParseToolchainName(m.installed.record.Release)
					if parseErr != nil {
						return parseErr
					}
					if previous.Version == candidate.Version {
						m.release = ResolvedToolchain{Name: m.installed.record.Release, Tuple: child.Target, SHA256: m.installed.record.SHA256}
						err = nil
					} else {
						m.release, err = d.Resolve(ctx, candidate, child.Target)
					}
				} else {
					m.release, err = d.Resolve(ctx, candidate, child.Target)
				}
				if err != nil && opts.AllowMissing && isUnavailable(err) {
					slog.Warn("dropping unavailable target", "toolchain", m.identity, "release", version)
					m.drop = true
					continue
				}
				if err != nil {
					unavailable = err
					break
				}
			}
			var selected []component.Intent
			for _, intent := range m.intents {
				preserved := m.canReuseSDK() && slices.ContainsFunc(m.installed.intents, func(old component.Intent) bool { return old == intent })
				if intent.Source == "" && !preserved {
					platform := ""
					if intent.Name == component.Stdx {
						id, parseErr := sdktarget.ParseIdentity(m.release.Tuple)
						if parseErr != nil {
							return parseErr
						}
						platform, err = id.StdxPlatform()
						if err != nil {
							return err
						}
					}
					_, err = d.Source.ResolveComponent(ctx, candidate.Channel, version, string(intent.Name), platform)
					if err != nil && opts.AllowMissing && isUnavailable(err) {
						slog.Warn("dropping unavailable component", "toolchain", m.identity, "component", intent.Name, "release", version)
						continue
					}
					if err != nil {
						unavailable = err
						break
					}
				}
				selected = append(selected, intent)
			}
			if unavailable != nil {
				break
			}
			if opts.AllowMissing {
				m.intents = selected
			}
		}
		if unavailable == nil {
			return nil
		}
		if notes != nil && !slices.Contains(*notes, unavailable.Error()) {
			*notes = append(*notes, unavailable.Error())
		}
		if !isUnavailable(unavailable) {
			return unavailable
		}
	}
	if unavailable == nil {
		unavailable = fmt.Errorf("no compatible release without downgrading %s", members[0].identity)
	}
	return unavailable
}

func isUnavailable(err error) bool {
	return errors.As(err, new(*cjverr.ComponentNotPublishedError)) ||
		errors.As(err, new(*cjverr.VersionNotAvailableError)) ||
		errors.As(err, new(*cjverr.VersionNotFoundError))
}

func versionLess(a, b string) bool {
	return toolchain.CompareVersions(a, b) < 0
}

func selectedIdentity(rt ResolvedToolchain, tracking bool) string {
	if !tracking {
		return rt.Name
	}
	name, _ := toolchain.ParseToolchainName(rt.Name)
	name.Version = ""
	return name.String()
}

type rootChange struct {
	source      string
	destination string
}

type toolchainPublication struct {
	identity string
	roots    []rootChange
	removed  bool
}

func toolchainRoots(source, destination component.Roots) []rootChange {
	return []rootChange{
		{source.TcDir, destination.TcDir},
		{source.DocsDir, destination.DocsDir},
		{source.StdxDir, destination.StdxDir},
	}
}

type swappedRoot struct {
	source      string
	destination string
	backup      string
	existed     bool
	backedUp    bool
	placed      bool
	topTc       bool
}

// swapRoots atomically swaps staged roots into place via .old backups while the
// caller holds HomeLock, persisting .lifecycle.tx before mutating live roots,
// moving all destinations to .old in Phase 1, placing TcDir last in Phase 2,
// and rolling back all earlier steps on any error.
func swapRoots(ctx context.Context, changes []rootChange, createOnly bool, finalize, publish func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	tcRoot, tcErr := config.ToolchainsDir()
	if tcErr == nil {
		tcRoot = filepath.Clean(tcRoot)
	}

	items := make([]swappedRoot, len(changes))
	targets := make([]string, 0, len(changes))
	var created []string
	for i, change := range changes {
		item := swappedRoot{
			source:      change.source,
			destination: change.destination,
			backup:      config.BackupDir(change.destination),
			topTc:       tcErr == nil && filepath.Clean(filepath.Dir(change.destination)) == tcRoot,
		}
		if _, err := os.Lstat(change.destination); err == nil {
			if createOnly {
				return fmt.Errorf("%s: %w", change.destination, os.ErrExist)
			}
			item.existed = true
		} else if errors.Is(err, os.ErrNotExist) {
			created = append(created, change.destination)
		} else {
			return err
		}
		items[i] = item
		targets = append(targets, change.destination)
	}

	for _, item := range items {
		if err := removePathOrLinkRetry(item.backup + config.StagingSuffix); err != nil {
			return fmt.Errorf("clean backup %s: %w", item.backup, err)
		}
		if err := removePathOrLinkRetry(item.backup); err != nil {
			return fmt.Errorf("clean backup %s: %w", item.backup, err)
		}
	}

	tx, err := toolchain.BeginHomeTx(targets, created)
	if err != nil {
		return err
	}

	rollback := func(cause error) error {
		var rbErrs []error
		for i := len(items) - 1; i >= 0; i-- {
			item := items[i]
			if item.placed {
				if err := removePathOrLinkRetry(item.destination); err != nil {
					rbErrs = append(rbErrs, fmt.Errorf("rollback remove %s: %w", item.destination, err))
				}
			}
			if item.backedUp {
				if err := fsops.RenameRetry(item.backup, item.destination); err != nil {
					rbErrs = append(rbErrs, fmt.Errorf("rollback restore %s: %w", item.destination, err))
				}
			}
		}
		if len(rbErrs) == 0 {
			_ = tx.Clear()
		}
		return errors.Join(append([]error{cause}, rbErrs...)...)
	}

	// Phase 1: move all existing destinations to .old, moving top-level TcDir
	// roots out first (host TcDir first) so readers never enter a torn group.
	phase1Order := make([]int, 0, len(items))
	for i := range items {
		if items[i].topTc {
			phase1Order = append(phase1Order, i)
		}
	}
	for i := range items {
		if !items[i].topTc {
			phase1Order = append(phase1Order, i)
		}
	}
	for _, idx := range phase1Order {
		if err := ctx.Err(); err != nil {
			return rollback(err)
		}
		if !items[idx].existed {
			continue
		}
		if err := fsops.RenameRetry(items[idx].destination, items[idx].backup); err != nil {
			return rollback(fmt.Errorf("backup existing %s: %w", items[idx].destination, err))
		}
		items[idx].backedUp = true
	}

	// Phase 2: place new roots from staging, placing non-TcDir roots first and
	// top-level TcDir roots last in reverse order (host TcDir very last).
	phase2Order := make([]int, 0, len(items))
	for i := range items {
		if !items[i].topTc {
			phase2Order = append(phase2Order, i)
		}
	}
	for i := len(items) - 1; i >= 0; i-- {
		if items[i].topTc {
			phase2Order = append(phase2Order, i)
		}
	}
	for _, idx := range phase2Order {
		if err := ctx.Err(); err != nil {
			return rollback(err)
		}
		if items[idx].source == "" {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(items[idx].destination), 0o755); err != nil {
			return rollback(err)
		}
		if err := fsops.RenameRetry(items[idx].source, items[idx].destination); err != nil {
			return rollback(fmt.Errorf("place %s: %w", items[idx].destination, err))
		}
		items[idx].placed = true
	}

	if finalize != nil {
		if err := finalize(); err != nil {
			return rollback(err)
		}
	}
	if err := ctx.Err(); err != nil {
		return rollback(err)
	}
	if publish != nil {
		if err := publish(); err != nil {
			return rollback(err)
		}
	}

	if err := tx.Commit(); err != nil {
		slog.Warn("failed to commit lifecycle transaction marker", "error", err)
	}
	allCleaned := true
	for _, item := range items {
		if !item.backedUp {
			continue
		}
		bInfo, bErr := os.Lstat(item.backup)
		if errors.Is(bErr, os.ErrNotExist) {
			continue
		}
		if bErr == nil && fsops.IsLink(bInfo) {
			if rmErr := fsops.Retry(func() error { return os.Remove(item.backup) }); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				slog.Warn("failed to clean up link backup", "path", item.backup, "error", rmErr)
				allCleaned = false
			}
			continue
		}
		retired := item.backup + config.StagingSuffix
		if rErr := fsops.RenameRetry(item.backup, retired); rErr == nil {
			if rmErr := fsops.RemoveAllRetry(retired); rmErr != nil {
				slog.Warn("failed to clean up backup", "path", retired, "error", rmErr)
			}
		} else if rmErr := fsops.RemoveAllRetry(item.backup); rmErr != nil {
			slog.Warn("failed to clean up backup", "path", item.backup, "error", rmErr)
			allCleaned = false
		}
	}
	if allCleaned {
		_ = tx.Clear()
	}
	return nil
}

func removePathOrLinkRetry(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if fsops.IsLink(info) {
		return fsops.Retry(func() error {
			err := os.Remove(path)
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		})
	}
	return fsops.RemoveAllRetry(path)
}

func checkManagedParents(home string) error {
	return toolchain.CheckManagedParents(home)
}

func publishPrepared(ctx context.Context, home string, members []toolchainPublication, publish func() error, opts Options) error {
	if err := checkManagedParents(home); err != nil {
		return err
	}
	var stagingRoots []string
	defer func() {
		for _, stage := range stagingRoots {
			_ = fsops.RemoveAllRetry(stage)
		}
	}()

	var identities []string
	var changes []rootChange
	if opts.history != nil {
		changes = append(changes, rootChange{
			source:      opts.history.staging,
			destination: opts.history.path,
		})
	}
	for _, member := range members {
		identities = append(identities, member.identity)
		for _, change := range member.roots {
			if err := ctx.Err(); err != nil {
				return err
			}
			stageRoot, stage, err := publicationStaging(member.identity, change.destination)
			if err != nil {
				return err
			}
			if !slices.Contains(stagingRoots, stageRoot) {
				stagingRoots = append(stagingRoots, stageRoot)
				if err := fsops.RemoveAllRetry(stageRoot); err != nil {
					return err
				}
			}
			staged := rootChange{destination: change.destination}
			if change.source != "" {
				if _, err := os.Lstat(change.source); err == nil {
					if err := os.MkdirAll(filepath.Dir(stage), 0o755); err != nil {
						return err
					}
					if err := fsops.RenameRetry(change.source, stage); err != nil {
						if err := fsops.CopyTree(change.source, stage); err != nil {
							return err
						}
					}
					staged.source = stage
				} else if !errors.Is(err, os.ErrNotExist) {
					return err
				}
			}
			changes = append(changes, staged)
		}
	}

	if err := validateHistoryPublication(identities, opts.history); err != nil {
		return err
	}
	if err := swapRoots(ctx, changes, false, func() error {
		return finalizeInstalledToolchain(ctx)
	}, publish); err != nil {
		return err
	}
	for _, member := range members {
		if !member.removed {
			opts.emit(progress.Event{Kind: progress.ToolchainInstalled, Toolchain: member.identity})
		}
	}
	return nil
}

func publicationStaging(identity, destination string) (string, string, error) {
	roots, err := component.RootsFor(identity)
	if err != nil {
		return "", "", err
	}
	for _, root := range []string{roots.TcDir, roots.DocsDir, roots.StdxDir} {
		rel, err := filepath.Rel(root, destination)
		if err == nil && filepath.IsLocal(rel) {
			stage := config.StagingDir(root)
			return stage, filepath.Join(stage, rel), nil
		}
	}
	return "", "", fmt.Errorf("publication destination %s is outside toolchain %s", destination, identity)
}

func validateHistoryPublication(identities []string, history *preparedHistory) error {
	if history == nil || len(identities) == 0 {
		return nil
	}
	owner := history.entry.Toolchain
	parsedOwner, err := toolchain.ParseToolchainName(owner)
	if err != nil || parsedOwner.IsCustom() || parsedOwner.Channel == toolchain.UnknownChannel || parsedOwner.Version != "" || parsedOwner.Target != "" {
		return fmt.Errorf("history snapshot owner must be a tracking host")
	}
	for _, identity := range identities {
		if identity == owner {
			continue
		}
		name, err := toolchain.ParseToolchainName(identity)
		if err != nil || name.IsCustom() || name.Channel != parsedOwner.Channel || name.Version != "" || name.Host != "" || !strings.HasPrefix(name.Target, history.entry.HostTuple+"-") {
			return fmt.Errorf("history snapshot owner does not match the published group")
		}
	}
	return nil
}

func deduplicateSDK(prepared, identity string) error {
	record, err := readPreparedRecord(prepared)
	if err != nil {
		return err
	}
	if record.SHA256 == "" {
		return nil
	}
	installed, err := toolchain.ListInstalled()
	if err != nil {
		return err
	}
	for _, candidate := range installed {
		if candidate == identity {
			continue
		}
		dir, err := config.ToolchainDirFor(candidate)
		if err != nil {
			return err
		}
		other, err := toolchain.ReadInstallation(dir)
		if err != nil || other != record {
			continue
		}
		if err := fsops.HardlinkIdenticalTree(dir, prepared); err != nil {
			return fmt.Errorf("link SDK payload: %w", err)
		}
		break
	}
	return nil
}

func readPreparedRecord(dir string) (toolchain.Installation, error) {
	var record toolchain.Installation
	_, err := toml.DecodeFile(preparedRecordPath(dir), &record)
	return record, err
}

func preparedRecordPath(dir string) string {
	return filepath.Join(dir, ".cjv", "toolchain.toml")
}

func defaultToolchainExistsAt(root, name, host string) bool {
	parsed, err := toolchain.ParseToolchainName(name)
	if err != nil {
		return false
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		candidate, err := toolchain.ParseToolchainName(entry.Name())
		if err != nil || config.IsScratchName(entry.Name()) {
			continue
		}
		if candidate.String() == parsed.String() {
			info, err := os.Stat(filepath.Join(root, entry.Name()))
			return err == nil && info.IsDir()
		}
		if candidate.IsCustom() || parsed.IsCustom() || candidate.Target != parsed.Target {
			continue
		}
		if parsed.Channel == toolchain.UnknownChannel {
			if spec, ok := candidate.Channel.Spec(); !ok || !spec.AllowBareVersion {
				continue
			}
		} else if parsed.Channel != candidate.Channel {
			continue
		}
		if !toolchain.MatchesVersionSelector(parsed.Version, candidate.Version) {
			continue
		}
		record, err := toolchain.ReadInstallation(filepath.Join(root, entry.Name()))
		if err != nil {
			continue
		}
		wanted := parsed.Host
		if wanted == "" {
			wanted = host
		}
		actual := record.Tuple
		if actual == "" {
			actual = candidate.Host
		}
		if actual == "" {
			actual = host
		}
		if actual == wanted {
			return true
		}
	}
	return false
}

func validateInstallation(dir, tuple string) error {
	var err error
	if tuple == "" {
		_, err = sdktools.ResolveInstalledToolBinary(dir, "cjc")
	} else {
		_, err = sdktools.ResolveInstalledToolBinaryForTuple(dir, "cjc", tuple)
	}
	if err != nil {
		return fmt.Errorf("installation validation failed: %w", err)
	}
	return nil
}

func finalizeInstalledToolchain(ctx context.Context) error {
	return selfupdate.Ensure(ctx, selfupdate.Policy{})
}

func publishFirstDefault(ctx context.Context, d *Distribution, identity string, opts Options) error {
	root, err := config.ToolchainsDir()
	if err != nil {
		return err
	}
	changed, err := d.File.MutateContext(ctx, func(settings *config.Settings) (config.SettingsUpdate, error) {
		if settings.DefaultToolchain == "" || !defaultToolchainExistsAt(root, settings.DefaultToolchain, d.HostTuple) {
			return config.SettingsUpdate{DefaultToolchain: &identity}, nil
		}
		return config.SettingsUpdate{}, nil
	})
	if err != nil {
		return err
	}
	if changed && opts.ConfigurePath {
		selfupdate.ConfigurePath()
	}
	return nil
}
