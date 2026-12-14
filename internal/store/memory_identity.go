package store

import (
	"context"
	"database/sql"
)

// CheckMemoryIdentity binds a confined read to the native file observed at
// acceptance. A later occupant may reproduce every byte of the original.
func (s *Store) CheckMemoryIdentity(ctx context.Context, scope MemoryScope, want MemoryObservation, identity string) error {
	if identity == "" || scope.Eligible == nil || !scope.Eligible(want.Path) || want.CollectionID != scope.CollectionID || want.VaultID != scope.VaultID || validateMemoryObservation(want) != nil {
		return ErrNotFound
	}
	return s.withReadTx(ctx, func(tx *sql.Tx) error {
		if err := s.checkMemoryReadScope(ctx, tx, scope); err != nil {
			return err
		}
		cursor, err := watchSourceTx(ctx, tx, scope.WatchName, want.Path, s.postgresSchema != "")
		if err != nil {
			return err
		}
		got, witness, err := s.memoryCaptureCursorTx(ctx, tx, scope.WatchName, want.Path, scope.CollectionID, cursor)
		if err != nil {
			return err
		}
		if !got.Equal(want) || witness.digest != identity {
			return ErrMemoryStale
		}
		return nil
	})
}
