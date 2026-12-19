package testutil

import (
	"sync"
	"testing"

	"github.com/Zxilly/cjv/internal/dist"
	"github.com/Zxilly/cjv/internal/progress"
	"github.com/Zxilly/cjv/internal/toolchain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProgressRecorderConcurrentReportAndMockServerChannels(t *testing.T) {
	rec := &ProgressRecorder{}
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec.Report(progress.Event{Kind: progress.DownloadAdvanced})
		}()
	}
	wg.Wait()
	assert.Len(t, rec.Kinds, 16)

	for _, tc := range []struct {
		ch  toolchain.Channel
		ver string
	}{
		{toolchain.LTS, "1.0.5"},
		{toolchain.STS, "1.1.0"},
		{toolchain.Nightly, "1.2.0-alpha.20260822010101"},
		{toolchain.CJCJ, "0.0.2"},
	} {
		srv := MockServerWithTargetSDKs(t, tc.ch, tc.ver, "ohos")
		m, err := dist.FetchManifest(t.Context(), srv.URL+"/sdk-versions.json")
		require.NoError(t, err)
		latest, err := m.GetLatestVersion(tc.ch)
		require.NoError(t, err)
		assert.Equal(t, tc.ver, latest)
	}
}
