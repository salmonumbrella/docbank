package main

import (
	"bufio"
	"bytes"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/home"
	"go.kenn.io/docbank/internal/store"
)

func startLocalPhotoSidecar(t *testing.T) func() {
	t.Helper()
	var stopSidecar func()
	if os.Getenv("DOCBANK_TEST_LITERT_OWN") == "1" {
		gate, python, model := os.Getenv("DOCBANK_TEST_LITERT_GATE"), os.Getenv("DOCBANK_TEST_LITERT_PYTHON"), os.Getenv("DOCBANK_TEST_LITERT_MODEL")
		require.NotEmpty(t, gate)
		require.NotEmpty(t, python)
		require.NotEmpty(t, model)
		// The opt-in test operator supplies trusted executable paths; arguments are passed directly, without a shell.
		cmd := exec.CommandContext(t.Context(), gate, "/usr/bin/sandbox-exec", "-f", "../../deploy/litert-embedding/offline.sb", python, "../../deploy/litert-embedding/server.py", "--config", "../../deploy/litert-embedding/docbank-photos.toml", "--profile", "images", "--model", model, "--state-dir", filepath.Join(t.TempDir(), "state")) //nolint:gosec // G702: trusted opt-in test paths, no shell.
		stdout, e := cmd.StdoutPipe()
		require.NoError(t, e)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		require.NoError(t, cmd.Start())
		stopSidecar = sync.OnceFunc(func() { _ = cmd.Process.Signal(os.Interrupt); _ = cmd.Wait() })
		t.Cleanup(stopSidecar)
		scanner := bufio.NewScanner(stdout)
		ready := false
		for scanner.Scan() {
			if scanner.Text() == "ready" {
				ready = true
				break
			}
		}
		require.NoError(t, scanner.Err())
		require.True(t, ready, "sidecar failed before readiness: %s", stderr.String())
	}
	return stopSidecar
}

