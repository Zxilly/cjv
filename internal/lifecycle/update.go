package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"

	"github.com/Zxilly/cjv/internal/config"
	"github.com/Zxilly/cjv/internal/dist"
	"github.com/Zxilly/cjv/internal/fsops"
	"github.com/Zxilly/cjv/internal/i18n"
	sdktarget "github.com/Zxilly/cjv/internal/target"
	"github.com/Zxilly/cjv/internal/toolchain"
)

// UpdateStatus tells how one installed toolchain fared in an update.
type UpdateStatus int

const (
	UpdateSkipped UpdateStatus = iota
	UpdateUpToDate
	UpdateApplied
	UpdatePinned
	UpdateFailed
)

// UpdateOutcome is the result for one installed toolchain.
type UpdateOutcome struct {
	Name        string
	Replacement string
	Status      UpdateStatus
	Err         error
}

// UpdateReport aggregates UpdateAll over every installed toolchain.
type UpdateReport struct {
	NoneInstalled bool
	Outcomes      []UpdateOutcome
}

// UpdateInstalled brings one installed toolchain to its channel head.
func UpdateInstalled(ctx context.Context, name toolchain.ToolchainName, opts Options) (UpdateOutcome, error) {
	if name.IsCustom() {
		return UpdateOutcome{}, errors.New(i18n.T("UpdateCustomToolchain", i18n.MsgData{"Name": name.String()}))
	}
	if name.Version != "" {
		if err := Install(ctx, InstallRequest{Toolchain: name.String()}, opts); err != nil {
			return UpdateOutcome{}, err
		}
		return UpdateOutcome{Name: name.String(), Status: UpdatePinned}, nil
	}
	d, err := openInstallationDistribution(ctx, opts)
	if err != nil {
		return UpdateOutcome{}, err
	}
	return updateTrackingToolchain(ctx, d, name, false, opts)
}

// UpdateAll updates recorded tracking identities, retaining explicit versions
// and skipping custom/linked SDKs.
func UpdateAll(ctx context.Context, opts Options) (_ UpdateReport, updateErr error) {
	defer func() {
		if updateErr != nil {
			return
		}
		if n, purgeErr := purgeDownloadsDirContext(ctx); purgeErr != nil {
			slog.Warn("failed to purge downloads dir", "removed", n, "error", purgeErr)
		} else if n > 0 {
			slog.Debug("purged downloads dir", "removed", n)
		}
	}()

	d, err := openInstallationDistribution(ctx, opts)
	if err != nil {
		return UpdateReport{}, err
	}
	if len(d.names) == 0 {
		return UpdateReport{NoneInstalled: true}, nil
	}

	installed := d.names
	var report UpdateReport
	var errs []error
	grouped := groupedTrackingTargets(installed, d.installed, d.HostTuple)
	for _, identity := range installed {
		parsed, err := toolchain.ParseToolchainName(identity)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if parsed.IsCustom() || parsed.Channel == toolchain.UnknownChannel {
			report.Outcomes = append(report.Outcomes, UpdateOutcome{Name: identity, Status: UpdateSkipped})
			continue
		}
		if parsed.Version != "" {
			report.Outcomes = append(report.Outcomes, UpdateOutcome{Name: identity, Status: UpdatePinned})
			continue
		}
		if parsed.Target != "" {
			if _, err := sdktarget.ParseTuple(parsed.Target); err != nil {
				errs = append(errs, err)
				continue
			}
			if grouped[identity] {
				continue
			}
		}
		outcome, err := updateTrackingToolchain(ctx, d, parsed, true, opts)
		report.Outcomes = append(report.Outcomes, outcome)
		if err != nil {
			errs = append(errs, err)
		}
	}
	return report, errors.Join(errs...)
}

