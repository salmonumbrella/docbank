package main

import (
	"bytes"
	"strings"
	"testing"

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
	for _, tc := range []struct {
		outcome string
		code    int
	}{{"accepted", exitSuccess}, {"source_missing", exitNotFound}, {"source_changed", exitStale}, {"timeout", exitBusy}} {
		t.Run(tc.outcome, func(t *testing.T) {
			result := api.WatchedSourceWait{Outcome: tc.outcome, NodeID: 4, ContentVersionID: "synthetic-version", Indexing: &api.WatchedSourceIndexing{Lexical: "pending"}}
			for _, asJSON := range []bool{false, true} {
				var out bytes.Buffer
				err := writeWatchWait(&out, result, asJSON)
				assert.Equal(t, tc.code, commandExitCode(err, true))
				assert.Contains(t, out.String(), tc.outcome)
				if tc.outcome == "accepted" {
					assert.Contains(t, out.String(), "pending")
				}
			}
		})
	}
}

func TestWatchWaitHelpExplainsReceipt(t *testing.T) {
	out, err := runCLI(t, "watch", "wait", "--help")
	require.NoError(t, err)
	for _, want := range []string{
		"docbank watch wait <watch> <source-ref> --sha256",
		"relative to the watch's source folder",
		"not a particular save",
		"accepted", "source_missing", "source_changed", "timeout",
		"exit 0", "exit 3", "exit 4", "exit 5",
		"Lexical indexing is separate",
		"call again",
	} {
		assert.Contains(t, out, want)
	}
	out, err = runCLI(t, "watch", "--help")
	require.NoError(t, err)
	assert.Contains(t, out, "wait to confirm that a watch accepted")
	assert.NotContains(t, out, "only lists")
}

func TestWatchWaitRejectsMalformedSHA256BeforeDaemon(t *testing.T) {
	t.Setenv("DOCBANK_HOME", t.TempDir())
	oldHash, oldTimeout := watchWaitHash, watchWaitTimeout
	t.Cleanup(func() { watchWaitHash = oldHash; watchWaitTimeout = oldTimeout })
	watchWaitTimeout = 0
	for _, hash := range []string{"bad", strings.Repeat("A", 64), strings.Repeat("g", 64)} {
		watchWaitHash = hash
		err := watchWaitCmd.RunE(watchWaitCmd, []string{"notes", "draft.md"})
		require.Error(t, err)
		assert.Equal(t, exitUsage, commandExitCode(err, true))
		assert.Contains(t, err.Error(), "64 lowercase hexadecimal")
	}
}
