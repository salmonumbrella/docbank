package store

import (
	"context"
	"fmt"
)

// MemoryPresenceCandidates counts durable active sources, including those
// not yet in a restarted watcher's cache. This read never changes presence.
func (s *Store) MemoryPresenceCandidates(ctx context.Context, watch string, scan WatchPresenceScan) (int, []string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT w.source_ref FROM watch_sources w
 JOIN memory_sources m ON m.watch_name=w.watch_name AND m.source_ref=w.source_ref
 WHERE w.watch_name=$1 AND NOT EXISTS (SELECT 1 FROM watch_source_absences a
 WHERE a.watch_name=w.watch_name AND a.source_ref=w.source_ref)`, storedString(s.postgresSchema != "", watch))
	if err != nil {
		return 0, nil, fmt.Errorf("reading Memory presence: %w", err)
	}
	defer func() { _ = rows.Close() }()
	evidence := newWatchPresenceEvidence(scan)
	var gone []string
	live := 0
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return 0, nil, err
		}
		if scan.Excluded != nil && scan.Excluded(ref) {
			continue
		}
		live++
		if _, absent := evidence.state(ref); absent {
			gone = append(gone, ref)
		}
	}
	return live, gone, rows.Err()
}

// MemorySourceRetired distinguishes a blocked, previously absent path from
// unrelated unavailable evidence. SyncMemoryContent enforces the mark again.
func (s *Store) MemorySourceRetired(ctx context.Context, watch, ref string) (bool, error) {
	var absent bool
	pg := s.postgresSchema != ""
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM watch_source_absences WHERE watch_name=$1 AND source_ref=$2)`, storedString(pg, watch), storedString(pg, ref)).Scan(&absent)
	if err != nil {
		return false, fmt.Errorf("checking Memory source retirement: %w", err)
	}
	return absent, nil
}
