package store

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/docbank/document"
	"go.kenn.io/docbank/internal/query"
)

func locatedPhoto(t *testing.T, s *Store, name string, lat, lon float64, fields ...document.SourceMetadataFieldV1) Node {
	t.Helper()
	node := browsePhotoNode(t, s, name, browseHash(name), "image/jpeg")
	browsePhotoMetadata(t, s, node, name, append(fields,
		photoMetadataField("image.exif.gps_latitude", "image.exif", "GPSLatitude", photoString(strconv.FormatFloat(lat, 'f', -1, 64))),
		photoMetadataField("image.exif.gps_longitude", "image.exif", "GPSLongitude", photoString(strconv.FormatFloat(lon, 'f', -1, 64))))...)
	return node
}

func checkPhotoLocationBounds(t *testing.T, open func(*testing.T) *Store) {
	t.Helper()
	s := open(t)
	points := [][2]float64{
		{10.1, 21}, {12.1, 21}, {11, 20.1}, {11, 22.1}, {10.1, 20.1},
		{math.Nextafter(10.1, 0), 21}, {12.1 + 5e-7, 21}, {11, 20.1 - 5e-7}, {11, math.Nextafter(22.1, 23)},
		{-90, -180}, {90, 180}, {-1, 170}, {1, -170}, {0, 180}, {0, -180}, {0, 169.9999995},
		{-30, 0}, {-30, -20}, {-30, 20}, {-30, 40}, {1e-50, 25},
	}
	for i, p := range points {
		locatedPhoto(t, s, fmt.Sprintf("point-%d.jpg", i), p[0], p[1])
	}
	browsePhotoNode(t, s, "unlocated.jpg", browseHash("none"), "image/jpeg")
	for _, tc := range []struct {
		box  string
		want []int
	}{
		{strconv.FormatFloat(1e-50, 'f', -1, 64) + ",25,1,25", []int{20}},
		{"10.1,20.1,12.1,22.1", []int{0, 1, 2, 3, 4}},
		{"10.1,20.1,10.1,20.1", []int{4}},
		{"-90,21,90,21", []int{0, 1, 5, 6}},
		{"-90,-180,-90,-180", []int{9}},
		{"90,180,90,180", []int{10}},
		{"-1,170,1,-170", []int{11, 12, 13, 14}},
		{"-90,180,90,-180", []int{9, 10, 13, 14}},
	} {
		bounds, err := query.ParseGPSOperand(tc.box)
		require.NoError(t, err)
		value := snapshotTestQuery(t, `{}`)
		value.Filters.GPSBounds = &bounds
		compiled := mustPhotoCompiled(t, s, value)
		require.NotEmpty(t, compiled.locationSeek.from, tc.box)
		page, err := s.ListPhotoAssets(t.Context(), PhotoBrowseRequest{Query: value}, nil)
		require.NoError(t, err, tc.box)
		var names, want []string
		for _, item := range page.Items {
			names = append(names, item.Name)
		}
		for _, i := range tc.want {
			want = append(want, fmt.Sprintf("point-%d.jpg", i))
		}
		require.ElementsMatch(t, want, names, tc.box)
		require.Equal(t, int64(len(want)), page.Total)
	}
}

