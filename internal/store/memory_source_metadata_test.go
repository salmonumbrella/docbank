package store

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/internal/pgtest"
	"go.kenn.io/docbank/internal/store/pgschema"
)

const memoryMetadataCollectionID = "93a12748-f249-4c36-8ce6-4c6631abf242"
const memoryMetadataLineageID = "a82c8789-ff80-442a-a86c-11ffa2812f42"

// Start with an ordinary watch's JSONL. Legacy streams contain no Memory
// rows, and adding portable records must never grant local file identity.
func memoryMetadataFixture(t *testing.T) ([]byte, []byte) {
	t.Helper()
	ctx := t.Context()
	s := newTestStore(t)
	run, err := s.BeginIngest(ctx, "watch", "notes")
	require.NoError(t, err)
	n, err := s.IngestFileExact(ctx, run, s.RootID(), "café.md", fakeHash("a1"), 5, "text/markdown", "ops/café.md", "")
	require.NoError(t, err)
	var legacy bytes.Buffer
	require.NoError(t, s.ExportMetadata(ctx, &legacy))
	collection := map[string]any{
		"type": "memory_collection", "collection_id": memoryMetadataCollectionID, "vault_id": s.VaultID(),
		"watch_name": "notes", "generation": fakeHash("b2"), "base_fingerprint": fakeHash("c3"),
		"previous_generation": fakeHash("e5"),
		"exclude":             []string{"private"}, "exclude_patterns": []string{"*.tmp"},
	}
	const observed = "2026-12-14T01:02:03.123456700Z"
	source := map[string]any{
		"type": "memory_source", "watch_name": "notes", "source_ref": "ops/café.md", "collection_id": memoryMetadataCollectionID,
		"lineage_id": memoryMetadataLineageID, "content_version_id": n.CurrentVersionID, "observed_at": observed,
	}
	entry := map[string]any{
		"type": "memory_history", "collection_id": memoryMetadataCollectionID, "lineage_id": memoryMetadataLineageID,
		"vault_id": s.VaultID(), "path": "ops/café.md", "node_id": n.ID, "content_version_id": n.CurrentVersionID,
		"sha256": n.BlobHash, "size": n.Size, "observed_at": observed,
	}
	data := appendMetadataRecords(t, legacy.Bytes(), collection, source, entry)
	entry["type"] = "memory_receipt"
	return legacy.Bytes(), appendMetadataRecords(t, data, entry)
}

// Reopening a catalog may publish an independent lexical generation. Compare
// all watch and Memory rows byte for byte, including their order and count.
func memoryMetadataRows(data []byte) []string {
	var rows []string
	for line := range bytes.SplitSeq(data, []byte{'\n'}) {
		if bytes.HasPrefix(line, []byte(`{"type":"watch_source"`)) || bytes.HasPrefix(line, []byte(`{"type":"memory_`)) {
			rows = append(rows, string(line))
		}
	}
	return rows
}