func TestLocalPhotoSyntheticDaemon(t *testing.T) {
	if os.Getenv("DOCBANK_TEST_LITERT_LIVE") != "1" {
		t.Skip("requires pinned local sidecar")
	}
	root := t.TempDir()
	data, err := os.ReadFile("../../deploy/litert-embedding/docbank-photos.toml")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(root, "config.toml"), data, 0600))
	t.Setenv("DOCBANK_HOME", root)
	t.Setenv("DOCBANK_API_KEY", "synthetic-daemon-key")
	t.Setenv("DOCBANK_API_PORT", "0")
	t.Setenv("DOCBANK_PHOTO_LOCAL_TOKEN", "synthetic-token")
	stopSidecar := startLocalPhotoSidecar(t)
	stop := startServe(t)
	rec := waitForDaemon(t, root)
	source := filepath.Join(t.TempDir(), "synthetic-apple.jpg")
	require.NoError(t, os.WriteFile(source, photoDrawing(0, 0), 0600))
	output, err := runCLI(t, "photos", "import", filepath.Dir(source), "/", "--json")
	require.NoError(t, err, output)
	settleDaemon(t)
	query := func(mode, text string) api.PhotoBrowsePage {
		body := bytes.NewBufferString(fmt.Sprintf(`{"query":{"mode":%q,"text":%q},"page_size":10}`, mode, text))
		req, e := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+rec.Address+"/api/v1/photos/assets/query", body)
		require.NoError(t, e)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Api-Key", "synthetic-daemon-key")
		res, e := http.DefaultClient.Do(req)
		require.NoError(t, e)
		defer func() { require.NoError(t, res.Body.Close()) }()
		raw, e := io.ReadAll(res.Body)
		require.NoError(t, e)
		require.Equal(t, http.StatusOK, res.StatusCode, string(raw))
		var page api.PhotoBrowsePage
		require.NoError(t, json.Unmarshal(raw, &page))
		return page
	}
	page := query("semantic", "red apple")
	wakeDaemon(t)
	settleDaemon(t)
	require.Equal(t, "similarity_floor_unset", page.FallbackReason)
	// Only the disposable copy sets a permissive floor, to reach consent logic.
	testConfig := strings.Replace(string(data), "request_timeout = \"90s\"", "request_timeout = \"90s\"\nmin_query_similarity = -1.0", 1)
	require.NotEqual(t, string(data), testConfig)
	stop()
	require.NoError(t, os.WriteFile(filepath.Join(root, "config.toml"), []byte(testConfig), 0600))
	stop = startServe(t)
	rec = waitForDaemon(t, root)
	page = query("semantic", "red apple")
	require.Equal(t, "consent_required", page.FallbackReason)
	stop()
	require.NoError(t, os.WriteFile(filepath.Join(root, "config.toml"), data, 0600))
	stop = startServe(t)
	rec = waitForDaemon(t, root)
	wakeDaemon(t)
	settleDaemon(t)
	output, err = runCLI(t, "processing", "plan", "/synthetic-apple.jpg", "--profile", "photos", "--json")
	require.NoError(t, err, output)
	var plan api.ProcessingPlan
	require.NoError(t, json.Unmarshal([]byte(output), &plan))
	require.Empty(t, plan.RenditionIneligibleReason)
	require.True(t, plan.ConsentRequired)
	output, err = runCLI(t, "processing", "build", "/synthetic-apple.jpg", "--profile", "photos", "--plan-fingerprint", plan.Fingerprint, "--consent", "--json")
	require.NoError(t, err, output)
	settleDaemon(t)
	page = query("semantic", "red apple")
	require.Equal(t, "similarity_floor_unset", page.FallbackReason)
	stop()
	catalog, err := store.Open(t.Context(), (home.Layout{Root: root}).DBPath())
	require.NoError(t, err)

	spaces, err := catalog.ListVectorIndexSpaces(t.Context())
	require.NoError(t, err)
	require.NotEmpty(t, spaces)
	count := 0
	for _, space := range spaces {
		src, e := catalog.CaptureVectorIndexSource(t.Context(), space)
		require.NoError(t, e)
		count += len(src.Members)
	}
	require.GreaterOrEqual(t, count, 1, "consented image vectors must be published")
	require.NoError(t, catalog.Close())
	// A deliberately permissive, disposable operator value checks route wiring;
	// it is not a calibrated threshold and never enters the shipped config.
	require.NoError(t, os.WriteFile(filepath.Join(root, "config.toml"), []byte(testConfig), 0600))
	stop = startServe(t)
	rec = waitForDaemon(t, root)
	settleDaemon(t)
	for _, mode := range []string{"semantic", "hybrid"} {
		page = query(mode, "red apple")
		require.Equal(t, mode, page.ActualMode)
		require.Empty(t, page.FallbackReason)
		require.NotEmpty(t, page.Items)
		require.Equal(t, "synthetic-apple.jpg", page.Items[0].Name)
	}
	// A second disposable extreme floor forces vector scores below the cutoff;
	// Hybrid must still keep an independently matching filename.
	stop()
	highFloor := strings.Replace(testConfig, "min_query_similarity = -1.0", "min_query_similarity = 1.0", 1)
	require.NoError(t, os.WriteFile(filepath.Join(root, "config.toml"), []byte(highFloor), 0600))
	stop = startServe(t)
	rec = waitForDaemon(t, root)
	settleDaemon(t)
	page = query("hybrid", "apple")
	require.Equal(t, "hybrid", page.ActualMode)
	require.NotEmpty(t, page.Items)
	require.Equal(t, "synthetic-apple.jpg", page.Items[0].Name)
	if stopSidecar != nil {
		stopSidecar()
		page = query("semantic", "red apple")
		require.Equal(t, "provider_unavailable", page.FallbackReason)
		require.Equal(t, "lexical", page.ActualMode)
		// The daemon remains available after the provider exits.
		waitForDaemon(t, root)
	}
	stop()
}

