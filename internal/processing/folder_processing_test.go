package processing

import (
	"bytes"
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"go.kenn.io/docbank/document/media/mediatest"
	"go.kenn.io/docbank/internal/config"
	"go.kenn.io/docbank/internal/store"
)

var scansFolder = []config.ProcessingFolderConfig{{Path: "/scans", Profile: "pdf"}}

// folderFile adds a distinct synthetic PDF the way an upload, CLI or API add does.
func folderFile(t *testing.T, fixture publicationFixture, directory, name string) store.Node {
	t.Helper()
	written, err := fixture.blobs.WriteDetailedContext(t.Context(), bytes.NewReader(append(bytes.Clone(mediatest.PDF()), "\n%"+name+"\n"...)))
	require.NoError(t, err)
	parent, err := fixture.catalog.MkdirAll(t.Context(), directory)
	require.NoError(t, err)
	node, err := fixture.catalog.CreateFile(t.Context(), parent.ID, name, written.Hash, written.Size, "application/pdf", processingBlobPhysical(t, written))
	require.NoError(t, err)
	return node
}

func folderTextFile(t *testing.T, fixture publicationFixture, directory, name string) store.Node {
	t.Helper()
	written, err := fixture.blobs.WriteDetailedContext(t.Context(), bytes.NewReader([]byte("synthetic text\n")))
	require.NoError(t, err)
	parent, err := fixture.catalog.MkdirAll(t.Context(), directory)
	require.NoError(t, err)
	node, err := fixture.catalog.CreateFile(t.Context(), parent.ID, name, written.Hash, written.Size, "text/plain", processingBlobPhysical(t, written))
	require.NoError(t, err)
	return node
}

func targetVersions(t *testing.T, lane *LocalTextSetup) []string {
	t.Helper()
	items, err := lane.targets(t.Context(), "", 100)
	require.NoError(t, err)
	ids := make([]string, len(items))
	for i, item := range items {
		ids[i] = item.ContentVersionID
	}
	return ids
}

func TestFolderProcessingCoversEveryImportMethod(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	renderer := newWorkerProvider(t)
	var embedded atomic.Int32
	embedder := localTextEmbeddingProvider{descriptor: embeddingWorkerDescriptor(t), embed: func(context.Context) error {
		embedded.Add(1)
		return nil
	}}
	fixture, local := newLocalTextBackfillFixture(t, renderer, embedder)
	service := local.Service
	require.Nil(t, service.FolderProcessing("pdf", []config.ProcessingFolderConfig{{Path: "/scans", Profile: "other"}}))
	lane := service.FolderProcessing("pdf", scansFolder)
	require.NotNil(t, lane)

	watched := importWatched(t, fixture, "inbox", "/scans", "watched.pdf", append(bytes.Clone(mediatest.PDF()), "\n%watched\n"...))
	uploaded := folderFile(t, fixture, "/scans/2026", "uploaded.pdf")
	outside := folderFile(t, fixture, "/other", "outside.pdf")
	pending, err := lane.Pending(ctx)
	require.NoError(t, err)
	require.True(t, pending, "an unprocessed folder file keeps the daemon awake")
	require.ElementsMatch(t, []string{watched.CurrentVersionID, uploaded.CurrentVersionID}, targetVersions(t, lane))

	items, err := lane.targets(ctx, "", 100)
	require.NoError(t, err)
	for _, item := range items {
		require.NoError(t, lane.process(ctx, item))
	}
	require.Equal(t, 2, renderer.calls, "Docling sees only the folder's files")
	require.Positive(t, embedded.Load())
	fingerprint := service.profiles["pdf"].record.Fingerprint
	for _, node := range []store.Node{watched, uploaded} {
		_, err := fixture.catalog.ActiveRendition(ctx, node.CurrentVersionID, fingerprint)
		require.NoError(t, err)
		jobs, err := fixture.catalog.EmbeddingJobsForVersionProfile(ctx, node.CurrentVersionID, fingerprint)
		require.NoError(t, err)
		require.Len(t, jobs, 1)
		require.Equal(t, "completed", jobs[0].State)
	}
	_, err = fixture.catalog.ActiveRendition(ctx, outside.CurrentVersionID, fingerprint)
	require.ErrorIs(t, err, store.ErrNotFound, "an unrelated folder stays untouched")
	jobs, err := fixture.catalog.EmbeddingJobsForVersionProfile(ctx, outside.CurrentVersionID, fingerprint)
	require.NoError(t, err)
	require.Empty(t, jobs)
	require.Empty(t, targetVersions(t, lane), "published work is settled")

	// A watch embedding grant is not build consent, and revocation stops the lane.
	waiting := folderFile(t, fixture, "/scans", "waiting.pdf")
	_, err = service.RevokeConsent(ctx)
	require.NoError(t, err)
	require.NoError(t, service.grantWatchEmbeddingConsent(ctx, service.profiles["pdf"], nil))
	require.Empty(t, targetVersions(t, lane))
	require.NoError(t, service.grantProfileConsent(ctx, service.profiles["pdf"], nil))
	require.Equal(t, []string{waiting.CurrentVersionID}, targetVersions(t, lane))

	// Moving changes the scope on the next page; published results stay put.
	waiting, err = fixture.catalog.NodeByID(ctx, waiting.ID)
	require.NoError(t, err)
	other, err := fixture.catalog.NodeByPath(ctx, "/other")
	require.NoError(t, err)
	_, _, err = fixture.catalog.Move(ctx, waiting.ID, other.ID, waiting.Name, waiting.Revision)
	require.NoError(t, err)
	scans, err := fixture.catalog.NodeByPath(ctx, "/scans")
	require.NoError(t, err)
	outside, err = fixture.catalog.NodeByID(ctx, outside.ID)
	require.NoError(t, err)
	_, _, err = fixture.catalog.Move(ctx, outside.ID, scans.ID, outside.Name, outside.Revision)
	require.NoError(t, err)
	require.Equal(t, []string{outside.CurrentVersionID}, targetVersions(t, lane))

	unresolved := service.FolderProcessing("pdf", []config.ProcessingFolderConfig{
		{Path: "/missing", Profile: "pdf"}, {Path: "/scans/outside.pdf", Profile: "pdf"},
	})
	require.Empty(t, targetVersions(t, unresolved), "missing and file paths select nothing")
}

