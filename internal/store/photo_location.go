package store

import (
	"context"
	"fmt"
	"strconv"

	"go.kenn.io/docbank/internal/query"
)

// Bounds have already passed query.NormalizeGPSBounds.
type photoBounds struct{ south, west, north, east float64 }

func parsePhotoBounds(b query.GPSBounds) photoBounds {
	number := func(s string) float64 {
		n, _ := strconv.ParseFloat(s, 64)
		return n
	}
	return photoBounds{number(b.South), number(b.West), number(b.North), number(b.East)}
}

const photoLocationOverlap = `r.max_latitude>=? AND r.min_latitude<=? AND r.max_longitude>=? AND r.min_longitude<=?`

const photoLocationJoin = `
 CROSS JOIN photo_location_index li ON li.id=r.id
 CROSS JOIN photo_technical_metadata p ON p.generation_id=li.generation_id`

const photoMetadataDisplay = `
 CROSS JOIN content_versions v ON v.blob_hash=h.source_sha256
 CROSS JOIN nodes n ON n.id=v.node_id AND n.current_version_id=v.version_id
 CROSS JOIN photo_files f ON f.node_id=n.id
 CROSS JOIN photo_assets a ON a.asset_id=f.asset_id AND a.display_file_id=f.file_id`

type photoLocationSeek struct {
	from   string
	filter compiledQueryFragment
	drive  bool
}

// Both spatial indexes can return points just outside the box. Only the
// double-precision test on the active display projection decides membership.
func (r queryResolver) photoLocationSeek(ctx context.Context, b photoBounds) (photoLocationSeek, error) {
	if b.south <= -90 && b.north >= 90 && b.west <= -180 && b.east >= 180 {
		return photoLocationSeek{}, nil
	}
	seek := photoLocationSeek{}
	if r.postgres {
		const contains = `point(p.longitude,p.latitude) <@ box(point(?,?),point(?,?))`
		// Put the point predicate on the page's own projection as well.
		// A sort can otherwise put the semi-join after every display lookup.
		seek.drive = true
		seek.from = `photo_technical_metadata p`
		seek.filter = compiledQueryFragment{sql: contains, args: []any{b.west, b.south, b.east, b.north}}
		if b.west > b.east {
			seek.filter = compiledQueryFragment{sql: `(` + contains + ` OR ` + contains + `)`, args: []any{b.west, b.south, 180.0, b.north, -180.0, b.south, b.east, b.north}}
		}
	} else {
		candidates := b.sqliteLocationCandidates()
		// MAX uses the integer key. Gaps after deletes can make the gate
		// more permissive, but can never remove a match.
		var narrow bool
		err := r.q.QueryRowContext(ctx, `WITH half AS MATERIALIZED (SELECT COALESCE(MAX(id),0)/2 AS n FROM photo_location_index)
 SELECT (SELECT COUNT(*) FROM (`+candidates.sql+` LIMIT (SELECT n+1 FROM half))) <= (SELECT n FROM half)`, candidates.args...).Scan(&narrow)
		if err != nil {
			return photoLocationSeek{}, fmt.Errorf("checking photo location range: %w", err)
		}
		if !narrow {
			return photoLocationSeek{}, nil
		}
		seek.drive = true
		seek.from = `photo_location_rtree r` + photoLocationJoin
		seek.filter = compiledQueryFragment{sql: photoLocationOverlap, args: candidates.args}
		if b.west > b.east {
			seek.from = `(` + candidates.sql + `) r` + photoLocationJoin
			seek.filter.sql = `1=1`
		}
	}
	seek.from = photoJoins(seek.from+`
 CROSS JOIN source_metadata_heads h ON h.generation_id=p.generation_id`+photoMetadataDisplay, r.postgres)
	return seek, nil
}

func (b photoBounds) sqliteLocationCandidates() compiledQueryFragment {
	const box = `SELECT r.id FROM photo_location_rtree r WHERE ` + photoLocationOverlap
	// Compare at R*Tree precision, including points so close to zero
	// that a float32 endpoint underflows. The exact test keeps float64.
	south, north := float32(b.south), float32(b.north)
	west, east := float32(b.west), float32(b.east)
	if b.west > b.east {
		// Rounded R*Tree boxes can overlap both ranges, even for a
		// nonzero gap. Deduplicate before driving counts and pages.
		return compiledQueryFragment{sql: box + ` UNION ` + box, args: []any{south, north, west, 180.0, south, north, -180.0, east}}
	}
	return compiledQueryFragment{sql: box, args: []any{south, north, west, east}}
}