func TestPhotoLocationPlans(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	first := locatedPhoto(t, s, "first.jpg", 10, 10, exifCapture("2024-02-21T10:00:00Z"))
	locatedPhoto(t, s, "undated.jpg", 10, 10.5)
	locatedPhoto(t, s, "far.jpg", -80, 179)
	locatedPhoto(t, s, "other.jpg", -50, -175)
	asset, err := s.PhotoAssetForNode(t.Context(), first.ID)
	require.NoError(t, err)
	set, err := s.CreatePhotoSet(t.Context(), "Test")
	require.NoError(t, err)
	_, err = s.ChangePhotoSetMembers(t.Context(), set.ID, set.Revision, true, PhotoSetSelection{AssetIDs: []string{asset.ID}})
	require.NoError(t, err)
	db := s.db
	var statements []string
	recordPhotoStatements(t, s, func(sql string) { statements = append(statements, sql) })
	value := snapshotTestQuery(t, `{"filters":{"gps_bounds":{"south":"9","west":"9","north":"11","east":"11"}}}`)
	for _, field := range []string{"capture_time", "name", "import_time", "modified_at", "size", "media_type", "added_time"} {
		req := PhotoBrowseRequest{Query: value}
		req.Query.Sort = query.Sort{Field: field, Direction: "desc"}
		want := int64(2)
		if field == "added_time" {
			req.Query.Filters.SetIDs = []string{set.ID}
			want = 1
		}
		if field == "capture_time" {
			req.JumpMonth = "2024-02"
		}
		statements = nil
		page, err := s.ListPhotoAssets(t.Context(), req, nil)
		require.NoError(t, err, field)
		require.Equal(t, want, page.Total, field)
		require.Len(t, page.Items, int(want), field)
		var count, pages, edges int
		for _, sql := range statements {
			switch {
			case strings.Contains(sql, "MAX(id)") && strings.Contains(sql, "photo_location_index"):
				require.Contains(t, sql, "LIMIT (SELECT n+1")
				require.Equal(t, 1, strings.Count(sql, "COUNT("))
				continue
			case isPhotoCount(sql):
				count++
			case strings.HasPrefix(sql, "SELECT "+photoBrowseSelect):
				pages++
			case strings.HasPrefix(sql, "SELECT pl.sort_key"):
				edges++
			default:
				continue
			}
			plan := explainPlan(t, db, sql)
			require.True(t, strings.HasPrefix(plan, "SCAN r VIRTUAL TABLE INDEX"), "%s: %s", field, plan)
			require.NotContains(t, plan, "AUTOMATIC")
		}
		require.Equal(t, 1, count, field)
		require.Positive(t, pages, field)
		if field == "capture_time" {
			require.Equal(t, 2, pages)
			require.Positive(t, edges)
		}
	}
	queue := value
	queue.Syntax, queue.Text = "advanced", "xmp:pending"
	statements = nil
	_, err = s.ListPhotoAssets(t.Context(), PhotoBrowseRequest{Query: queue}, nil)
	require.NoError(t, err)
	require.Contains(t, strings.Join(statements, " "), "FROM photo_xmp_unsettled xq CROSS JOIN photo_assets a")
	pop, err := matchedPopulation(mustPhotoCompiled(t, s, value), "", nil)
	require.NoError(t, err)
	plan := explainPlan(t, db, pop.sql)
	require.Contains(t, plan, "SEARCH n USING INTEGER PRIMARY KEY")
	require.Contains(t, plan, "SCAN r VIRTUAL TABLE INDEX")
	for _, box := range []string{"-90,-180,90,180", "-85,-180,85,180"} {
		b, err := query.ParseGPSOperand(box)
		require.NoError(t, err)
		value.Filters.GPSBounds = &b
		statements = nil
		_, err = s.ListPhotoAssets(t.Context(), PhotoBrowseRequest{Query: value}, nil)
		require.NoError(t, err)
		for _, sql := range statements {
			if strings.HasPrefix(sql, "SELECT "+photoBrowseSelect) {
				require.False(t, strings.HasPrefix(explainPlan(t, db, sql), "SCAN r VIRTUAL TABLE INDEX"))
			}
		}
		sql := strings.Join(statements, " ")
		require.Equal(t, box != "-90,-180,90,180", strings.Contains(sql, "photo_location_rtree"))
		require.NotContains(t, sql, "a.display_file_id IN")
	}
}

