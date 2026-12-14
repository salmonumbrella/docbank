package processing

import (
	"bytes"
	"context"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/require"
	"go.kenn.io/docbank/document"
	"go.kenn.io/docbank/internal/store"
	"go.kenn.io/kit/pack"
	"go.kenn.io/kit/packstore"
)

func TestMemorySourceClose(t *testing.T) {
	t.Parallel()
	f := newPublicationFixture(t)
	c, n := writeCitationBlob(t, f, "# OK\nbody")
	b := citationReadBoundary{source: f.blobs, closeErr: io.ErrClosedPipe}
	got, err := readMemoryBlob(t.Context(), b, c.RenditionSHA256, n)
	require.ErrorIs(t, err, io.ErrClosedPipe)
	require.Nil(t, got)
}

func TestMemorySourceVerification(t *testing.T) {
	t.Parallel()
	f := newPublicationFixture(t)
	c, n := writeCitationBlob(t, f, strings.Repeat("a", 65536)+"suffix")
	for _, tc := range []struct {
		name       string
		size       int64
		wrap       func(io.Reader) io.Reader
		unverified bool
		cause      error
	}{
		{name: "stream size", size: n + 1, cause: packstore.ErrContentMismatch},
		{name: "truncated", size: n, cause: packstore.ErrContentMismatch,
			wrap: func(r io.Reader) io.Reader { return io.LimitReader(r, n-1) }},
		{name: "read failure", size: n, cause: io.ErrUnexpectedEOF,
			wrap: func(io.Reader) io.Reader { return iotest.ErrReader(io.ErrUnexpectedEOF) }},
		{name: "unverified", size: n, unverified: true, cause: pack.ErrVerificationIncomplete},
		{name: "corrupt suffix after stream verification", size: n, cause: packstore.ErrContentMismatch,
			wrap: func(r io.Reader) io.Reader {
				data, err := io.ReadAll(r)
				if err != nil {
					return iotest.ErrReader(err)
				}
				data[len(data)-1] ^= 1
				return bytes.NewReader(data)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := citationReadBoundary{source: f.blobs, wrap: tc.wrap, unverified: tc.unverified, closeErr: io.ErrClosedPipe}
			got, err := readMemoryBlob(t.Context(), b, c.RenditionSHA256, tc.size)
			require.Nil(t, got)
			require.ErrorIs(t, err, io.ErrClosedPipe, "even an unsuccessful read must close")
			require.ErrorIs(t, err, tc.cause)
		})
	}
	s := &instrumentedVerifiedStream{reader: strings.NewReader(strings.Repeat("a", int(n)+100))}
	got, err := readMemoryBlob(t.Context(), instrumentedVerifiedSource{stream: s, size: n}, c.RenditionSHA256, n)
	require.Error(t, err)
	require.Nil(t, got)
	require.Equal(t, int(n)+1, s.bytesRead)
	require.True(t, s.closed)
}

func TestMemorySourceLimits(t *testing.T) {
	t.Parallel()
	f := newPublicationFixture(t)
	for _, size := range []int{0, document.MaxTextNavigationBytes} {
		text := strings.Repeat("x", size)
		c, n := writeCitationBlob(t, f, text)
		got, err := readMemoryBlob(t.Context(), f.blobs, c.RenditionSHA256, n)
		require.NoError(t, err)
		require.Equal(t, text, string(got))
	}
	hash := strings.Repeat("a", 64)
	for _, size := range []int64{-1, document.MaxTextNavigationBytes + 1} {
		got, err := readMemoryBlob(t.Context(), nil, hash, size)
		require.ErrorIs(t, err, ErrMemoryLimit)
		require.Nil(t, got)
	}
	for _, invalid := range []string{strings.ToUpper(hash), hash[1:], strings.Repeat("z", 64)} {
		got, err := readMemoryBlob(t.Context(), nil, invalid, 0)
		require.Error(t, err)
		require.Nil(t, got)
	}
}

func TestMemorySourceExactVersion(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newPublicationFixture(t)
	svc, err := NewService(ctx, ServiceConfig{Catalog: f.catalog, Blobs: f.blobs, Gate: newTestOperationGate(),
		SpoolDirectory: filepath.Join(t.TempDir(), "spool")})
	require.NoError(t, err)
	t.Cleanup(svc.Stop)
	const original = "\ufeff# A\r\n\xff"
	r, err := f.blobs.WriteDetailedContext(ctx, strings.NewReader(original))
	require.NoError(t, err)
	node, err := f.catalog.CreateFile(ctx, f.catalog.RootID(), "note.md", r.Hash, r.Size,
		"text/markdown", processingBlobPhysical(t, r))
	require.NoError(t, err)
	obs := store.MemoryObservation{VaultID: f.catalog.VaultID(), NodeID: node.ID,
		ContentVersionID: node.CurrentVersionID, SHA256: r.Hash, Size: r.Size}
	other, err := f.blobs.WriteDetailedContext(ctx, strings.NewReader("new version"))
	require.NoError(t, err)
	_, _, err = f.catalog.ReplaceContent(ctx, node.ID, store.UnconditionalRev, other.Hash, other.Size,
		"text/markdown", processingBlobPhysical(t, other))
	require.NoError(t, err)
	got, err := svc.ReadMemorySource(ctx, obs)
	require.NoError(t, err)
	require.Equal(t, []byte(original), got, "raw reads preserve even invalid UTF-8")
	whole, err := (MemoryMarkdown{Raw: got}).Section(nil, nil)
	require.NoError(t, err)
	require.Equal(t, MemorySpan{0, len(original)}, whole)
	for name, alter := range map[string]func(*store.MemoryObservation){
		"vault":     func(o *store.MemoryObservation) { o.VaultID = "another-vault" },
		"node":      func(o *store.MemoryObservation) { o.NodeID = f.catalog.RootID() },
		"version":   func(o *store.MemoryObservation) { o.ContentVersionID = f.versionID },
		"size":      func(o *store.MemoryObservation) { o.Size++ },
		"digest":    func(o *store.MemoryObservation) { o.SHA256 = other.Hash },
		"uppercase": func(o *store.MemoryObservation) { o.SHA256 = strings.ToUpper(o.SHA256) },
	} {
		t.Run(name, func(t *testing.T) {
			bad := obs
			alter(&bad)
			got, err := svc.ReadMemorySource(t.Context(), bad)
			require.ErrorIs(t, err, store.ErrMemoryUnavailable)
			require.Nil(t, got)
		})
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	got, err = svc.ReadMemorySource(canceled, obs)
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, got)

	// Returning to the original bytes must not revive a pruned UUID.
	_, latest, err := f.catalog.ReplaceContent(ctx, node.ID, store.UnconditionalRev, r.Hash, r.Size, "text/markdown")
	require.NoError(t, err)
	require.NotEqual(t, obs.ContentVersionID, latest.ID)
	_, err = f.catalog.PruneContentVersions(ctx, node.ID, store.UnconditionalRev,
		store.VersionPruneSelector{VersionIDs: []string{obs.ContentVersionID}}, true)
	require.NoError(t, err)
	got, err = svc.ReadMemorySource(ctx, obs)
	require.ErrorIs(t, err, store.ErrMemoryUnavailable)
	require.Nil(t, got)

	obs.ContentVersionID = latest.ID
	_, _, err = f.catalog.Trash(ctx, node.ID, store.UnconditionalRev)
	require.NoError(t, err)
	got, err = svc.ReadMemorySource(ctx, obs)
	require.ErrorIs(t, err, store.ErrMemoryUnavailable)
	require.Nil(t, got)
}