func TestMemoryMetadata(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	legacy, data := memoryMetadataFixture(t)
	target := newTestStore(t)
	require.NoError(t, target.ImportMetadata(ctx, bytes.NewReader(data)))
	var digest string
	require.NoError(t, target.db.QueryRowContext(ctx, "SELECT identity_digest FROM memory_sources").Scan(&digest))
	require.Empty(t, digest)
	_, err := target.db.ExecContext(ctx, "UPDATE memory_sources SET identity_digest=$1", fakeHash("d4"))
	require.NoError(t, err)
	_, err = target.db.ExecContext(ctx, "UPDATE memory_collections SET root_witness=$1", fakeHash("f6"))
	require.NoError(t, err)
	var out bytes.Buffer
	require.NoError(t, target.ExportMetadata(ctx, &out))
	require.NotContains(t, out.String(), "identity_digest")
	require.NotContains(t, out.String(), "root_witness")
	require.NotContains(t, out.String(), fakeHash("f6"))
	require.Contains(t, out.String(), fakeHash("e5"))
	require.Contains(t, out.String(), fakeHash("c3"))
	require.NotContains(t, out.String(), fakeHash("d4"))
	require.Contains(t, out.String(), `"exclude":["private"]`)
	require.Contains(t, out.String(), `"exclude_patterns":["*.tmp"]`)
	require.Contains(t, out.String(), `"type":"memory_receipt"`)
	require.Contains(t, out.String(), `"type":"memory_history"`)
	path := filepath.Join(t.TempDir(), "restored.db")
	restored, err := Open(ctx, path)
	require.NoError(t, err)
	require.NoError(t, restored.ImportMetadata(ctx, bytes.NewReader(out.Bytes())))
	require.NoError(t, restored.Close())
	reopened, err := Open(ctx, path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, reopened.Close()) })
	require.NoError(t, reopened.db.QueryRowContext(ctx, "SELECT identity_digest FROM memory_sources").Scan(&digest))
	require.Empty(t, digest)
	require.NoError(t, reopened.db.QueryRowContext(ctx, "SELECT root_witness FROM memory_collections").Scan(&digest))
	require.Empty(t, digest)
	collection, policy, err := reopened.MemoryCollectionByWatch(ctx, "notes")
	require.NoError(t, err)
	require.Equal(t, memoryMetadataCollectionID, collection.CollectionID)
	require.Equal(t, MemoryPolicy{
		BaseFingerprint: fakeHash("c3"), PreviousGeneration: fakeHash("e5"),
		Exclude: []string{"private"}, ExcludePatterns: []string{"*.tmp"},
	}, policy)
	observation, err := reopened.MemoryObservation(ctx, collection.CollectionID, "ops/café.md")
	require.NoError(t, err)
	require.Equal(t, memoryMetadataLineageID, observation.LineageID)
	require.Equal(t, fakeHash("a1"), observation.SHA256)
	var roundTrip bytes.Buffer
	require.NoError(t, reopened.ExportMetadata(ctx, &roundTrip))
	require.Len(t, memoryMetadataRows(out.Bytes()), 5)
	require.Equal(t, memoryMetadataRows(out.Bytes()), memoryMetadataRows(roundTrip.Bytes()))

	ordinary := newTestStore(t)
	require.NoError(t, ordinary.ImportMetadata(ctx, bytes.NewReader(legacy)))
	var unchanged bytes.Buffer
	require.NoError(t, ordinary.ExportMetadata(ctx, &unchanged))
	require.Len(t, memoryMetadataRows(legacy), 1)
	require.Equal(t, memoryMetadataRows(legacy), memoryMetadataRows(unchanged.Bytes()))
}

func TestMemoryMetadataRejectsForgery(t *testing.T) {
	t.Parallel()
	_, data := memoryMetadataFixture(t)
	target := newTestStore(t)
	for _, tc := range []struct {
		kind, field string
		value       any
	}{
		{"memory_collection", "vault_id", metadataTagID},
		{"memory_collection", "root_witness", fakeHash("ff")},
		{"memory_collection", "generation", "bad"},
		{"memory_collection", "previous_generation", fakeHash("b2")},
		{"memory_collection", "base_fingerprint", "bad"},
		{"memory_collection", "exclude", []string{"/outside"}},
		{"memory_collection", "exclude_patterns", []string{"["}},
		{"watch_source", "blob_hash", fakeHash("c3")},
		{"memory_source", "identity_digest", fakeHash("ab")},
		{"memory_source", "lineage_id", metadataTagID},
		{"memory_source", "observed_at", "2026-12-14T01:02:03Z"},
		{"memory_history", "path", "../outside.md"},
		{"memory_history", "vault_id", metadataTagID},
		{"memory_history", "size", 10},
		{"memory_history", "node_id", 1},
		{"memory_history", "sha256", fakeHash("c3")},
		{"memory_receipt", "vault_id", metadataTagID},
		{"memory_receipt", "path", "other.md"},
		{"memory_receipt", "lineage_id", metadataTagID},
		{"memory_receipt", "sha256", fakeHash("c3")},
		{"memory_receipt", "size", 10},
	} {
		t.Run(tc.kind+"/"+tc.field, func(t *testing.T) {
			bad := mutateFirstProcessingMetadataRecord(t, data, tc.kind, func(row map[string]jsontext.Value) {
				raw, err := json.Marshal(tc.value)
				require.NoError(t, err)
				row[tc.field] = raw
			})
			require.Error(t, target.ImportMetadata(t.Context(), bytes.NewReader(bad)))
		})
	}
	for _, kind := range []string{"memory_source", "memory_history"} {
		bad := removeFirstProcessingMetadataRecord(t, data, kind)
		require.Error(t, target.ImportMetadata(t.Context(), bytes.NewReader(bad)), kind)
	}
	// Every failed restore must have rolled back, leaving the target pristine.
	require.NoError(t, target.ImportMetadata(t.Context(), bytes.NewReader(data)))
}

