package store

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"slices"

	"go.kenn.io/docbank/document"
)

// PhotoTimelineCover identifies the display preview for a local YYYY or YYYY-MM.
type PhotoTimelineCover struct {
	Period       string `json:"period" pattern:"^[0-9]{4}(-[0-9]{2})?$"`
	AssetID      string `json:"asset_id" format:"uuid"`
	GenerationID string `json:"generation_id" pattern:"^[0-9a-f]{64}$"`
	Rotation     int    `json:"rotation" enum:"0,90,180,270"`
}

// PhotoTimelineCovers omits periods without ready previews. A failed read
// returns no partial winners, even when the counts succeeded.
type PhotoTimelineCovers struct {
	Available bool                 `json:"available"`
	Reason    string               `json:"reason,omitempty" enum:"read_failed,time_budget_exceeded,size_budget_exceeded"`
	Items     []PhotoTimelineCover `json:"items"`
}

const readyPhotoCoverJoin = `visual_preview_generations g ON g.content_version_id=v.version_id AND g.source_sha256=v.blob_hash
 AND g.state='ready' AND g.output_blob_hash IS NOT NULL`

// Compare display files lexicographically. Camera metadata and the grid edge
// are independent hints, never stronger than a user's flag or rating.
const photoCoverOrder = `flag_rank, rating DESC, camera_rank, edge_rank, sort_key DESC, asset_id ASC`

// PhotoTimelineCovers runs after CreateFacets has committed. A cancelled
// statement must not abort the transaction that produced the counts.
func (s *QuerySnapshotService) PhotoTimelineCovers(ctx context.Context, counts SnapshotProjection) PhotoTimelineCovers {
	ctx, cancel := context.WithTimeout(ctx, querySnapshotFacetTimeout)
	defer cancel()
	return s.store.photoTimelineCovers(ctx, counts, 4<<20)
}

func (s *Store) photoTimelineCovers(ctx context.Context, counts SnapshotProjection, budget int) PhotoTimelineCovers {
	result := PhotoTimelineCovers{Available: true, Items: []PhotoTimelineCover{}}
	header, _ := json.Marshal(result)
	budget -= len(header)
	err := s.withLexicalGenerationRead(ctx, func(q metadataQuerier, generation LexicalGeneration) error {
		// The counts lease has ended. Re-pin the same generation and resolve
		// references again before rebuilding the capture-day scope.
		if generation.ID != counts.Generation.GenerationID {
			return ErrStaleRevision
		}
		compiler := queryCompiler{photoDisplayMetadata: true, photoMetadataSet: true}
		compiled, err := compiler.compile(ctx, counts.Query, queryResolver{q: q, postgres: s.postgresSchema != ""})
		if err != nil {
			return err
		}
		if !slices.Equal(compiled.Dependencies, counts.Dependencies) {
			return ErrStaleRevision
		}
		match, err := photoBrowseMatch(compiled, generation.ID, counts.Coverage)
		if err != nil {
			return err
		}
		recipe, err := document.BuiltInVisualPreviewRecipe("grid")
		if err != nil {
			return err
		}
		_, fingerprint, err := document.MarshalVisualPreviewRecipeV1(recipe)
		if err != nil {
			return err
		}
		// A year's best ready preview must also win its own month.
		edge := recipe.MaxEdgePixels
		statement, args, err := bindQueryPopulationForBackend(compiledQueryFragment{
			sql: `SELECT month_key, asset_id, generation_id, rotation,
 ROW_NUMBER() OVER (PARTITION BY substr(month_key,1,4) ORDER BY ` + photoCoverOrder + `) year_rank
 FROM (
 SELECT *, ROW_NUMBER() OVER (PARTITION BY month_key ORDER BY ` + photoCoverOrder + `) month_rank
 FROM (
 SELECT substr(pl.day,1,7) month_key, a.asset_id, g.generation_id, f.rotation,
 CASE f.flag WHEN 'pick' THEN 0 WHEN 'reject' THEN 2 ELSE 1 END flag_rank,
 f.rating, CASE WHEN length(p.camera_make)>0 OR length(p.camera_model)>0 THEN 0 ELSE 1 END camera_rank,
 CASE WHEN g.output_width>=? OR g.output_height>=? THEN 0 ELSE 1 END edge_rank, pl.sort_key
 FROM ` + photoJoins(photoBrowseDisplayFrom+" CROSS JOIN "+readyPhotoCoverJoin, compiled.postgres) + `
 WHERE pl.day<>'' AND g.recipe_fingerprint=? AND ` + photoBrowseLiveDisplay + ` AND ` + photoVisibilityPredicate(false) + ` AND ` + match.sql + `
 ) scored
 ) ranked WHERE month_rank=1 ORDER BY month_key DESC`,
			args: append([]any{edge, edge, fingerprint}, match.args...), relations: match.relations,
		}, counts.Coverage, generation.ID, compiled.postgres)
		if err != nil {
			return err
		}
		return queryRows(ctx, q, bindCompiledRead(statement, compiled.postgres), args, func(rows *sql.Rows) error {
			var cover PhotoTimelineCover
			var rank int64
			if err := rows.Scan(&cover.Period, &cover.AssetID, &cover.GenerationID, &cover.Rotation, &rank); err != nil {
				return err
			}
			if len(cover.Period) != 7 {
				return errors.New("invalid timeline month")
			}
			start := len(result.Items)
			result.Items = append(result.Items, cover)
			if rank == 1 {
				cover.Period = cover.Period[:4]
				result.Items = append(result.Items, cover)
			}
			// Charge each item plus its separator as we go, bounding memory.
			for _, item := range result.Items[start:] {
				encoded, err := json.Marshal(item)
				if err != nil {
					return err
				}
				budget -= len(encoded) + 1
			}
			if budget < 0 {
				return ErrQuerySnapshotTooLarge
			}
			return nil
		})
	})
	if err == nil {
		return result
	}
	reason := "read_failed"
	if ctx.Err() != nil {
		reason = "time_budget_exceeded"
	} else if errors.Is(err, ErrQuerySnapshotTooLarge) {
		reason = "size_budget_exceeded"
	}
	return PhotoTimelineCovers{Reason: reason, Items: []PhotoTimelineCover{}}
}
