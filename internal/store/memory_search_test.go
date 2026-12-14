package store

import (
	"path"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

func recordMemoryText(t *testing.T, s *Store, o MemoryObservation, text string, version int64) {
	t.Helper()
	require.NoError(t, s.RecordExtraction(t.Context(), ExtractionResult{
		BlobHash: o.SHA256, Extractor: "plain-text", ExtractorVersion: version, Status: ExtractionOK, Text: text,
	}))
}

func checkMemoryScopedPage(t *testing.T, s *Store) {
	t.Helper()
	ctx := t.Context()
	scope, a := seedMemory(t, s, "z.md", "restore")
	_, foreign := seedMemoryFor(t, s, "lab", "a.md", "restore restore foreign")
	_, twin := seedMemoryFor(t, s, "copy", "z.md", "restore")
	require.Equal(t, a.SHA256, twin.SHA256)
	require.NotEqual(t, a.ContentVersionID, twin.ContentVersionID)
	recordMemoryText(t, s, foreign, "restore restore foreign", 2)
	recordMemoryText(t, s, a, "restore", 2)
	q := MemoryQuery{Text: "restore", Limit: 1}
	page, err := s.MemoryPage(ctx, scope, q)
	require.NoError(t, err)
	require.NotEmpty(t, page.Epoch)
	require.False(t, page.CompleteAsOf.IsZero())
	require.Equal(t, 1, page.Total)
	require.False(t, page.More)
	require.Len(t, page.Items, 1)
	require.Equal(t, a, page.Items[0].MemoryObservation)
	require.Equal(t, "restore", page.Items[0].Snippet)

	hidden := func() {
		t.Helper()
		for _, text := range []string{"", q.Text} {
			got, err := s.MemoryPage(ctx, scope, MemoryQuery{Text: text, Limit: 1})
			require.NoError(t, err)
			require.Zero(t, got.Total)
			require.False(t, got.More)
			require.Empty(t, got.Items)
		}
	}
	b, _, err := s.ReplaceContent(ctx, a.NodeID, UnconditionalRev, fakeHash("c3"), 1, "text/plain")
	require.NoError(t, err)
	hidden()
	again, _, err := s.ReplaceContent(ctx, a.NodeID, b.Revision, a.SHA256, a.Size, "text/plain")
	require.NoError(t, err)
	require.NotEqual(t, a.ContentVersionID, again.CurrentVersionID)
	hidden()
	_, err = s.PruneContentVersions(ctx, a.NodeID, again.Revision, VersionPruneSelector{VersionIDs: []string{a.ContentVersionID}}, true)
	require.NoError(t, err)
	hidden()
}

// Additional files are automatic observations. They have no checkpoint
// receipt and must still be discoverable under the same policy.
func memoryPageIngest(t *testing.T, s *Store, scope MemoryScope) func(string, string) MemoryObservation {
	t.Helper()
	ctx := t.Context()
	run, err := s.BeginIngest(ctx, "watch", scope.WatchName)
	require.NoError(t, err)
	return func(ref, body string) MemoryObservation {
		t.Helper()
		folder, err := s.MkdirAll(ctx, path.Join("/", scope.WatchName, path.Dir(ref)))
		require.NoError(t, err)
		capture := MemoryCapture{CollectionID: scope.CollectionID, Generation: scope.Generation,
			IdentityDigest: testSHA256([]byte(ref)), ObservedAt: time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)}
		_, o, err := s.IngestMemoryFileExactTagged(ctx, run, folder.ID, path.Base(ref), testSHA256([]byte(body)),
			int64(len(body)), "text/markdown", ref, "", nil, capture)
		require.NoError(t, err)
		return o
	}
}

