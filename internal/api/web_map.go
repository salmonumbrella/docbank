package api

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"strconv"

	"go.kenn.io/docbank/internal/blob"
	"go.kenn.io/docbank/internal/store"
)

func mapOutline(w http.ResponseWriter, _ *http.Request) {
	data, err := store.CountryOutline()
	if err != nil {
		writeError(w, NewError(http.StatusInternalServerError, "map_outline_unavailable", "The offline map outline could not be loaded."))
		return
	}
	w.Header().Set("Content-Type", "application/geo+json")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.Header().Add("Vary", "X-Api-Key, Authorization, "+WebSessionHeader)
	_, _ = w.Write(data)
}

// mapArchive never accepts a path from the browser. Only serve a bounded
// range of a local PMTiles v3 vector archive, even for a very large planet file.
func mapArchive(path string) http.HandlerFunc {
	unavailable := NewError(http.StatusBadGateway, "map_tile_unavailable", "Check pmtiles_path and the local PMTiles vector archive.")
	return func(w http.ResponseWriter, r *http.Request) {
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			writeError(w, unavailable)
			return
		}
		file, err := blob.OpenNoFollow(path)
		if err != nil {
			writeError(w, unavailable)
			return
		}
		defer func() { _ = file.Close() }()
		info, err = file.Stat()
		if err != nil || !info.Mode().IsRegular() {
			writeError(w, unavailable)
			return
		}
		// https://github.com/protomaps/PMTiles/blob/main/spec/v3/spec.md#3-header
		var header [127]byte
		if _, err := file.ReadAt(header[:], 0); err != nil || !bytes.Equal(header[:8], []byte("PMTiles\x03")) || header[99] != 1 {
			writeError(w, unavailable)
			return
		}
		size := info.Size()
		start, end, err := parseByteRange(r.Header.Get("Range"), size)
		if err != nil || len(r.Header.Values("Range")) != 1 || end-start > 16<<20 {
			w.Header().Set("Content-Range", "bytes */"+strconv.FormatInt(size, 10))
			writeError(w, NewError(http.StatusRequestedRangeNotSatisfiable, "invalid_map_range", "Request a single map range of at most 16 MiB."))
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("Content-Type", "application/vnd.pmtiles")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Length", strconv.FormatInt(end-start, 10))
		w.Header().Set("Content-Range", "bytes "+strconv.FormatInt(start, 10)+"-"+strconv.FormatInt(end-1, 10)+"/"+strconv.FormatInt(size, 10))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = io.Copy(w, io.NewSectionReader(file, start, end-start))
	}
}