func updateTrackingToolchain(ctx context.Context, d *installationDistribution, identity toolchain.ToolchainName, requireInstalled bool, opts Options) (UpdateOutcome, error) {
	outcome := UpdateOutcome{Name: identity.String(), Status: UpdateUpToDate}
	failed := func(err error) (UpdateOutcome, error) {
		outcome.Status, outcome.Err = UpdateFailed, err
		return outcome, err
	}
	selector := identity
	if identity.Target != "" {
		var err error
		selector, opts, err = selectTargetHost(ctx, selector, opts)
		if err != nil {
			return failed(err)
		}
	}
	resolved, err := d.Resolve(ctx, selector, identity.Target)
	if err != nil {
		return failed(err)
	}
	outcome.Replacement = resolved.Name
	var dir string
	if requireInstalled {
		dir, err = toolchain.FindInstalled(identity)
		if err != nil {
			return failed(err)
		}
	}
	updated, err := installGroup(ctx, d, identity, resolved, InstallRequest{Toolchain: identity.String()}, opts)
	if err != nil {
		return failed(err)
	}
	if updated {
		outcome.Status = UpdateApplied
	}
	if dir == "" {
		dir, err = toolchain.FindInstalled(identity)
		if err != nil {
			return failed(err)
		}
	}
	record, err := toolchain.ReadInstallation(dir)
	if err != nil {
		return failed(err)
	}
	outcome.Replacement = record.Release
	return outcome, nil
}

// PlannedMember is the effect of an update on one independently installed SDK.
type PlannedMember struct {
	Name       string   `json:"name"`
	Current    string   `json:"current,omitempty"`
	Selected   string   `json:"selected,omitempty"`
	Components []string `json:"components,omitempty"`
	Removed    bool     `json:"removed,omitempty"`
}

// UpdatePlan separates the newest published release from the complete release
// group that can actually be applied.
type UpdatePlan struct {
	Name            string          `json:"name"`
	Current         string          `json:"current,omitempty"`
	Latest          string          `json:"latest,omitempty"`
	Selected        string          `json:"selected,omitempty"`
	Status          string          `json:"status"`
	UpdateAvailable bool            `json:"update_available"`
	Blockers        []string        `json:"blockers,omitempty"`
	Members         []PlannedMember `json:"members,omitempty"`
	Error           string          `json:"error,omitempty"`
}

type UpdatePlanReport struct {
	SchemaVersion int          `json:"schema_version"`
	Toolchains    []UpdatePlan `json:"toolchains"`
	NoneInstalled bool         `json:"none_installed,omitempty"`
}

// PlanUpdate inspects the compatibility selection used by UpdateInstalled
// without modifying local state.
func PlanUpdate(ctx context.Context, name toolchain.ToolchainName, opts Options) (UpdatePlan, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx = dist.WithCacheReadOnly(ctx)
	d, err := OpenDistribution(opts)
	if err != nil {
		return UpdatePlan{Name: name.String(), Error: err.Error()}, err
	}
	return planUpdate(ctx, d, name, opts)
}

// PlanUpdates lists each installed tracking host with its targets as one group.
func PlanUpdates(ctx context.Context, inputs []string, opts Options) (UpdatePlanReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx = dist.WithCacheReadOnly(ctx)
	d, err := OpenDistribution(opts)
	if err != nil {
		return UpdatePlanReport{}, err
	}
	report := UpdatePlanReport{SchemaVersion: 1, Toolchains: []UpdatePlan{}}
	all := len(inputs) == 0
	if all {
		inputs, err = toolchain.ListInstalled()
		if err != nil {
			return report, err
		}
		report.NoneInstalled = len(inputs) == 0
	}
	grouped := make(map[string]bool)
	if all {
		records := make(map[string]toolchain.Installation)
		for _, input := range inputs {
			name, err := toolchain.ParseToolchainName(input)
			if err != nil || name.IsCustom() || name.Version != "" || name.Target != "" {
				continue
			}
			member, err := snapshotGroupMember(input)
			if err == nil && member.installed.record != nil {
				records[input] = *member.installed.record
			}
		}
		grouped = groupedTrackingTargets(inputs, records, d.HostTuple)
	}
	var errs []error
	for _, input := range inputs {
		if grouped[input] {
			continue
		}
		name, err := toolchain.ParseToolchainName(input)
		plan := UpdatePlan{Name: input}
		if err == nil {
			plan, err = planUpdate(ctx, d, name, opts)
		}
		if err != nil {
			plan.Status, plan.Error = "error", err.Error()
			errs = append(errs, fmt.Errorf("%s: %w", input, err))
		}
		report.Toolchains = append(report.Toolchains, plan)
	}
	return report, errors.Join(errs...)
}