func TestPhotoLocationCrossingSeek(t *testing.T) {
	s := newTestStore(t)
	locatedPhoto(t, s, "east.jpg", 0, 179.5)
	locatedPhoto(t, s, "west.jpg", 0, -179.5)
	locatedPhoto(t, s, "rounding.jpg", 0, 0)
	for i := range 8 {
		locatedPhoto(t, s, fmt.Sprintf("far-%d.jpg", i), 40, float64(i))
	}
	for _, tc := range []struct {
		box  string
		want int64
	}{
		{"-1,179,1,-179", 2},
		{"-1,0.00000000000000000000000000000000000000000000000001,1,-0.00000000000000000000000000000000000000000000000001", 2},
	} {
		bounds, err := query.ParseGPSOperand(tc.box)
		require.NoError(t, err)
		value := snapshotTestQuery(t, `{}`)
		value.Filters.GPSBounds = &bounds
		value.Sort = query.Sort{Field: "name", Direction: "asc"}
		compiled := mustPhotoCompiled(t, s, value)
		require.True(t, compiled.locationSeek.drive, tc.box)
		var statements []string
		recordPhotoStatements(t, s, func(sql string) { statements = append(statements, sql) })
		page, err := s.ListPhotoAssets(t.Context(), PhotoBrowseRequest{Query: value}, nil)
		require.NoError(t, err)
		require.Equal(t, tc.want, page.Total, tc.box)
		require.Len(t, page.Items, int(tc.want), tc.box)
		pages := 0
		for _, sql := range statements {
			if strings.HasPrefix(sql, "SELECT "+photoBrowseSelect) {
				pages++
				plan := explainPlan(t, s.db, sql)
				require.True(t, strings.HasPrefix(plan, "CO-ROUTINE r") || strings.HasPrefix(plan, "MATERIALIZE r"), plan)
				require.Contains(t, plan, "SCAN r VIRTUAL TABLE INDEX", plan)
				require.NotContains(t, plan, "SCAN a", plan)
			}
		}
		require.Positive(t, pages)
	}
}

