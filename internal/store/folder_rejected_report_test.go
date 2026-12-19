package store

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFolderReportRejectedWaiter(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	versions := seedRenditionCatalogVersions(t, s)
	profile := catalogProcessingProfile(t, true)
	request := renditionJobTestRequest(versions[0], profile)
	grantRenditionJobConsent(t, s, request)
	_, waiter, err := s.EnqueueRenditionJob(t.Context(), request)
	require.NoError(t, err)
	_, err = s.db.ExecContext(t.Context(), `UPDATE rendition_job_waiters SET state='rejected',failure_code='consent' WHERE waiter_id=$1`, waiter.ID)
	require.NoError(t, err)
	report, err := s.FolderProcessingReport(t.Context(), profile.Fingerprint, []int64{s.RootID()}, []string{"application/pdf"}, []string{"optional"})
	require.NoError(t, err)
	require.Equal(t, 1, report.Rendition.Blocked)
	second := request
	second.CapturedArtifactPolicy = []byte(strings.Replace(string(request.CapturedArtifactPolicy), `"max_count":1,"min_count":0`, `"max_count":2,"min_count":0`, 1))
	_, newer, err := s.EnqueueRenditionJob(t.Context(), second)
	require.NoError(t, err)
	require.NotEqual(t, waiter.ID, newer.ID)
	_, err = s.db.ExecContext(t.Context(), `UPDATE rendition_job_waiters SET updated_at='2026-01-01T00:00:00.000000000Z' WHERE waiter_id=$1`, waiter.ID)
	require.NoError(t, err)
	_, err = s.db.ExecContext(t.Context(), `UPDATE rendition_job_waiters SET updated_at='2026-01-02T00:00:00.000000000Z' WHERE waiter_id=$1`, newer.ID)
	require.NoError(t, err)
	report, err = s.FolderProcessingReport(t.Context(), profile.Fingerprint, []int64{s.RootID()}, []string{"application/pdf"}, []string{"optional"})
	require.NoError(t, err)
	require.Equal(t, 0, report.Rendition.Blocked)
	require.Equal(t, 1, report.Rendition.Pending)
}
