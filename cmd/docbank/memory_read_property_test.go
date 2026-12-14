//go:build !darwin || arm64

package main

import (
	"bytes"
	"encoding/base64"
	"testing"

	"go.kenn.io/docbank/internal/api"
	"hegel.dev/go/hegel"
)

// A page can split a UTF-8 sequence, and whole-file reads can be binary.
func TestMemoryReadCLIRawProperty(t *testing.T) {
	hegel.Test(t, func(ht *hegel.T) {
		data := hegel.Draw(ht, hegel.Binary(0, 1024))
		var stdout, stderr bytes.Buffer
		page := api.MemoryReadPage{DataBase64: base64.StdEncoding.EncodeToString(data)}
		if err := writeMemoryReadPage(&stdout, &stderr, page, true, false); err != nil {
			ht.Fatal(err)
		}
		if !bytes.Equal(data, stdout.Bytes()) || stderr.Len() == 0 {
			ht.Fatal("raw bytes must stay separate from diagnostics")
		}
	}, hegel.WithDatabase(t.TempDir()))
}