func TestPhotoLocationVacuum(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	ctx := t.Context()
	first := locatedPhoto(t, s, "delete.jpg", 4, 5)
	locatedPhoto(t, s, "kept.jpg", 4, 5)
	locatedPhoto(t, s, "outside.jpg", 30, 40)
	requirePhotoLocations(t, s, 3)
	_, err := s.db.ExecContext(ctx, `DELETE FROM photo_technical_metadata WHERE generation_id=(SELECT generation_id FROM source_metadata_heads WHERE source_sha256=?)`, first.BlobHash)
	require.NoError(t, err)
	requirePhotoLocations(t, s, 2)
	// SQLite can preserve rowids for indexed tables. Force a renumbering
	// too, so this exercises the linkage on both supported builds.
	_, err = s.db.ExecContext(ctx, `UPDATE photo_technical_metadata SET rowid=rowid+100`)
	require.NoError(t, err)
	_, err = s.db.ExecContext(ctx, "VACUUM")
	require.NoError(t, err)
	var moved int
	require.NoError(t, s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM photo_technical_metadata p JOIN photo_location_index li USING(generation_id) WHERE p.rowid<>li.id`).Scan(&moved))
	require.Positive(t, moved)
	requirePhotoLocations(t, s, 2)
	page := browsePhotoPage(t, s, `{"filters":{"gps_bounds":{"south":"4","west":"5","north":"4","east":"5"}}}`)
	require.Len(t, page.Items, 1)
	require.Equal(t, "kept.jpg", page.Items[0].Name)
}

func TestPhotoLocationScopes(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	ctx := t.Context()
	first := locatedPhoto(t, s, "match.jpg", 4, 5, exifCapture("2023-04-05T10:00:00Z"))
	browsePhotoNode(t, s, "match-copy.jpg", first.BlobHash, "image/jpeg")
	hidden := locatedPhoto(t, s, "match-hidden.jpg", 4, 5)
	asset, err := s.PhotoAssetForNode(ctx, hidden.ID)
	require.NoError(t, err)
	require.NoError(t, s.SetupPhotoHidden(ctx, "correct"))
	_, err = s.SetPhotoAssetHidden(ctx, asset.ID, asset.Revision, true)
	require.NoError(t, err)
	token, _, err := s.UnlockPhotoHidden(ctx, "correct")
	require.NoError(t, err)
	ctx = WithPhotoHiddenToken(ctx, token)
	const raw = `{"filters":{"gps_bounds":{"south":"3","west":"4","north":"5","east":"6"}}}`
	_, err = s.CreateSavedQuery(ctx, "Nearby", "", SavedQueryKindQuery, []byte(raw))
	require.NoError(t, err)
	// First the exact path, then the same queries with enough unrelated
	// projections for the gate to select the R*Tree.
	var baseline [][]string
	for _, seek := range []bool{false, true} {
		if seek {
			locatedPhoto(t, s, "match-far.jpg", 40, 50)
			locatedPhoto(t, s, "match-further.jpg", 50, 60)
		}
		t.Run(fmt.Sprintf("seek=%t", seek), func(t *testing.T) {
			var statements []string
			recordPhotoStatements(t, s, func(sql string) {
				if !strings.Contains(sql, "MAX(id)") {
					statements = append(statements, sql)
				}
			})
			value := snapshotTestQuery(t, raw)
			var matches [][]string
			for _, kind := range []string{"visible", "hidden", "collapse", "facets", "rank", "cached", "stack", "selected"} {
				req := PhotoBrowseRequest{Query: value}
				want := int64(2)
				switch kind {
				case "hidden":
					req.Hidden = true
					want = 1
				case "collapse":
					req.Query.Filters.CollapseDuplicates = true
					want = 1
				case "facets":
					req.Facets = []string{"year"}
				case "rank", "cached":
					req.Query.Text = "match"
					req.Query.Sort = query.Sort{Field: "relevance", Direction: "desc"}
				case "stack":
					req.Stacks = true
					req.Query.Sort = query.Sort{Field: "capture_time", Direction: "desc"}
				case "selected":
					a, err := s.PhotoAssetForNode(ctx, first.ID)
					require.NoError(t, err)
					req.assetIDs = []string{a.ID}
					want = 1
				}
				statements = nil
				page, err := s.ListPhotoAssets(ctx, req, nil)
				require.NoError(t, err, kind)
				require.Equal(t, want, page.Total, kind)
				matches = append(matches, rowIDs(page.Items))
				for _, item := range page.Items {
					require.Equal(t, req.Hidden, item.NodeID == hidden.ID, kind)
				}
				sql := strings.Join(statements, " ")
				if kind == "cached" {
					require.Contains(t, sql, "json_each(?)")
					require.NotContains(t, sql, "FROM nodes_fts")
				} else {
					require.Equal(t, seek, strings.Contains(sql, "photo_location_rtree"), kind)
				}
				if kind == "facets" {
					require.Equal(t, want, *page.Facets[0].Total)
				}
			}
			statements = nil
			snap, err := s.MaterializeQuerySnapshot(ctx, SnapshotRequest{Photos: true, Query: value})
			require.NoError(t, err)
			require.Len(t, snap.Rows, 2)
			require.Equal(t, seek, strings.Contains(strings.Join(statements, " "), "photo_location_rtree"))
			remaining, err := photoSearchRemainder(ctx, s.db, value, query.Filters{}, false, "", CoverageSelection{})
			require.NoError(t, err)
			require.Equal(t, seek, strings.Contains(remaining.sql, "photo_location_rtree"))
			var count int
			require.NoError(t, s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+photoBrowseDisplayFrom+" WHERE "+photoBrowseLiveDisplay+" AND "+photoVisibilityPredicate(false)+" AND "+remaining.sql, remaining.args...).Scan(&count))
			require.Equal(t, 2, count)
			if seek {
				require.Equal(t, baseline, matches)
			} else {
				baseline = matches
			}
		})
	}
	require.Equal(t, int64(2), browsePhotoPage(t, s, `{"syntax":"advanced","text":"NOT saved:\"Nearby\""}`).Total)
	require.Equal(t, int64(3), browsePhotoPage(t, s, `{"syntax":"advanced","text":"saved:\"Nearby\" OR name:far"}`).Total)
}