func TestFolderProcessingRecoversEmbeddingOutageWithoutRerendering(t *testing.T) {
	t.Parallel()
	// Provider retry delays run on the bubble's clock.
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		renderer := newWorkerProvider(t)
		var ready atomic.Bool
		embedder := localTextEmbeddingProvider{descriptor: embeddingWorkerDescriptor(t), embed: func(context.Context) error {
			if !ready.Load() {
				return errors.New("synthetic embedding server unavailable")
			}
			return nil
		}}
		fixture, local := newLocalTextBackfillFixture(t, renderer, embedder)
		service := local.Service
		node := folderFile(t, fixture, "/scans", "outage.pdf")
		lane := service.FolderProcessing("pdf", scansFolder)
		items, err := lane.targets(ctx, "", 100)
		require.NoError(t, err)
		require.Len(t, items, 1)
		require.ErrorContains(t, lane.process(ctx, items[0]), string(store.EmbeddingFailureProviderUnavailable))
		require.Equal(t, 1, renderer.calls)
		profile := service.profiles["pdf"]
		before, err := fixture.catalog.ActiveRendition(ctx, node.CurrentVersionID, profile.record.Fingerprint)
		require.NoError(t, err, "the rendition publishes although embedding failed")
		outagePlan, err := service.PlanFolder(ctx, "/scans", "pdf")
		require.NoError(t, err)
		require.Equal(t, []FolderStage{
			{Name: "conversion", Completed: 1},
			{Name: "embedding", Blocked: 1},
		}, outagePlan.Stages)

		// After a restart the folder lane lists the item again and reuses the
		// saved Markdown rather than repeating OCR; the waiting embedding job
		// stays with the daemon's embedding worker.
		ready.Store(true)
		restarted := service.FolderProcessing("pdf", scansFolder)
		items, err = restarted.targets(ctx, "", 100)
		require.NoError(t, err)
		require.Len(t, items, 1)
		processErr := restarted.process(ctx, items[0])
		require.Equal(t, 1, renderer.calls, "recovery reuses the saved Markdown without repeating OCR")
		after, err := fixture.catalog.ActiveRendition(ctx, node.CurrentVersionID, profile.record.Fingerprint)
		require.NoError(t, err)
		require.Equal(t, before.Build.ID, after.Build.ID)
		require.ErrorContains(t, processErr, string(store.EmbeddingFailureProviderUnavailable))

		binding := profile.portable.Embeddings[0]
		worker, err := NewEmbeddingWorker(EmbeddingWorkerConfig{
			Catalog: fixture.catalog, Authority: fixture.catalog, Blobs: fixture.blobs,
			GenerationBlobs: fixture.blobs, Runtime: profile.embeddingRuntimes[binding.Name], Gate: service.gate,
			Owner: "restarted-embedding-worker", LeaseDuration: time.Minute, IdleDelay: time.Millisecond,
			RetryLimit: 3, RetryBaseDelay: time.Millisecond, MaxRetryDelay: time.Second,
			AttemptLifetime: time.Minute, MaxRows: 1000, MaxDimensions: 1024, MaxVectorBlobBytes: 1 << 20,
			Clock:                  func() time.Time { return time.Now().UTC().Add(time.Hour) },
			DescriptorFingerprints: []string{binding.Descriptor.Fingerprint},
		})
		require.NoError(t, err)
		_, err = worker.ScanOnce(ctx)
		require.NoError(t, err)
		require.Empty(t, targetVersions(t, restarted), "the recovered chunks settle the folder target")
	})
}