func TestLocalPhotoColdImport(t *testing.T) {
	if os.Getenv("DOCBANK_TEST_LITERT_LIVE") != "1" {
		t.Skip("requires pinned local sidecar")
	}
	root := t.TempDir()
	data, err := os.ReadFile("../../deploy/litert-embedding/docbank-photos.toml")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(root, "config.toml"), data, 0600))
	t.Setenv("DOCBANK_HOME", root)
	t.Setenv("DOCBANK_API_KEY", "synthetic-daemon-key")
	t.Setenv("DOCBANK_API_PORT", "0")
	t.Setenv("DOCBANK_PHOTO_LOCAL_TOKEN", "synthetic-token")
	startLocalPhotoSidecar(t)
	stop := startServe(t)
	rec := waitForDaemon(t, root)
	dir := t.TempDir()
	names := []string{"apple.jpg", "car.jpg", "tree.jpg"}
	for i, name := range names {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), photoDrawing(i, 0), 0600))
	}
	output, err := runCLI(t, "photos", "import", dir, "/", "--json")
	require.NoError(t, err, output)
	var operation api.StorageOperation
	require.NoError(t, json.Unmarshal([]byte(output), &operation))
	// The test supervisor drives parked workers deterministically; operators
	// leave the daemon running while import and preview work completes.
	wakeDaemon(t)
	settleDaemon(t)
	output, err = runCLI(t, "jobs", "show", operation.ID, "--json")
	require.NoError(t, err, output)
	require.NoError(t, json.Unmarshal([]byte(output), &operation))
	require.Equal(t, "completed", operation.State)
	require.NotNil(t, operation.Receipt)
	ready := false
	for range 10 {
		req, e := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+rec.Address+"/api/v1/photos/assets/query", strings.NewReader(`{"query":{"mode":"lexical","text":""},"page_size":10}`))
		require.NoError(t, e)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Api-Key", "synthetic-daemon-key")
		response, e := http.DefaultClient.Do(req)
		require.NoError(t, e)
		raw, e := io.ReadAll(response.Body)
		require.NoError(t, e)
		require.NoError(t, response.Body.Close())
		require.Equal(t, http.StatusOK, response.StatusCode, string(raw))
		var page api.PhotoBrowsePage
		require.NoError(t, json.Unmarshal(raw, &page))
		ready = len(page.Items) == 3
		for _, row := range page.Items {
			ready = ready && row.Previews.Grid.State == "ready"
		}
		if ready {
			break
		}
		wakeDaemon(t)
		settleDaemon(t)
	}
	require.True(t, ready, "grid previews must be ready before reviewed builds")
	build := func(name string) {
		output, err = runCLI(t, "processing", "plan", "/"+name, "--profile", "photos", "--json")
		require.NoError(t, err, output)
		var plan api.ProcessingPlan
		require.NoError(t, json.Unmarshal([]byte(output), &plan))
		require.Empty(t, plan.RenditionIneligibleReason)
		output, err = runCLI(t, "processing", "build", "/"+name, "--profile", "photos", "--plan-fingerprint", plan.Fingerprint, "--consent", "--json")
		require.NoError(t, err, output)
	}
	build(names[0])
	// Stop before the normal reconciliation pass so the first reviewed build's
	// immediate publication is measured separately from later startup work.
	stop()
	countVectors := func() (int, int) {
		catalog, e := store.Open(t.Context(), (home.Layout{Root: root}).DBPath())
		require.NoError(t, e)
		defer func() { require.NoError(t, catalog.Close()) }()
		spaces, e := catalog.ListVectorIndexSpaces(t.Context())
		require.NoError(t, e)
		count := 0
		ids := make(map[string]struct{})
		for _, space := range spaces {
			src, e := catalog.CaptureVectorIndexSource(t.Context(), space)
			require.NoError(t, e)
			count += len(src.Members)
			for _, member := range src.Members {
				ids[member.EmbeddingSetID] = struct{}{}
			}
		}
		return count, len(ids)
	}
	immediate, _ := countVectors()
	require.GreaterOrEqual(t, immediate, 1, "first reviewed build must publish a vector")
	// A restart triggers the existing startup reconciliation. This is test
	// evidence for durable state, not an operator recovery requirement.
	stop = startServe(t)
	rec = waitForDaemon(t, root)
	wakeDaemon(t)
	settleDaemon(t)
	stop()
	count, distinct := countVectors()
	require.Equal(t, 3, count, "one reviewed consent must reconcile all three content versions")
	require.Equal(t, 3, distinct, "reconciled vectors must be distinct embedding sets")
}