func TestMemoryMetadataPrunedSource(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	_, data := memoryMetadataFixture(t)
	s := newTestStore(t)
	require.NoError(t, s.ImportMetadata(ctx, bytes.NewReader(data)))
	n, err := s.NodeByPath(ctx, "/café.md")
	require.NoError(t, err)
	newer, _, err := s.ReplaceContent(ctx, n.ID, n.Revision, fakeHash("bc"), 9, "text/markdown")
	require.NoError(t, err)
	_, err = s.PruneContentVersions(ctx, n.ID, newer.Revision, VersionPruneSelector{KeepNewest: 1}, true)
	require.NoError(t, err)
	snap, err := s.BeginMetadataSnapshot(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, snap.Close()) })
	var backup bytes.Buffer
	require.NoError(t, snap.ExportBackup(ctx, &backup))
	require.Contains(t, backup.String(), `"type":"memory_source"`)
	require.NotContains(t, backup.String(), `"type":"memory_history"`)
	require.NotContains(t, backup.String(), `"type":"memory_receipt"`)
	restored := newTestStore(t)
	require.NoError(t, restored.ImportMetadata(ctx, &backup))
	var accepted string
	require.NoError(t, restored.db.QueryRowContext(ctx, "SELECT content_version_id FROM memory_sources").Scan(&accepted))
	require.Equal(t, n.CurrentVersionID, accepted)
	require.Equal(t, newer.CurrentVersionID, requireNodeByID(t, restored, n.ID).CurrentVersionID)
	_, err = restored.MemoryObservation(ctx, memoryMetadataCollectionID, "ops/café.md")
	require.ErrorIs(t, err, ErrMemoryUnavailable)
}

func TestMemoryMetadataRejectsDamagedCatalogBeforeHeader(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	_, data := memoryMetadataFixture(t)
	s := newTestStore(t)
	require.NoError(t, s.ImportMetadata(ctx, bytes.NewReader(data)))
	_, err := s.db.ExecContext(ctx, "UPDATE memory_history SET size=size+1")
	require.NoError(t, err)
	var out bytes.Buffer
	require.Error(t, s.ExportMetadata(ctx, &out))
	require.Empty(t, out.Bytes())
}

func TestMemoryMetadataPreservesFormerPathsAndCheckpointTimes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	_, data := memoryMetadataFixture(t)
	// The old path was explicitly acknowledged twice. The renamed path has
	// only an automatic observation. Its version and lineage are unchanged.
	var history map[string]jsontext.Value
	require.NoError(t, json.Unmarshal(firstProcessingMetadataRecord(t, data, "memory_history"), &history))
	var receipt map[string]jsontext.Value
	require.NoError(t, json.Unmarshal(firstProcessingMetadataRecord(t, data, "memory_receipt"), &receipt))
	receipt["observed_at"] = jsontext.Value(`"2026-12-14T01:02:04.000000000Z"`)
	history["path"] = jsontext.Value(`"after.md"`)
	history["observed_at"] = jsontext.Value(`"2026-12-14T01:02:05.000000000Z"`)
	for _, kind := range []string{"watch_source", "memory_source"} {
		data = mutateFirstProcessingMetadataRecord(t, data, kind, func(row map[string]jsontext.Value) {
			row["source_ref"] = history["path"]
			if kind == "memory_source" {
				row["observed_at"] = history["observed_at"]
			}
		})
	}
	s := newTestStore(t)
	require.NoError(t, s.ImportMetadata(ctx, bytes.NewReader(appendMetadataRecords(t, data, history, receipt))))
	var out bytes.Buffer
	require.NoError(t, s.ExportMetadata(ctx, &out))
	require.Equal(t, 2, bytes.Count(out.Bytes(), []byte(`"type":"memory_history"`)))
	require.Equal(t, 2, bytes.Count(out.Bytes(), []byte(`"type":"memory_receipt"`)))
	restored := newTestStore(t)
	require.NoError(t, restored.ImportMetadata(ctx, &out))
	var count int
	require.NoError(t, restored.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM memory_receipts WHERE path='ops/café.md'").Scan(&count))
	require.Equal(t, 2, count)
}