func TestPlanFolderReportsScopeConsentAndStages(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fixture, local := newLocalTextBackfillFixture(t, newWorkerProvider(t))
	folderFile(t, fixture, "/scans", "first.pdf")
	folderFile(t, fixture, "/scans/nested", "second.pdf")
	folderTextFile(t, fixture, "/scans", "unsupported.txt")
	folderFile(t, fixture, "/other", "outside.pdf")

	plan, err := local.Service.PlanFolder(ctx, "/scans", "pdf")
	require.NoError(t, err)
	require.Equal(t, "/scans", plan.Path)
	require.Equal(t, "pdf", plan.Profile)
	require.Equal(t, "active", plan.ConsentState)
	require.Zero(t, plan.PendingDocuments)
	require.Equal(t, 2, plan.UninspectedDocuments)
	require.Contains(t, plan.EligibleMediaTypes, "application/pdf")
	require.Len(t, plan.Flow, 2, "folder preview exposes conversion and rendition-chunk embedding")
	require.Equal(t, []FolderStage{
		{Name: "conversion"},
		{Name: "embedding"},
	}, plan.Stages)
	_, err = local.Service.RevokeConsent(ctx)
	require.NoError(t, err)
	blocked, err := local.Service.PlanFolder(ctx, "/scans", "pdf")
	require.NoError(t, err)
	require.Equal(t, "revoked", blocked.ConsentState)
	require.Equal(t, []FolderStage{
		{Name: "conversion"},
		{Name: "embedding"},
	}, blocked.Stages)
}

func TestPlanFolderExcludesSuppressedEmbeddingVersion(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fixture, local := newLocalTextBackfillFixture(t, newWorkerProvider(t))
	node := folderFile(t, fixture, "/scans", "purged.pdf")
	lane := local.Service.FolderProcessing("pdf", scansFolder)
	items, err := lane.targets(ctx, "", 100)
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.NoError(t, lane.process(ctx, items[0]))
	_, err = fixture.catalog.PurgeDerivatives(ctx, store.PurgeRequest{ContentVersionIDs: []string{node.CurrentVersionID}})
	require.NoError(t, err)

	plan, err := local.Service.PlanFolder(ctx, "/scans", "pdf")
	require.NoError(t, err)
	require.Zero(t, plan.PendingDocuments)
	require.Zero(t, plan.UninspectedDocuments)
	require.Equal(t, []FolderStage{{Name: "conversion"}, {Name: "embedding"}}, plan.Stages)
}

func TestFolderReportUninspectedAfterWorkerSkipAndRestart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fixture, local := newLocalTextBackfillFixture(t, newWorkerProvider(t))
	folderFile(t, fixture, "/scans", "good.pdf")
	written, err := fixture.blobs.WriteDetailedContext(ctx, bytes.NewReader([]byte("not a PDF")))
	require.NoError(t, err)
	parent, err := fixture.catalog.MkdirAll(ctx, "/scans")
	require.NoError(t, err)
	bad, err := fixture.catalog.CreateFile(ctx, parent.ID, "bad.pdf", written.Hash, written.Size, "application/pdf", processingBlobPhysical(t, written))
	require.NoError(t, err)
	lane := local.Service.FolderProcessing("pdf", scansFolder)
	items, err := lane.targets(ctx, "", 100)
	require.NoError(t, err)
	found := false
	for _, item := range items {
		if item.ContentVersionID == bad.CurrentVersionID {
			found = true
			require.NoError(t, lane.process(ctx, item))
		}
	}
	require.True(t, found, "malformed file must reach the skip path")
	source := local.Service.profiles["pdf"]
	restarted, err := NewService(ctx, ServiceConfig{Catalog: fixture.catalog, Blobs: fixture.blobs, Gate: newWorkerTestGate(), SpoolDirectory: t.TempDir(), Principal: local.Service.principal, Scope: local.Service.scope, Profiles: map[string]ProfileConfig{"pdf": {Profile: source.portable, RenditionProvider: source.provider, EmbeddingProviders: source.embedders, Tokenizers: source.tokenizers}}})
	require.NoError(t, err)
	t.Cleanup(restarted.Stop)
	for _, service := range []*Service{local.Service, restarted} {
		plan, err := service.PlanFolder(ctx, "/scans", "pdf")
		require.NoError(t, err)
		require.Equal(t, 2, plan.UninspectedDocuments)
		require.Zero(t, plan.PendingDocuments)
		require.Zero(t, plan.Stages[0].Pending)
	}
}
