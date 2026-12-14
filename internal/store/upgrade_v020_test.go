package store

import (
	"bytes"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMemoryUpgrade50(t *testing.T) {
	t.Parallel()
	for _, driver := range v090UpgradeDrivers() {
		t.Run(driver.name, func(t *testing.T) {
			ctx := t.Context()
			path := filepath.Join(t.TempDir(), "docbank.db")
			db, legacy := newReleasedFixtureStore(t, path, driver.driver, schemaV0200SQL, 50)
			seedReleasedWatchAbsence(t, legacy)

			a := createReleasedFixtureFile(t, legacy, "old.txt", fakeHash("a1"), 4, "text/plain")
			b := createReleasedFixtureFile(t, legacy, "new.txt", fakeHash("b2"), 4, "text/plain")
			_, err := legacy.PutSupersession(ctx, b.ID, a.ID, a.Revision, new("replacement"))
			require.NoError(t, err)
			_, err = legacy.PutEffectiveWindow(ctx, b.ID, b.Revision, "2026-01-01", "2026-12-31")
			require.NoError(t, err)

			profile := embeddingCatalogProfile(t)
			require.NoError(t, legacy.withStorageTx(ctx, func(tx *sql.Tx) error {
				return ensureProcessingProfileTx(ctx, tx, profile, false)
			}))
			// An explicit request can reuse an automatically admitted generation.
			// Its origin must survive independently of the explicit request.
			for _, input := range []struct{ version, origin string }{
				{a.CurrentVersionID, EmbeddingAdmissionOriginAutomaticWatch},
				{b.CurrentVersionID, EmbeddingAdmissionOriginExplicit},
			} {
				request := embeddingJobTestRequest(t, legacy, input.version, profile, "upgrade-"+input.origin)
				request.InputGeneration.AdmissionOrigin = input.origin
				_, err = legacy.EnqueueEmbeddingJob(ctx, request)
				require.NoError(t, err)
				var origin string
				require.NoError(t, db.QueryRowContext(ctx, `SELECT admission_origin FROM embedding_input_generations
					WHERE generation_id=?`, request.InputGeneration.ID).Scan(&origin))
				require.Equal(t, input.origin, origin)
			}

			snapshot := func(q metadataQuerier) string {
				var out strings.Builder
				for _, table := range []string{"current_processing_incarnation", "embedding_input_generations",
					"embedding_explicit_requests", "embedding_jobs", "node_effective_windows", "node_supersessions",
					"watch_sources", "watch_source_absences", "vault_change_head", "vault_changes"} {
					dumpReleasedTable(t, q, table, &out)
					require.Contains(t, out.String(), table+" ")
				}
				return out.String()
			}
			before := snapshot(db)
			require.NoError(t, db.Close())
			status, err := InspectReleasedSchemaUpgrade(ctx, path, driver.driver)
			require.NoError(t, err)
			require.Equal(t, ReleasedSchemaUpgradeStatus{Needed: true, SourceVersion: 50, SourceRelease: "v0.20.0"}, status)
			s, err := Open(ctx, path, driver.driver)
			require.NoError(t, err)
			defer func() { require.NoError(t, s.Close()) }()
			require.FileExists(t, path+".schema-v50.bak")
			require.Equal(t, before, snapshot(s.db))
			requireUnobservedReleasedCursor(t, s)
			require.NoError(t, s.ValidateMetadata(ctx))
		})
	}
}

// A portable restore gets the cursor but no installation-local absence
// mark. Exercise the actual v50 reader against the released on-disk layout.
func TestMemoryLegacyRestore50(t *testing.T) {
	t.Parallel()
	for _, driver := range v090UpgradeDrivers() {
		t.Run(driver.name, func(t *testing.T) {
			ctx := t.Context()
			db, legacy := newReleasedFixtureStore(t, filepath.Join(t.TempDir(), "released.db"), driver.driver, schemaV0200SQL, 50)
			seedReleasedWatchAbsence(t, legacy)
			original, err := legacy.CurrentProcessingIncarnation(ctx)
			require.NoError(t, err)
			var cursors, got strings.Builder
			dumpReleasedTable(t, db, "watch_sources", &cursors)
			require.NotEmpty(t, cursors.String())
			var snapshot bytes.Buffer
			tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
			require.NoError(t, err)
			err = exportReleasedMetadataSnapshot(ctx, tx, &snapshot, 50)
			require.NoError(t, tx.Rollback())
			require.NoError(t, err)
			restored, err := OpenForRestore(ctx, filepath.Join(t.TempDir(), "restored.db"), driver.driver)
			require.NoError(t, err)
			defer func() { require.NoError(t, restored.Close()) }()
			require.NoError(t, restored.ImportMetadata(ctx, &snapshot))
			require.NoError(t, restored.ValidateMetadata(ctx))
			current, err := restored.CurrentProcessingIncarnation(ctx)
			require.NoError(t, err)
			require.NotEqual(t, original.ID, current.ID)
			dumpReleasedTable(t, restored.db, "watch_sources", &got)
			require.Equal(t, cursors.String(), got.String())
			var count int
			require.NoError(t, restored.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM watch_source_absences").Scan(&count))
			require.Zero(t, count)
			requireUnobservedReleasedCursor(t, restored)
		})
	}
}

func requireUnobservedReleasedCursor(t *testing.T, s *Store) {
	t.Helper()
	for _, table := range []string{"memory_collections", "memory_sources", "memory_receipts", "memory_history", "memory_retirements"} {
		var count int
		require.NoError(t, s.db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM "+table).Scan(&count))
		require.Zero(t, count, "a released cursor cannot establish %s", table)
	}
}

func TestInspectRejectsChangedReleasedV0200Layout(t *testing.T) {
	t.Parallel()
	for _, driver := range v090UpgradeDrivers() {
		t.Run(driver.name, func(t *testing.T) {
			ctx := t.Context()
			path := filepath.Join(t.TempDir(), "docbank.db")
			db, _ := newReleasedFixtureStore(t, path, driver.driver, schemaV0200SQL, 50)
			_, err := db.ExecContext(ctx, `ALTER TABLE embedding_input_generations DROP COLUMN admission_origin`)
			require.NoError(t, err)
			require.NoError(t, db.Close())

			// The legacy JSONL codec can read older generations without an
			// origin, but a database claiming v50 must contain that column.
			_, err = InspectReleasedSchemaUpgrade(ctx, path, driver.driver)
			require.ErrorContains(t, err, "not a released v0.20.0 database: unexpected embedding_input_generations columns")
			require.NoFileExists(t, path+".schema-v50.bak")
		})
	}
}