func TestMemoryMetadataConfirmedAbsence(t *testing.T) {
	t.Parallel()
	checkMemoryMetadataConfirmedAbsence(t, newTestStore(t), func(backup []byte) *Store {
		ctx := t.Context()
		restored := newTestStore(t)
		for _, tc := range []struct{ field, value string }{
			{"watch_name", "ordinary"}, {"source_ref", "missing.md"}, {"absent_since", "invalid"},
		} {
			bad := mutateFirstProcessingMetadataRecord(t, backup, "memory_absence", func(row map[string]jsontext.Value) {
				raw, err := json.Marshal(tc.value)
				require.NoError(t, err)
				row[tc.field] = raw
			})
			require.Error(t, restored.ImportMetadata(ctx, bytes.NewReader(bad)), tc.field)
		}
		require.NoError(t, restored.ImportMetadata(ctx, bytes.NewReader(backup)))
		return restored
	})
}

func TestMemoryMetadataConfirmedAbsencePostgres(t *testing.T) {
	t.Parallel()
	checkMemoryMetadataConfirmedAbsence(t, newPostgresQueryStore(t), func(backup []byte) *Store {
		setup, owner, login := newTemplateDatabase(t)
		cfg := pgschema.Config{Schema: "documents", SchemaOwner: owner}
		release := pgtest.ReserveSchemaInstall(t)
		err := ImportPostgresMetadata(t.Context(), setup, cfg, bytes.NewReader(backup))
		release()
		require.NoError(t, err)
		return openPostgresStore(t, owner, login)
	})
}

func checkMemoryMetadataConfirmedAbsence(t *testing.T, source *Store, restore func([]byte) *Store) {
	t.Helper()
	ctx := t.Context()
	_, capture, _, first := memoryCaptureFixture(t, source, true)
	// The same ref in an ordinary watch must stay operational only.
	run, err := source.BeginIngest(ctx, "watch", "ordinary")
	require.NoError(t, err)
	_, err = source.IngestFileExact(ctx, run, source.RootID(), "other.md", fakeHash("aa"), 4, "text/plain", first.Path, "")
	require.NoError(t, err)
	gone := WatchPresenceScan{ListedDirs: []string{""}}
	when := capture.ObservedAt.Add(time.Minute)
	require.NoError(t, source.ReconcileWatchSourcePresence(ctx, "ordinary", gone, when))
	require.NoError(t, source.ReconcileMemoryPresence(ctx, "notes", capture.CollectionID, capture.Generation, gone, when))
	snap, err := source.BeginMetadataSnapshot(ctx)
	require.NoError(t, err)
	var backup bytes.Buffer
	err = snap.ExportBackup(ctx, &backup)
	require.NoError(t, snap.Close())
	require.NoError(t, err)
	require.Equal(t, 1, bytes.Count(backup.Bytes(), []byte(`"type":"memory_absence"`)))

	restored := restore(backup.Bytes())
	var watch, ref, mark string
	var count int
	require.NoError(t, restored.db.QueryRowContext(ctx, `SELECT watch_name, source_ref, absent_since, COUNT(*) OVER ()
		FROM watch_source_absences`).Scan(&watch, &ref, &mark, &count))
	require.Equal(t, 1, count)
	require.Equal(t, "notes", watch)
	require.Equal(t, first.Path, ref)
	require.Equal(t, when.UTC().Format(time.RFC3339), mark)
	var again bytes.Buffer
	require.NoError(t, restored.ExportMetadata(ctx, &again))
	require.Equal(t, memoryMetadataRows(backup.Bytes()), memoryMetadataRows(again.Bytes()))

	c, policy, err := restored.MemoryCollectionByWatch(ctx, "notes")
	require.NoError(t, err)
	policy.PreviousGeneration, policy.RootWitness = c.Generation, fakeHash("b3")
	c.Generation = fakeHash("b4")
	require.NoError(t, restored.ReattachMemoryCollection(ctx, policy.PreviousGeneration, c, policy))
	capture.Generation = c.Generation
	capture.ObservedAt = when.Add(time.Minute)
	capture.IdentityDigest = fakeHash("b5")
	present := WatchPresenceScan{ListedDirs: []string{""}, RegularFiles: []string{first.Path}, ListedEntries: []string{first.Path}}
	require.NoError(t, restored.ReconcileMemoryPresence(ctx, "notes", capture.CollectionID, capture.Generation, present, capture.ObservedAt))
	got, err := syncMemoryObservation(t, restored, "notes", first.Path, first.SHA256, first.Size, "text/plain", capture)
	require.ErrorIs(t, err, ErrMemoryRetired)
	require.Zero(t, got)
}
