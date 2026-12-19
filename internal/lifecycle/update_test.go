package lifecycle

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Zxilly/cjv/internal/config/configtest"
	sdktarget "github.com/Zxilly/cjv/internal/target"
	"github.com/Zxilly/cjv/internal/testutil"
	"github.com/Zxilly/cjv/internal/toolchain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func parseTC(t *testing.T, input string) toolchain.ToolchainName {
	t.Helper()
	name, err := toolchain.ParseToolchainName(input)
	require.NoError(t, err)
	return name
}

func TestUpdateAll_NoToolchains(t *testing.T) {
	setupHome(t)
	report, err := UpdateAll(t.Context(), Options{})
	require.NoError(t, err)
	assert.True(t, report.NoneInstalled)
	assert.Empty(t, report.Outcomes)
}

func TestUpdateAll_SkipsCustomPinsVersionsAndUpgradesTracking(t *testing.T) {
	home := setupHome(t)
	dyn := newDynamicReleaseServer(t)
	dyn.selectRelease(t, "1.0.0")

	require.NoError(t, Install(t.Context(), InstallRequest{Toolchain: "sts"}, Options{}))
	require.NoError(t, Install(t.Context(), InstallRequest{Toolchain: "sts-1.0.0"}, Options{}))
	require.NoError(t, os.MkdirAll(filepath.Join(home, "toolchains", "local-sdk"), 0o755))

	// Place a read-only leftover file in downloads/ to verify UpdateAll purges it on success.
	leftover := filepath.Join(home, "downloads", "stale-dir", "readonly.txt")
	require.NoError(t, os.MkdirAll(filepath.Dir(leftover), 0o755))
	require.NoError(t, os.WriteFile(leftover, []byte("stale"), 0o444))
	require.NoError(t, os.Chmod(filepath.Dir(leftover), 0o555))

	// Also simulate an orphaned .old backup for sts before upgrading to 2.0.0.
	stsDir := filepath.Join(home, "toolchains", "sts")
	require.NoError(t, os.Rename(stsDir, stsDir+".old"))

	dyn.selectRelease(t, "2.0.0")
	report, err := UpdateAll(t.Context(), Options{})
	require.NoError(t, err)
	assert.False(t, report.NoneInstalled)
	assert.ElementsMatch(t, []UpdateOutcome{
		{Name: "local-sdk", Status: UpdateSkipped},
		{Name: "sts-1.0.0", Status: UpdatePinned},
		{Name: "sts", Replacement: "sts-2.0.0", Status: UpdateApplied},
	}, report.Outcomes)
	assert.Equal(t, "sts-2.0.0", readReleaseRecord(t, home, "sts").Release)
	assert.NoDirExists(t, stsDir+".old")
	assert.NoDirExists(t, filepath.Dir(leftover), "UpdateAll must purge downloads/ including read-only dirs")
}

func TestUpdateAll_ContinuesAfterFailure(t *testing.T) {
	home := setupManifestHome(t, testutil.MockDistServer(t).URL+"/sdk-versions.json")
	for _, name := range []string{"lts-1.0.0", "nightly-1.0.0-alpha.20260101000000"} {
		require.NoError(t, os.MkdirAll(filepath.Join(home, "toolchains", name), 0o755))
	}

	report, err := UpdateAll(t.Context(), Options{})
	require.Error(t, err)
	var appliedNames []string
	var failedNames []string
	for _, o := range report.Outcomes {
		switch o.Status {
		case UpdateApplied:
			appliedNames = append(appliedNames, o.Name)
		case UpdateFailed:
			failedNames = append(failedNames, o.Name)
		}
	}
	assert.Equal(t, []string{"lts"}, appliedNames)
	assert.Equal(t, []string{"nightly"}, failedNames)
}

func TestPlanUpdates_ReadOnlyAndMatchesGroupApplication(t *testing.T) {
	t.Run("absent home stays untouched", func(t *testing.T) {
		home := filepath.Join(t.TempDir(), "not-created")
		configtest.Isolate(t, home)
		report, err := PlanUpdates(t.Context(), nil, Options{})
		require.NoError(t, err)
		require.True(t, report.NoneInstalled)
		require.NoDirExists(t, home)
	})

	t.Run("group blocking and legacy empty tuple", func(t *testing.T) {
		home := setupHome(t)
		dyn := newDynamicReleaseServer(t)
		dyn.selectRelease(t, "1.0.0", "ohos")
		require.NoError(t, Install(t.Context(), InstallRequest{Toolchain: "sts", Targets: []string{"ohos"}}, Options{}))

		// Clear Tuple on host record to verify legacy host grouping
		hostDir := filepath.Join(home, "toolchains", "sts")
		rec, err := toolchain.ReadInstallation(hostDir)
		require.NoError(t, err)
		rec.Tuple = ""
		require.NoError(t, toolchain.WriteInstallation(hostDir, rec))

		// Publish 2.0.0 WITHOUT ohos: plan must report blocked and leave disk untouched
		dyn.selectRelease(t, "2.0.0")
		before, err := historyTreeDigest(t.Context(), home)
		require.NoError(t, err)

		plan, err := PlanUpdates(t.Context(), nil, Options{})
		require.NoError(t, err)
		require.Len(t, plan.Toolchains, 1)
		assert.Equal(t, "blocked", plan.Toolchains[0].Status)
		assert.Equal(t, "sts-1.0.0", plan.Toolchains[0].Selected)
		assert.Equal(t, "sts-2.0.0", plan.Toolchains[0].Latest)
		assert.False(t, plan.Toolchains[0].UpdateAvailable)

		after, err := historyTreeDigest(t.Context(), home)
		require.NoError(t, err)
		assert.Equal(t, before, after)

		// Publish 2.0.0 WITH ohos: plan and UpdateAll upgrade both in one group
		dyn.selectRelease(t, "2.0.0", "ohos")
		plan, err = PlanUpdates(t.Context(), nil, Options{})
		require.NoError(t, err)
		require.Len(t, plan.Toolchains, 1)
		assert.True(t, plan.Toolchains[0].UpdateAvailable)
		assert.Len(t, plan.Toolchains[0].Members, 2)

		report, err := UpdateAll(t.Context(), Options{})
		require.NoError(t, err)
		require.Len(t, report.Outcomes, 1)
		assert.Equal(t, UpdateApplied, report.Outcomes[0].Status)

		ohosTuple, err := sdktarget.CurrentTargetTuple("", "ohos")
		require.NoError(t, err)
		assert.Equal(t, "sts-2.0.0", readReleaseRecord(t, home, "sts").Release)
		assert.Equal(t, "sts-2.0.0-"+ohosTuple, readReleaseRecord(t, home, "sts-"+ohosTuple).Release)
	})
}
