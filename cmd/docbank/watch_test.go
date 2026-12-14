package main

import (
	"bytes"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/internal/api"
)

func TestWriteWatchedInboxesEscapesMachineAndVirtualPaths(t *testing.T) {
	var out bytes.Buffer
	err := writeWatchedInboxes(&out, []api.WatchedInbox{{
		Name: "sessions", Source: "/local/agent\nsessions",
		Destination: "/archives/\x1b[31msessions", SettleTime: "1h0m0s",
		MinimumAge: "168h0m0s", ScanInterval: "1m0s", Exclude: []string{"cache/"}, ExcludePatterns: []string{"*.swp", "*.tmp"}, CaptureOnChange: true,
		Tags: []string{"receipts", "line\nbreak"}, TagError: `tag "receipts" is unavailable`,
		Job: &api.Job{Status: "running"},
	}})
	require.NoError(t, err)
	assert.Contains(t, out.String(), `"/local/agent\nsessions"`)
	assert.Contains(t, out.String(), `"/archives/\x1b[31msessions"`)
	assert.NotContains(t, out.String(), "\x1b")
	fields := strings.Fields(strings.Split(strings.TrimSpace(out.String()), "\n")[1])
	assert.Equal(t, "3", fields[len(fields)-3])
	assert.Contains(t, out.String(), `["receipts" "line\nbreak"] (tag "receipts" is unavailable)`)
	assert.Contains(t, out.String(), "CAPTURE")
	assert.Contains(t, out.String(), "prompt")
}

func TestWriteWatchedInboxesExplainsEmptyConfig(t *testing.T) {
	var out bytes.Buffer
	require.NoError(t, writeWatchedInboxes(&out, nil))
	assert.Equal(t, "no watched inboxes configured\n", out.String())
}

func TestWriteWatchedInboxesDisplaysActivity(t *testing.T) {
	for _, tc := range []struct {
		name       string
		processing *api.WatchProcessingStatus
		routes     []api.WatchProcessingStatus
		want       string
	}{
		{name: "no profile", want: `-`},
		{name: "active", processing: &api.WatchProcessingStatus{Profile: "mistral-ocr", ConsentState: "active"}, want: `mistral-ocr`},
		{name: "waiting", processing: &api.WatchProcessingStatus{Profile: "mistral-ocr", ConsentState: "revoked"}, want: `mistral-ocr \(waiting on consent: revoked\)`},
		{name: "routes", routes: []api.WatchProcessingStatus{
			{MediaFamily: "audio_video", Profile: "asr", ConsentState: "required"},
			{MediaFamily: "document", Profile: "docling", ConsentState: "active"},
			{MediaFamily: "image", Profile: "ocr", Error: "Consent status unavailable"},
		}, want: `audio_video=asr \(waiting on consent: required\), document=docling, image=ocr \(Consent status unavailable\)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			require.NoError(t, writeWatchedInboxes(&out, []api.WatchedInbox{
				{Name: "waiting", Processing: tc.processing, ProcessingRoutes: tc.routes, Job: &api.Job{Status: "running"}},
			}))
			assert.Regexp(t, `waiting\s+idle\s`, out.String())
			assert.Regexp(t, `EXCLUDES\s+ERROR\s+PROCESSING`, out.String())
			assert.Regexp(t, tc.want+`\s*$`, out.String())
		})
	}
}

func TestWatchWaitOutputAndExitCodes(t *testing.T) {
	accepted := api.WatchedSourceWait{
		Outcome: "accepted", Watch: "notes", Path: "a.md", ExpectedSHA256: strings.Repeat("a", 64),
		NodeID: 7, Size: new(int64(0)), IsCurrent: new(false), SHA256: strings.Repeat("a", 64),
		CollectionID: "11111111-1111-4111-8111-111111111111", ContentVersionID: "22222222-2222-4222-8222-222222222222",
		VaultID: "33333333-3333-4333-8333-333333333333", LineageID: "44444444-4444-4444-8444-444444444444",
		ObservedAt: "2026-12-14T08:00:00Z", Indexing: &api.WatchedSourceIndexing{Lexical: "not_current"},
	}
	for _, asJSON := range []bool{true, false} {
		var out bytes.Buffer
		require.NoError(t, writeWatchWait(&out, accepted, asJSON))
		for _, field := range []string{accepted.SHA256, accepted.ContentVersionID, accepted.Path, accepted.LineageID, accepted.VaultID, accepted.CollectionID, accepted.ObservedAt, "not_current", "false"} {
			require.Contains(t, out.String(), field)
		}
		if asJSON {
			require.Contains(t, out.String(), `"size":0`)
		} else {
			require.Contains(t, out.String(), "size=0")
		}
	}
}

func TestWatchWaitNoEvidenceOnFailure(t *testing.T) {
	for outcome, code := range map[string]int{"unobserved": 5, "source_changed": 4, "source_missing": 3, "source_retired": 3, "inaccessible": 1, "unavailable": 3, "timeout": 5} {
		for _, asJSON := range []bool{true, false} {
			var out bytes.Buffer
			err := writeWatchWait(&out, api.WatchedSourceWait{Outcome: outcome}, asJSON)
			require.Equal(t, code, commandExitCode(err, true))
			require.Contains(t, out.String(), outcome)
			require.NotContains(t, out.String(), "content_version_id")
			require.NotContains(t, out.String(), "node_id")
		}
	}
}

func TestWatchWaitRejectsMalformedInputBeforeDaemon(t *testing.T) {
	t.Setenv("DOCBANK_HOME", t.TempDir())
	oldHash, oldTimeout := watchWaitHash, watchWaitTimeout
	t.Cleanup(func() { watchWaitHash = oldHash; watchWaitTimeout = oldTimeout })
	synctest.Test(t, func(t *testing.T) {
		for _, tc := range []struct {
			hash    string
			timeout time.Duration
		}{
			{"bad", 0}, {strings.Repeat("A", 64), 30 * time.Second}, {strings.Repeat("a", 64), time.Millisecond},
			{strings.Repeat("a", 64), 51 * time.Second}, {strings.Repeat("a", 64), -time.Second},
		} {
			watchWaitHash, watchWaitTimeout = tc.hash, tc.timeout
			err := watchWaitCmd.RunE(watchWaitCmd, []string{"notes", "draft.md"})
			require.Equal(t, exitUsage, commandExitCode(err, true))
		}
	})
}

func TestWatchPreviewAndCaptureMode(t *testing.T) {
	var out bytes.Buffer
	p := api.MemoryWatchPreview{Action: "narrow", CollectionID: "id", Destination: "/notes", Profiles: map[string]string{"text": "personal"}, Included: []string{"notes/a.md"}, Excluded: []string{"private\nname"}, EntryUnits: 32769, EntryLimit: 32768, PollingExpected: true, Activation: "synthetic", Retention: "Ordinary retention"}
	require.NoError(t, writeWatchPreview(&out, p, false))
	for _, part := range []string{"action=narrow", "collection_id=id", `destination="/notes"`, `"text":"personal"`, `include "notes/a.md"`, `exclude "private\nname"`, "polling_expected=true", p.Retention, `memory = "synthetic"`} {
		require.Contains(t, out.String(), part)
	}
	out.Reset()
	require.NoError(t, writeWatchedInboxes(&out, []api.WatchedInbox{{Name: "notes", CollectionID: "id", CaptureOnChange: true, CaptureMode: "polling"}}))
	require.Contains(t, out.String(), "polling (id)")
	require.NotContains(t, out.String(), "prompt")
}
