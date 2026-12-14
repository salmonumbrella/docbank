package store

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"testing"

	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/internal/pgtest"
	"go.kenn.io/docbank/internal/store/pgschema"
)

func TestMemoryHoldMetadataFields(t *testing.T) {
	t.Parallel()
	const kind = "memory_version_hold"
	require.Contains(t, metadataRequiredFields[kind], "released_at")
	require.Contains(t, metadataRequiredFields[kind], "active_version_id")
	require.Equal(t, map[string]bool{"released_at": true, "active_version_id": true}, metadataNullableFields[kind])
}

func checkMemoryHoldRoundTrip(t *testing.T, s *Store) {
	t.Helper()
	ctx, req := t.Context(), acceptedHoldRequest(t, s)
	scope := memoryHoldTestScope(req)
	first, err := s.CreateMemoryHold(ctx, scope, req)
	require.NoError(t, err)
	_, err = s.ReleaseMemoryHold(ctx, scope, scope.CollectionID, first.ID)
	require.NoError(t, err)
	req.Key = "second-claim"
	active, err := s.CreateMemoryHold(ctx, scope, req)
	require.NoError(t, err)
	want, err := s.ListMemoryHolds(ctx, scope, scope.CollectionID, "", 100)
	require.NoError(t, err)
	require.Len(t, want, 2)

	var snapshot bytes.Buffer
	require.NoError(t, s.ExportMetadata(ctx, &snapshot))
	require.Equal(t, 2, bytes.Count(snapshot.Bytes(), []byte(`"type":"memory_version_hold"`)))
	receipt := bytes.Index(snapshot.Bytes(), []byte(`"type":"memory_receipt"`))
	require.GreaterOrEqual(t, receipt, 0)
	require.Less(t, receipt, bytes.Index(snapshot.Bytes(), []byte(want[0].ID)))
	require.Less(t, bytes.Index(snapshot.Bytes(), []byte(want[0].ID)), bytes.Index(snapshot.Bytes(), []byte(want[1].ID)))
	var dst *Store
	if s.postgresSchema != "" {
		setup, owner, login := newTemplateDatabase(t)
		cfg := pgschema.Config{Schema: s.postgresSchema, SchemaOwner: owner}
		release := pgtest.ReserveSchemaInstall(t)
		err = ImportPostgresMetadata(ctx, setup, cfg, bytes.NewReader(snapshot.Bytes()))
		release()
		require.NoError(t, err)
		dst = openPostgresStore(t, owner, login)
	} else {
		dst = newTestStore(t)
		require.NoError(t, dst.ImportMetadata(ctx, bytes.NewReader(snapshot.Bytes())))
	}
	scope.Eligible, scope.ArchiveAdmin = nil, true
	got, err := dst.ListMemoryHolds(ctx, scope, scope.CollectionID, "", 100)
	require.NoError(t, err)
	require.Equal(t, want, got)

	// A real version with a different path is not evidence for this hold.
	_, err = s.writeDB.ExecContext(ctx, "UPDATE memory_version_holds SET path=$1 WHERE hold_id=$2",
		storedString(s.postgresSchema != "", "forged.md"), active.ID)
	require.NoError(t, err)
	snapshot.Reset()
	require.Error(t, s.ExportMetadata(ctx, &snapshot))
	require.Zero(t, snapshot.Len(), "reject corrupt holds before writing the header")
}

func TestMemoryHoldMetadataRejectsCorruption(t *testing.T) {
	t.Parallel()
	ctx, s := t.Context(), newTestStore(t)
	req := acceptedHoldRequest(t, s)
	_, err := s.CreateMemoryHold(ctx, memoryHoldTestScope(req), req)
	require.NoError(t, err)
	var snapshot bytes.Buffer
	require.NoError(t, s.ExportMetadata(ctx, &snapshot))
	const kind = "memory_version_hold"
	const other = "19740bea-4ee8-4311-bf16-9365ef8d11ad"
	dst := newTestStore(t)
	for _, tc := range []struct {
		field string
		value any
	}{
		{"hold_id", "invalid"}, {"owner", ""}, {"reason", " "}, {"idempotency_key", "bad/key"},
		{"vault_id", other}, {"collection_id", other}, {"lineage_id", other}, {"path", "forged.md"},
		{"path", "../outside.md"}, {"node_id", req.Observation.NodeID + 1}, {"content_version_id", other},
		{"sha256", fakeHash("b2")}, {"size", req.Observation.Size + 1}, {"observed_at", "2024-03-02T01:02:03.000000001Z"},
		{"observed_at", "2026-01-02T03:04:05.000000123+00:00"}, {"created_at", "invalid"},
		{"active_version_id", nil}, {"active_version_id", other},
		{"released_at", "2026-12-14T01:02:03.000000000Z"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			bad := mutateFirstProcessingMetadataRecord(t, snapshot.Bytes(), kind, func(row map[string]jsontext.Value) {
				raw, err := json.Marshal(tc.value)
				require.NoError(t, err)
				row[tc.field] = raw
			})
			require.Error(t, dst.ImportMetadata(t.Context(), bytes.NewReader(bad)))
		})
	}
	missingVersion := mutateFirstProcessingMetadataRecord(t, snapshot.Bytes(), kind, func(row map[string]jsontext.Value) {
		row["content_version_id"] = jsontext.Value(`"` + other + `"`)
		row["active_version_id"] = row["content_version_id"]
	})
	require.Error(t, dst.ImportMetadata(ctx, bytes.NewReader(missingVersion)))

	var missingReceipt, withoutHolds bytes.Buffer
	var duplicate metadataMemoryHold
	for line := range bytes.Lines(snapshot.Bytes()) {
		if !bytes.Contains(line, []byte(`"type":"memory_receipt"`)) {
			missingReceipt.Write(line)
		}
		if bytes.Contains(line, []byte(`"type":"memory_version_hold"`)) {
			require.NoError(t, json.Unmarshal(line, &duplicate))
		} else {
			withoutHolds.Write(line)
		}
	}
	require.Error(t, dst.ImportMetadata(ctx, &missingReceipt))
	require.NotEmpty(t, duplicate.ID)
	duplicate.ID = other
	require.Error(t, dst.ImportMetadata(ctx, bytes.NewReader(appendMetadataRecords(t, snapshot.Bytes(), duplicate))))
	require.NoError(t, dst.ImportMetadata(ctx, &snapshot), "all failed imports must leave a pristine target")

	legacy := newTestStore(t)
	require.NoError(t, legacy.ImportMetadata(ctx, &withoutHolds))
	scope := memoryHoldTestScope(req)
	scope.Eligible, scope.ArchiveAdmin = nil, true
	holds, err := legacy.ListMemoryHolds(ctx, scope, scope.CollectionID, "", 100)
	require.NoError(t, err)
	require.Empty(t, holds, "a checkpoint alone must never create a hold")
}