func checkMemoryPageOrder(t *testing.T, s *Store) {
	t.Helper()
	s.SetMaxSearchSourceFenceIDsForTest(2)
	ctx := t.Context()
	body := "recovery " + strings.Repeat("界", 400)
	scope, last := seedMemory(t, s, "é.md", body)
	add := memoryPageIngest(t, s, scope)
	first := add("Z.md", body)
	denied := add("A.md", "recovery recovery private")
	trashed := add("B.md", body)
	pending := add("recovery.md", "waiting")
	empty := add("empty.md", "")
	scope.Eligible = func(ref string) bool { return ref != denied.Path }
	recordMemoryText(t, s, denied, "recovery recovery private", 1)
	recordMemoryText(t, s, empty, "", 1)
	_, _, err := s.Trash(ctx, trashed.NodeID, UnconditionalRev)
	require.NoError(t, err)

	q := MemoryQuery{Text: "recovery", Limit: 1}
	page, err := s.MemoryPage(ctx, scope, q)
	require.NoError(t, err)
	require.Empty(t, page.Items) // Even a matching filename has no searchable text yet.
	require.Zero(t, page.Total)
	recordMemoryText(t, s, first, body, 1)

	// Losing eligibility for just one version must not be repaired by a
	// same-blob match. Rebuilding the text catalog restores both versions.
	_, err = s.db.ExecContext(ctx, "DELETE FROM text_searchable_versions WHERE version_id=$1", first.ContentVersionID)
	require.NoError(t, err)
	page, err = s.MemoryPage(ctx, scope, q)
	require.NoError(t, err)
	require.Equal(t, 1, page.Total)
	require.Len(t, page.Items, 1)
	require.Equal(t, last, page.Items[0].MemoryObservation)
	require.NoError(t, s.SeedTextExtractionQueue(ctx, "plain-text", 1))

	checkMemoryFolderPages(t, s)
	for _, migrate := range []bool{false, true} {
		if migrate {
			_, err = s.MigrateLegacyPlainText(ctx)
			require.NoError(t, err)
		}
		list, err := s.MemoryPage(ctx, scope, MemoryQuery{})
		require.NoError(t, err)
		require.Equal(t, 4, list.Total)
		require.Equal(t, []MemoryHit{
			{MemoryObservation: first, Readiness: "ready"},
			{MemoryObservation: empty, Readiness: "not_indexed"},
			{MemoryObservation: pending, Readiness: "pending"},
			{MemoryObservation: last, Readiness: "ready"},
		}, list.Items)
		both, err := s.MemoryPage(ctx, scope, MemoryQuery{Text: q.Text, Limit: 2})
		require.NoError(t, err)
		require.Len(t, both.Items, 2)
		require.False(t, both.More)
		for i, want := range []MemoryObservation{first, last} {
			require.Equal(t, want, both.Items[i].MemoryObservation)
			require.Contains(t, both.Items[i].Snippet, "recovery")
		}
		next := q
		for i, want := range []MemoryObservation{first, last} {
			page, err := s.MemoryPage(ctx, scope, next)
			require.NoError(t, err)
			require.Equal(t, 2, page.Total)
			require.Equal(t, i == 0, page.More)
			require.Len(t, page.Items, 1)
			require.Equal(t, want, page.Items[0].MemoryObservation)
			require.Equal(t, "ready", page.Items[0].Readiness)
			require.Contains(t, page.Items[0].Snippet, "recovery")
			require.LessOrEqual(t, utf8.RuneCountInString(page.Items[0].Snippet), 240)
			require.NotContains(t, page.Items[0].Snippet, "private")
			require.Equal(t, list.Epoch, page.Epoch)
			require.Equal(t, list.CompleteAsOf, page.CompleteAsOf)
			next.AfterPath, next.AfterLineage = want.Path, want.LineageID
		}
		end, err := s.MemoryPage(ctx, scope, next)
		require.NoError(t, err)
		require.Empty(t, end.Items)
		require.False(t, end.More)
		require.Equal(t, 2, end.Total)
	}
}

func checkMemoryFolderPages(t *testing.T, s *Store) {
	t.Helper()
	ctx := t.Context()
	scope, _ := seedMemoryFor(t, s, "manual", "index.md", "index")
	scope.Eligible = func(ref string) bool { return !strings.HasPrefix(ref, "ops/private/") }
	add := memoryPageIngest(t, s, scope)
	last := add("ops/sub/z.md", "restore")
	add("ops/b.md", "unrelated")
	first := add("ops/a.md", "restore")
	unicode := add("cafe\u0301+%_/a.md", "restore")
	recordMemoryText(t, s, first, "restore", 1)

	const strong = "restore restore restore"
	other, _ := seedMemoryFor(t, s, "lab", "index.md", "index")
	memoryPageIngest(t, s, other)("ops/foreign.md", strong)
	add("ops/private/secret.md", strong)
	add("Ops/mixed.md", strong)
	sibling := add("ops-old/b.md", strong)
	recordMemoryText(t, s, sibling, strong, 1)

	q := MemoryQuery{Text: "restore", Folder: "ops", Limit: 1}
	for i, want := range []MemoryObservation{first, last} {
		page, err := s.MemoryPage(ctx, scope, q)
		require.NoError(t, err)
		require.Equal(t, 2, page.Total)
		require.Equal(t, i == 0, page.More)
		require.Equal(t, []MemoryHit{{MemoryObservation: want, Readiness: "ready", Snippet: "restore"}}, page.Items)
		q.AfterPath, q.AfterLineage = want.Path, want.LineageID
	}
	page, err := s.MemoryPage(ctx, scope, MemoryQuery{Text: "restore", Folder: "cafe\u0301+%_"})
	require.NoError(t, err)
	require.Equal(t, []MemoryHit{{MemoryObservation: unicode, Readiness: "ready", Snippet: "restore"}}, page.Items)
	for _, folder := range []string{"café+%_", "ops/private"} {
		page, err := s.MemoryPage(ctx, scope, MemoryQuery{Text: "restore", Folder: folder})
		require.NoError(t, err)
		require.Zero(t, page.Total)
		require.Empty(t, page.Items)
	}
}

