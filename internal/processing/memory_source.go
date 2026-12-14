package processing

import (
	"context"
	"errors"
	"fmt"
	"io"

	"go.kenn.io/docbank/document"
	"go.kenn.io/docbank/internal/canonical"
	"go.kenn.io/docbank/internal/store"
	"go.kenn.io/kit/pack"
	"go.kenn.io/kit/packstore"
)

// ReadMemorySource returns verified original bytes for an already authorized
// observation. The caller owns collection and path authorization and must
// recheck it before publishing results. Parsing happens outside the capture.
func (service *Service) ReadMemorySource(ctx context.Context, obs store.MemoryObservation) ([]byte, error) {
	var raw []byte
	err := service.gate.CaptureContext(ctx, func() error {
		if obs.VaultID != service.catalog.VaultID() {
			return store.ErrMemoryUnavailable
		}
		view, err := service.catalog.ContentVersionViewByID(ctx, obs.NodeID, obs.ContentVersionID)
		if errors.Is(err, store.ErrNotFound) {
			return store.ErrMemoryUnavailable
		}
		if err != nil {
			return err
		}
		v := view.Version
		if view.Node.TrashedAt != nil || view.Node.ID != obs.NodeID || v.NodeID != obs.NodeID ||
			v.ID != obs.ContentVersionID || v.Size != obs.Size || v.BlobHash != obs.SHA256 {
			return store.ErrMemoryUnavailable
		}
		raw, err = readMemoryBlob(ctx, service.blobs, v.BlobHash, v.Size)
		return err
	})
	if err != nil {
		return nil, err
	}
	return raw, nil
}

func readMemoryBlob(ctx context.Context, blobs verifiedBlobReader, hash string, size int64) ([]byte, error) {
	if size < 0 || size > document.MaxTextNavigationBytes {
		return nil, ErrMemoryLimit
	}
	if !canonical.IsSHA256Hex(hash) {
		return nil, store.ErrMemoryUnavailable
	}
	stream, actualSize, err := blobs.OpenStreamContext(ctx, hash)
	if err != nil {
		return nil, fmt.Errorf("opening Memory source: %w", err)
	}
	if actualSize != size {
		return nil, errors.Join(packstore.ErrContentMismatch, stream.Close(), ctx.Err())
	}
	raw, readErr := io.ReadAll(io.LimitReader(&contextReader{ctx: ctx, reader: stream}, size+1))
	if readErr == nil {
		switch {
		case int64(len(raw)) != size || sha256HexBytes(raw) != hash:
			readErr = packstore.ErrContentMismatch
		case !stream.Verified():
			readErr = pack.ErrVerificationIncomplete
		}
	}
	if err := errors.Join(readErr, stream.Close(), ctx.Err()); err != nil {
		return nil, fmt.Errorf("verifying Memory source: %w", err)
	}
	return raw, nil
}