func planUpdate(ctx context.Context, d *Distribution, name toolchain.ToolchainName, opts Options) (UpdatePlan, error) {
	plan := UpdatePlan{Name: name.String()}
	if err := ctx.Err(); err != nil {
		return plan, err
	}
	if name.IsCustom() {
		plan.Status = "skipped"
		return plan, nil
	}
	if name.Version != "" && !toolchain.IsVersionSelector(name.Version) {
		if dir, err := toolchain.FindInstalled(name); err == nil {
			record, err := toolchain.ReadInstallation(dir)
			if err != nil {
				return plan, err
			}
			plan.Name, plan.Current, plan.Selected, plan.Status = filepath.Base(dir), record.Release, record.Release, "pinned"
			return plan, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return plan, err
		}
	}
	selector := name
	if name.Target != "" && name.Version == "" {
		host, err := targetHostIdentity(name)
		if err != nil {
			return plan, err
		}
		member, err := snapshotGroupMember(host.String())
		if err != nil {
			return plan, err
		}
		if member.installed.record != nil {
			selector, err = selectTargetRelease(selector, host, *member.installed.record)
			if err != nil {
				return plan, err
			}
		}
	}
	resolved, err := d.Resolve(ctx, selector, name.Target)
	if err != nil {
		return plan, err
	}
	plan.Latest = resolved.Name
	identity := selectedIdentity(resolved, name.Version == "")
	plan.Name = identity
	host, err := snapshotGroupMember(identity)
	if err != nil {
		return plan, err
	}
	host.release = resolved
	if host.installed.record != nil {
		plan.Current = host.installed.record.Release
	}
	members := []*groupMember{host}
	targets, err := trackedGroupTargets(name.Channel, resolved.Tuple, name.Version == "" && name.Target == "")
	if err != nil {
		return plan, err
	}
	for _, target := range targets {
		member, err := snapshotGroupMember(target)
		if err != nil {
			return plan, err
		}
		members = append(members, member)
	}
	if err := resolveGroupPlan(ctx, d, name, members, opts, &plan.Blockers); err != nil {
		if !isUnavailable(err) {
			return plan, err
		}
		if !slices.Contains(plan.Blockers, err.Error()) {
			plan.Blockers = append(plan.Blockers, err.Error())
		}
		plan.Status, plan.Selected = "blocked", plan.Current
		return plan, nil
	}
	plan.Selected = members[0].release.Name
	for _, member := range members {
		entry := PlannedMember{
			Name:     member.identity,
			Selected: member.release.Name,
			Removed:  member.drop,
		}
		if member.installed.record != nil {
			entry.Current = member.installed.record.Release
		}
		for _, intent := range member.intents {
			entry.Components = append(entry.Components, string(intent.Name))
		}
		plan.Members = append(plan.Members, entry)
		if member.drop || !member.canReuseSDK() || member.componentsChanged() {
			plan.UpdateAvailable = true
		}
	}
	plan.Status = "up-to-date"
	if plan.UpdateAvailable {
		plan.Status = "update"
		if plan.Current == "" {
			plan.Status = "install"
		}
	} else if len(plan.Blockers) > 0 {
		plan.Status = "blocked"
	}
	return plan, nil
}

func purgeDownloadsDirContext(ctx context.Context) (int, error) {
	dir, err := config.DownloadsDir()
	if err != nil {
		return 0, err
	}
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return 0, nil
	} else if err != nil {
		return 0, err
	}
	preparation, err := dist.BeginPreparation(ctx, dir)
	if err != nil {
		return 0, err
	}
	defer preparation.Close() //nolint:errcheck

	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, fmt.Errorf("read downloads dir %s: %w", dir, err)
	}
	removed := 0
	var errs []error
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		if err := fsops.RemoveAllRetry(path); err != nil {
			errs = append(errs, fmt.Errorf("remove %s: %w", path, err))
			continue
		}
		removed++
	}
	return removed, errors.Join(errs...)
}