func checkMemoryPagePublication(t *testing.T, s *Store) {
	t.Helper()
	ctx := t.Context()
	body := string(catalogBlobContents[catalogSourceHash])
	scope, a := seedMemory(t, s, "a.md", body)
	other := memoryPageIngest(t, s, scope)("b.md", body)
	scope.Eligible = func(string) bool { return true }
	require.Equal(t, a.SHA256, other.SHA256)
	recordMemoryText(t, s, a, "obsolete", 1)
	seedRenditionCatalogArtifactBlobs(t, s)
	profile := catalogProcessingProfile(t, false)
	active := lexicalSearchBuild(s, profile, catalogBuildID, "restore synthetic")
	active.PartialSuccess = true
	segment := active.LexicalSegments[0]
	segment.ID, segment.Order = "lexical_segment_"+fakeHash("44"), 1
	active.LexicalSegments = append(active.LexicalSegments, segment)
	require.NoError(t, s.StageRenditionBuild(ctx, active))
	require.NoError(t, s.StageRenditionBuild(ctx, lexicalSearchBuild(s, profile, fakeHash("92"), "inactive")))
	require.NoError(t, publishAttachmentForTest(t, s, RenditionAttachmentRecord{
		ID: catalogAttachmentFirst, VaultID: s.VaultID(), ContentVersionID: a.ContentVersionID,
		BuildID: active.ID, Profile: profile, AttachedAt: "2026-08-22T10:00:00.000000000Z",
	}))

	for _, text := range []string{"inactive", "obsolete"} {
		got, err := s.MemoryPage(ctx, scope, MemoryQuery{Text: text})
		require.NoError(t, err)
		require.Zero(t, got.Total)
		require.Empty(t, got.Items)
	}
	page, err := s.MemoryPage(ctx, scope, MemoryQuery{Text: "restore", Limit: 1})
	require.NoError(t, err)
	require.Equal(t, 1, page.Total)
	require.False(t, page.More)
	require.Equal(t, []MemoryHit{{MemoryObservation: a, Readiness: "partial", Snippet: "restore synthetic"}}, page.Items)
}

func checkMemoryPageHealth(t *testing.T, s *Store) {
	t.Helper()
	ctx := t.Context()
	scope, a := seedMemory(t, s, "a.md", "restore")
	recordMemoryText(t, s, a, "restore", 1)
	q := MemoryQuery{Text: "restore"}
	denied := scope
	denied.Eligible = nil
	got, err := s.MemoryPage(ctx, denied, q)
	require.ErrorIs(t, err, ErrNotFound)
	require.Zero(t, got)
	denied.Eligible = func(string) bool { return false }
	got, err = s.MemoryPage(ctx, denied, q)
	require.NoError(t, err)
	require.Empty(t, got.Items)
	require.Zero(t, got.Total)

	s.SetMemoryHealth(scope.MemoryCollection, false)
	got, err = s.MemoryPage(ctx, scope, q)
	require.ErrorIs(t, err, ErrMemoryUnknown)
	require.Zero(t, got)
	s.PublishMemoryScan(scope.MemoryCollection, a.ObservedAt)
	known, err := s.MemoryPage(ctx, scope, q)
	require.NoError(t, err)
	require.Equal(t, a.ObservedAt.UTC(), known.CompleteAsOf)
	changed := scope
	changed.Eligible = func(string) bool {
		s.SetMemoryHealth(scope.MemoryCollection, true)
		return true
	}
	got, err = s.MemoryPage(ctx, changed, q)
	require.ErrorIs(t, err, ErrMemoryStale)
	require.Zero(t, got)

	require.NoError(t, s.ReconcileMemoryPresence(ctx, scope, WatchPresenceScan{ListedDirs: []string{""}},
		[]MemoryObservation{a}, a.ObservedAt.Add(time.Minute)))
	s.SetMemoryHealth(scope.MemoryCollection, true)
	for _, text := range []string{"", "restore"} {
		got, err = s.MemoryPage(ctx, scope, MemoryQuery{Text: text})
		require.NoError(t, err)
		require.Empty(t, got.Items)
		require.Zero(t, got.Total)
	}
}

func TestMemoryPageQueryBounds(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	scope, a := seedMemory(t, s, "a.md", "restore")
	for _, q := range []MemoryQuery{
		{Limit: -1}, {Limit: 101},
		{AfterPath: a.Path}, {AfterLineage: a.LineageID},
		{AfterPath: "../a.md", AfterLineage: a.LineageID},
		{AfterPath: a.Path, AfterLineage: "bad"},
		{Folder: "ops"},
		{Text: "restore", Folder: "ops", AfterPath: "ops-old/a.md", AfterLineage: a.LineageID},
		{Text: "restore", Folder: " "}, {Text: "restore", Folder: "ops/"},
		{Text: "restore", Folder: "/ops"}, {Text: "restore", Folder: "ops/../lab"},
		{Text: "restore", Folder: ".hidden"}, {Text: "restore", Folder: "ops/.hidden"},
		{Text: "restore", Folder: "ops//sub"}, {Text: "restore", Folder: "\xff"},
		{Text: " "}, {Text: "\xff"}, {Text: "a\x00b"},
		{Text: strings.Repeat("x", 8193)},
	} {
		got, err := s.MemoryPage(t.Context(), scope, q)
		require.ErrorIs(t, err, ErrInvalidDocumentQuery)
		require.Zero(t, got)
	}
}
