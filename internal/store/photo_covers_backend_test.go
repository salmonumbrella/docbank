package store

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/document"
)

func checkPhotoTimelineCovers(t *testing.T, newStore func(*testing.T) *Store) {
	t.Helper()
	ctx := t.Context()
	s := newStore(t)
	service := NewQuerySnapshotService(s)
	recipe, err := document.BuiltInVisualPreviewRecipe("grid")
	require.NoError(t, err)
	preview := func(t *testing.T, node Node, small bool) string {
		t.Helper()
		data := readyVisualPreviewWithRecipe(t, node.BlobHash, browseHash("preview-"+node.Name), 9, recipe)
		if small {
			value, _, err := document.DecodeVisualPreviewV1(data)
			require.NoError(t, err)
			value.Output.Width, value.Output.Height = 511, 300
			data, _, err = document.MarshalVisualPreviewV1(value)
			require.NoError(t, err)
		}
		g, err := s.PublishVisualPreviewGeneration(ctx, node.CurrentVersionID, data, &BlobPhysical{Encoding: looseEncodingRaw, StoredBytes: 9})
		require.NoError(t, err)
		return g.GenerationID
	}
	type candidate struct {
		flag, camera   string
		rating         int
		small, missing bool
	}
	add := func(t *testing.T, name, stamp string, c candidate) PhotoTimelineCover {
		t.Helper()
		node := browsePhotoNode(t, s, name+".jpg", browseHash(name), "image/jpeg")
		capture := exifCapture(stamp)
		if !strings.HasSuffix(stamp, "Z") {
			offset := stamp[len(stamp)-6:]
			capture = photoMetadataField("created", "image.exif", "DateTimeOriginal", photoTimestamp(stamp, stamp, document.SourceMetadataPrecisionSecond, document.SourceMetadataTimezoneOffset, offset))
		}
		fields := []document.SourceMetadataFieldV1{capture}
		if c.camera != "" {
			fields = append(fields, photoMetadataField("image.exif.camera_"+c.camera, "image.exif", map[string]string{"make": "Make", "model": "Model"}[c.camera], photoString("Camera")))
		}
		browsePhotoMetadata(t, s, node, name, fields...)
		a := mustPhotoAsset(t, s, node.ID)
		_, err := editPhotoAuthored(ctx, s, []PhotoAuthoredTarget{{FileID: a.Files[0].ID, Revision: a.Files[0].Revision, Patch: PhotoAuthoredPatch{Flag: &c.flag, Rating: &c.rating, Rotation: new(90)}}})
		require.NoError(t, err)
		item := PhotoTimelineCover{AssetID: a.ID, Rotation: 90}
		if !c.missing {
			item.GenerationID = preview(t, node, c.small)
		}
		return item
	}
	counts := func(t *testing.T, raw string) SnapshotProjection {
		t.Helper()
		p, err := service.CreateFacets(ctx, "test", SnapshotRequest{FacetsOnly: true, Query: snapshotTestQuery(t, raw), Facets: []string{"capture_day"}})
		require.NoError(t, err)
		require.True(t, p.Facets[0].Available)
		return p
	}
	winners := func(t *testing.T, p SnapshotProjection) map[string]PhotoTimelineCover {
		t.Helper()
		got := service.PhotoTimelineCovers(ctx, p)
		require.True(t, got.Available, got.Reason)
		byPeriod := map[string]PhotoTimelineCover{}
		for _, item := range got.Items {
			require.NotContains(t, byPeriod, item.Period)
			key := item.Period
			item.Period = ""
			byPeriod[key] = item
		}
		return byPeriod
	}
	const newest = `{"sort":{"field":"capture_time","direction":"desc"}}`
	best := add(t, "chosen", "2024-01-01T12:00:00Z", candidate{flag: "pick", rating: 5})
	later := add(t, "later", "2024-01-02T12:00:00Z", candidate{})
	require.Equal(t, best, winners(t, counts(t, newest))["2024-01"])
	for i, tc := range []struct {
		name          string
		first, second candidate
	}{
		{"pick beats rating", candidate{flag: "pick"}, candidate{rating: 5}},
		{"unflagged beats reject", candidate{}, candidate{flag: "reject", rating: 5}},
		{"rating beats camera", candidate{rating: 2}, candidate{rating: 1, camera: "model"}},
		{"camera make beats size", candidate{camera: "make", small: true}, candidate{}},
		{"camera model beats size", candidate{camera: "model", small: true}, candidate{}},
		{"512 beats 511", candidate{}, candidate{small: true}},
		{"ready reject beats missing", candidate{flag: "reject"}, candidate{missing: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			month := fmt.Sprintf("2024-%02d", i+2)
			first := add(t, month+"a", month+"-01T12:00:00Z", tc.first)
			add(t, month+"b", month+"-02T12:00:00Z", tc.second)
			got := winners(t, counts(t, newest))
			require.Equal(t, first, got[month])
		})
	}
	t.Run("local day before UTC instant", func(t *testing.T) {
		add(t, "utc-later", "2025-01-01T23:30:00-08:00", candidate{})
		localLater := add(t, "local-later", "2025-01-02T00:30:00+14:00", candidate{})
		require.Equal(t, localLater, winners(t, counts(t, newest))["2025-01"])
	})
	t.Run("same local day uses timeline sort key across offsets", func(t *testing.T) {
		utcLater := add(t, "offset-utc-later", "2025-02-01T08:00:00-08:00", candidate{})
		add(t, "offset-utc-earlier", "2025-02-01T09:00:00+14:00", candidate{})
		require.Equal(t, utcLater, winners(t, counts(t, newest))["2025-02"])
	})
	t.Run("ascending asset ID", func(t *testing.T) {
		a := add(t, "tie-a", "2024-10-01T12:00:00Z", candidate{})
		b := add(t, "tie-b", "2024-10-01T12:00:00Z", candidate{})
		require.Equal(t, min(a.AssetID, b.AssetID), winners(t, counts(t, newest))["2024-10"].AssetID)
	})
	require.Equal(t, best, winners(t, counts(t, newest))["2024"])
	add(t, "pending", "2024-11-01T12:00:00Z", candidate{missing: true})
	require.NotContains(t, winners(t, counts(t, newest)), "2024-11")
	set, err := s.CreatePhotoSet(ctx, "Selection")
	require.NoError(t, err)
	_, err = s.ChangePhotoSetMembers(ctx, set.ID, set.Revision, true, PhotoSetSelection{AssetIDs: []string{later.AssetID}})
	require.NoError(t, err)
	require.Equal(t, map[string]PhotoTimelineCover{"2024": later, "2024-01": later}, winners(t, counts(t, `{"filters":{"set_ids":["`+set.ID+`"]}}`)))
	require.Equal(t, later, winners(t, counts(t, `{"filters":{"capture_after":"2024-01-02"}}`))["2024-01"])
	if s.postgresSchema == "" {
		// Lexical photo search is qualified separately from structured filters.
		require.Equal(t, later, winners(t, counts(t, `{"syntax":"advanced","text":"name:later"}`))["2024-01"])
	}
	require.NoError(t, s.SetupPhotoHidden(ctx, "synthetic-passcode"))
	hidden, err := s.PhotoAssetByID(ctx, best.AssetID)
	require.NoError(t, err)
	_, err = s.SetPhotoAssetHidden(ctx, hidden.ID, hidden.Revision, true)
	require.NoError(t, err)
	require.Equal(t, later, winners(t, counts(t, newest))["2024-01"])

	run, err := s.BeginIngest(ctx, "cli", "photos")
	require.NoError(t, err)
	mtime := ingestMtimePhoto(t, s, run, "modified.jpg", "2022-08-31T23:30:00Z")
	preview(t, mtime, false)
	preview(t, ingestMtimePhoto(t, s, run, "undated.jpg", ""), false)
	jpeg := browsePhotoNode(t, s, "pair.jpg", browseHash("pair"), "image/jpeg")
	raw := browsePhotoNode(t, s, "pair.raw", browseHash("raw"), "application/octet-stream")
	pair := mustPhotoAsset(t, s, jpeg.ID)
	pair, err = s.AttachPhotoFile(ctx, pair.ID, pair.Revision, raw.ID, PhotoRoleRAW, nil)
	require.NoError(t, err)
	_, err = s.SetPhotoSettings(ctx, 1, PhotoSettingsUpdate{Preference: new("image")})
	require.NoError(t, err)
	const stamp = "2023-12-31T23:30-08:00"
	browsePhotoMetadata(t, s, jpeg, "pair", photoMetadataField("created", "image.exif", "DateTimeOriginal", photoTimestamp(stamp, stamp, document.SourceMetadataPrecisionMinute, document.SourceMetadataTimezoneOffset, "-08:00")))
	jpegGeneration := preview(t, jpeg, false)
	rawGeneration := preview(t, raw, false)
	rawFile := fileByRole(pair.Files, PhotoRoleRAW)
	_, err = editPhotoAuthored(ctx, s, []PhotoAuthoredTarget{{FileID: rawFile.ID, Revision: rawFile.Revision, Patch: PhotoAuthoredPatch{Flag: new("pick")}}})
	require.NoError(t, err)
	require.NotEqual(t, jpegGeneration, rawGeneration)
	p := counts(t, newest)
	got := winners(t, p)
	require.Equal(t, pair.ID, got["2023-12"].AssetID)
	require.Equal(t, jpegGeneration, got["2023-12"].GenerationID)
	require.Equal(t, mustPhotoAsset(t, s, mtime.ID).ID, got["2022-08"].AssetID)
	require.NotContains(t, got, "")
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	require.Equal(t, "time_budget_exceeded", service.PhotoTimelineCovers(cancelled, p).Reason)
	p.Generation.GenerationID = "changed"
	require.Equal(t, "read_failed", service.PhotoTimelineCovers(ctx, p).Reason)
}
