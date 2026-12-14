//go:build memory_acceptance

package acceptance

import (
	"context"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestFullBudget(t *testing.T) {
	a := slices.Repeat([]time.Duration{100 * time.Millisecond}, 40)
	b := slices.Repeat([]time.Duration{126 * time.Millisecond}, 40)
	if withinBudget(a, b) || !withinBudget(a, a) {
		t.Fatal("p95 gate")
	}
	for i := range b {
		b[i] = 125 * time.Millisecond
	}
	b[0], b[1] = time.Second, time.Second
	if !withinBudget(a, b) || b[0] != time.Second {
		t.Fatal("rank 38 at 125% should pass without reordering the pairs")
	}
	b[2]++
	if withinBudget(a, b) {
		t.Fatal("rank 38 over budget by one nanosecond")
	}
	for _, invalid := range [][]time.Duration{
		nil, a[:39], append(slices.Clone(a), time.Second),
		append([]time.Duration{0}, a[1:]...), append([]time.Duration{-1}, a[1:]...),
	} {
		if withinBudget(a, invalid) || withinBudget(invalid, a) || withinBudget(invalid, invalid) {
			t.Fatal("accepted incomplete or invalid measurements")
		}
	}
}

const (
	loadSamples = 40
	loadWarmups = 5
	loadFiles   = 1000
	loadBytes   = 4 * 1024
)

func loadRanks(samples []time.Duration) (median, p95 time.Duration, ok bool) {
	if len(samples) != loadSamples {
		return 0, 0, false
	}
	ordered := slices.Clone(samples)
	slices.Sort(ordered)
	// Nearest ranks 20 and 38, counting from one.
	return ordered[19], ordered[37], ordered[0] > 0
}

func withinBudget(base, candidate []time.Duration) bool {
	_, before, baseOK := loadRanks(base)
	_, after, candidateOK := loadRanks(candidate)
	// Compare the excess so multiplication cannot overflow a duration.
	return baseOK && candidateOK && after-before <= before/4
}

func TestFullBudgetFixture(t *testing.T) {
	ctx := t.Context()
	// Never execute the synthetic files. Check which file each rig copied.
	subject := func(name string) *rig {
		path := filepath.Join(t.TempDir(), name)
		check(t, os.WriteFile(path, []byte(name), 0700))
		r := newRigWithBinary(ctx, t, path)
		got, err := os.ReadFile(r.tool("docbank"))
		check(t, err)
		if string(got) != name {
			t.Fatal("ignored explicit binary")
		}
		return r
	}
	a, b := subject("baseline"), subject("candidate")
	if a.root == b.root || a.home == b.home || a.path("source") == b.path("source") {
		t.Fatal("load subjects share a fixture")
	}
	seed, _ := loadNote(0, 0)
	other, _ := loadNote(999, 0)
	first, token := loadNote(0, 1)
	last, next := loadNote(0, 45)
	if len(seed) != 4096 || len(first) != 4096 || len(last) != 4096 || seed == other ||
		!strings.Contains(first, token) || !strings.Contains(last, next) ||
		strings.Contains(seed+other+last, token) || strings.Contains(first, next) {
		t.Fatal("load note size or search token collision")
	}
}

func TestFullBudgetResponses(t *testing.T) {
	want := receipt{
		VaultID: "v", CollectionID: "c", LineageID: "l", Path: "load.md", NodeID: 4,
		ContentVersionID: "a", ObservedAt: "2026-12-14T01:00:00Z", SHA256: digest(contentA), Size: 5,
	}
	// Current observations may have a different timestamp from the checkpoint.
	fields := `"vault_id":"v","collection_id":"c","lineage_id":"l","path":"load.md","node_id":4,"content_version_id":"a","observed_at":"2026-12-14T01:00:01Z","sha256":"` + want.SHA256 + `","size":5`
	const scan = `{"capture_mode":"native","complete_as_of":"2026-12-14T00:59:00Z",`
	search := scan + `"total":1,"items":[{` + fields + `,"readiness":"ready"}]}`
	for _, pending := range []string{
		scan + `"total":0,"items":[]}`,
		strings.Replace(search, "ready", "pending", 1),
		strings.Replace(search, "ready", "partial", 1),
		strings.Replace(search, "ready", "not_indexed", 1),
	} {
		if ready, err := loadSearchReady([]byte(pending), want); ready || err != nil {
			t.Fatal("expected pending search")
		}
	}
	if ready, err := loadSearchReady([]byte(search), want); !ready || err != nil {
		t.Fatal("rejected ready version")
	}
	for _, bad := range []string{
		"{", "{}", strings.Replace(search, `"a"`, `"b"`, 1),
		strings.Replace(search, `"c"`, `"other"`, 1),
		strings.Replace(search, `"total":1`, `"total":2`, 1),
		strings.Replace(search, "ready", "unknown", 1),
		strings.Replace(search, "2026-12-14T01:00:01Z", "0001-01-01T00:00:00Z", 1),
	} {
		if ready, err := loadSearchReady([]byte(bad), want); ready || err == nil {
			t.Fatal("accepted invalid search result")
		}
	}
	read := `{"observation":{` + fields + `},"is_current":true,"indexing":{"lexical":"ready"},"selection":"current","offset":0,"complete":true,"start":0,"end":5,"section_start":0,"section_end":5,"data_base64":"IyBBDQo="}`
	if !validLoadRead([]byte(read), want, contentA) {
		t.Fatal("rejected current read")
	}
	for key, bad := range map[string]string{
		`"a"`: `"b"`, `"current"`: `"historical"`, `"ready"`: `"pending"`,
		`"is_current":true`: `"is_current":false`, `"complete":true`: `"complete":false`,
		`"end":5`: `"end":4`, `"offset":0`: `"offset":0,"next_offset":5`,
		"IyBBDQo=": "IyBCDQo=",
	} {
		if validLoadRead([]byte(strings.Replace(read, key, bad, 1)), want, contentA) {
			t.Fatal("accepted invalid current read", key)
		}
	}
}

func loadNote(file, revision int) (body, token string) {
	const line = "Verify the recorded step.\n"
	token = fmt.Sprintf("quartz%04dchange%03d", file, revision)
	header := "# Procedure\n\n" + token + "\n\n"
	padding := strings.Repeat(line, loadBytes/len(line)+1)
	return header + padding[:loadBytes-len(header)-1] + "\n", token
}

// A live observation may have been refreshed since acknowledgement. Require
// its own valid UTC time and the same immutable version, path and identity.
func sameLoadVersion(got, want receipt) bool {
	at, err := time.Parse(time.RFC3339Nano, got.ObservedAt)
	want.ObservedAt = got.ObservedAt
	return err == nil && !at.IsZero() && strings.HasSuffix(got.ObservedAt, "Z") && got == want
}

func loadSearchReady(raw []byte, want receipt) (bool, error) {
	var page struct {
		Items []struct {
			receipt
			Readiness string `json:"readiness"`
		} `json:"items"`
		Total *int   `json:"total"`
		Next  string `json:"next"`
	}
	if json.Unmarshal(raw, &page) != nil || page.Items == nil || page.Total == nil ||
		*page.Total != len(page.Items) || *page.Total > 1 || page.Next != "" {
		return false, errors.New("invalid load search page")
	}
	if len(page.Items) == 0 {
		return false, nil
	}
	item := page.Items[0]
	if !sameLoadVersion(item.receipt, want) {
		return false, errors.New("search returned a different observation")
	}
	switch item.Readiness {
	case "ready":
		return true, nil
	case "pending", "partial", "not_indexed":
		return false, nil
	default:
		return false, errors.New("unknown search readiness")
	}
}

func validLoadRead(raw []byte, want receipt, data string) bool {
	var page struct {
		Observation receipt `json:"observation"`
		Current     bool    `json:"is_current"`
		Selection   string  `json:"selection"`
		Indexing    struct {
			Lexical string `json:"lexical"`
		} `json:"indexing"`
		Complete     bool   `json:"complete"`
		Offset       *int   `json:"offset"`
		Next         *int   `json:"next_offset"`
		SectionStart *int   `json:"section_start"`
		SectionEnd   int    `json:"section_end"`
		Start        *int   `json:"start"`
		End          int    `json:"end"`
		Data         string `json:"data_base64"`
	}
	return json.Unmarshal(raw, &page) == nil && sameLoadVersion(page.Observation, want) &&
		page.Current && page.Selection == "current" && page.Indexing.Lexical == "ready" &&
		page.Complete && page.Next == nil && page.Offset != nil && *page.Offset == 0 &&
		page.SectionStart != nil && *page.SectionStart == 0 && page.SectionEnd == len(data) &&
		page.Start != nil && *page.Start == 0 && page.End == len(data) &&
		page.Data == base64.StdEncoding.EncodeToString([]byte(data))
}

func TestFullBudgetSampling(t *testing.T) {
	var samples loadSeries
	for i := 1; i <= 45; i++ {
		check(t, samples.record(fmt.Sprint(i), time.Duration(46-i)))
	}
	if samples.record("1", time.Second) == nil {
		t.Fatal("accepted a duplicate of a warmup version")
	}
	median, p95, ok := loadRanks(samples.times)
	if !ok || median != 20 || p95 != 38 {
		t.Fatal("included warmups or used the wrong rank")
	}
}

type loadSeries struct {
	versions []string
	times    []time.Duration
}

func (s *loadSeries) record(version string, elapsed time.Duration) error {
	if version == "" || slices.Contains(s.versions, version) || elapsed <= 0 {
		return errors.New("missing or repeated load version or invalid duration")
	}
	s.versions = append(s.versions, version)
	if len(s.versions) > loadWarmups {
		s.times = append(s.times, elapsed)
	}
	return nil
}

func (s *loadSeries) report(t *testing.T, label string) {
	t.Helper()
	median, p95, ok := loadRanks(s.times)
	if !ok {
		t.Fatal(label, "incomplete load sample")
	}
	t.Logf("%s n=%d median=%s p95=%s", label, len(s.times), median, p95)
}

var baselineBin = flag.String("baseline-bin", "", "absolute path to the approved P02 executable for TestFullLoad")

// Fingerprint the actual private copy. The standalone default SQLite driver
// is selected by the binary's cgo build constraint, independent of go test.
func (r *rig) loadBinary(ctx context.Context, label string) (hash, driver string) {
	t := r.t
	t.Helper()
	path := r.tool("docbank")
	info, err := buildinfo.ReadFile(path)
	if err != nil {
		t.Fatal(label, "cannot read Go build information")
	}
	for _, setting := range info.Settings {
		if setting.Key == "CGO_ENABLED" {
			driver = map[string]string{"1": "mattn", "0": "modernc"}[setting.Value]
		}
	}
	if driver == "" {
		t.Fatal(label, "missing SQLite driver build setting")
	}
	f, err := os.Open(path)
	check(t, err)
	h := sha256.New()
	_, err = io.Copy(h, f)
	check(t, errors.Join(err, f.Close(), ctx.Err()))
	hash = fmt.Sprintf("%x", h.Sum(nil))
	t.Logf("%s sha256=%s driver=%s", label, hash, driver)
	return hash, driver
}

func (r *rig) seedLoad(ctx context.Context) {
	r.enroll(ctx)
	r.stop(ctx)
	aged := time.Now().Add(-time.Minute)
	for i := range loadFiles {
		check(r.t, ctx.Err())
		data, _ := loadNote(i, 0)
		path := r.path(fmt.Sprintf("source/load-%04d.md", i))
		check(r.t, os.WriteFile(path, []byte(data), 0600))
		check(r.t, os.Chtimes(path, aged, aged))
	}
	check(r.t, r.launchDoc(ctx))
}

// Wait for both subjects to finish the cold import and initial text indexing
// before comparing writes. The common query occurs only inside the notes.
func (r *rig) awaitLoad(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		var info struct {
			Files    *int `json:"live_files"`
			Versions *int `json:"content_versions"`
			Bytes    *int `json:"logical_version_bytes"`
		}
		check(r.t, readJSON(ctx, r.doc, &info, "vault", "info"))
		if info.Files == nil || info.Versions == nil || info.Bytes == nil || *info.Files > loadFiles ||
			*info.Files != *info.Versions || *info.Bytes != *info.Files*loadBytes {
			r.t.Fatal("invalid synthetic vault population")
		}
		if *info.Files == loadFiles {
			var result struct {
				Hits []struct{} `json:"hits"`
			}
			check(r.t, readJSON(ctx, r.doc, &result, "search", "procedure", "--mode", "lexical", "--limit", strconv.Itoa(loadFiles)))
			if result.Hits == nil || len(result.Hits) > loadFiles {
				r.t.Fatal("invalid initial search results")
			}
			if len(result.Hits) == loadFiles {
				return
			}
		}
		select {
		case <-ctx.Done():
			r.t.Fatal("incomplete load corpus or text index")
		case <-ticker.C:
		}
	}
}

func (r *rig) measureCheckpoint(ctx context.Context, data string, ack *loadSeries) receipt {
	const path = "load-0000.md"
	check(r.t, os.WriteFile(r.path("source/"+path), []byte(data), 0600))
	started := time.Now()
	got, _ := r.waitPath(ctx, path, data)
	check(r.t, ack.record(got.ContentVersionID, time.Since(started)))
	return got
}

func (r *rig) measureReads(ctx context.Context, want receipt, token, data string, search, read *loadSeries) {
	started := time.Now()
	check(r.t, await(ctx, func(ctx context.Context) bool {
		// A native event can start a scan on either side of the checkpoint.
		// Count the entire wait in search latency. With no cursor we can
		// restart a stale page. Neither condition supplies a usable result.
		status, raw := r.readerHTTP(ctx, "GET", readerSourcesPath(r.collection, token, "", 20), nil)
		if status == 503 && readerProblem(raw, "memory_unknown") ||
			status == 409 && readerProblem(raw, "memory_stale") {
			return false
		}
		if status != 200 {
			r.t.Fatalf("unexpected search response HTTP %d", status)
		}
		ready, err := loadSearchReady(raw, want)
		check(r.t, err)
		return ready
	}))
	check(r.t, search.record(want.ContentVersionID, time.Since(started)))

	started = time.Now()
	raw, err := r.doc(ctx, "memory", "read", "--collection", r.collection, "--path", want.Path, "--json")
	elapsed := time.Since(started)
	check(r.t, err)
	if !validLoadRead(raw, want, data) {
		r.t.Fatal("current read did not return the complete acknowledged bytes")
	}
	check(r.t, read.record(want.ContentVersionID, elapsed))
}

func TestFullLoad(t *testing.T) {
	if *baselineBin == "" {
		t.Fatal("supply -baseline-bin for TestFullLoad")
	}
	ctx := t.Context()
	base := newRigWithBinary(ctx, t, *baselineBin)
	candidate := newRig(ctx, t)
	baseHash, baseDriver := base.loadBinary(ctx, "P02")
	candidateHash, candidateDriver := candidate.loadBinary(ctx, "P07")
	if baseHash == candidateHash || baseDriver != candidateDriver {
		t.Fatal("expected distinct builds using the same SQLite driver")
	}
	base.seedLoad(ctx)
	candidate.seedLoad(ctx)
	base.awaitLoad(ctx)
	candidate.awaitLoad(ctx)
	// Archive text indexing and the complete Memory inventory are separate.
	// Start timing only after the candidate publishes the full population.
	check(t, await(ctx, func(ctx context.Context) bool {
		page, ok := candidate.readerListPage(ctx, "", "", 1)
		return ok && page.Total == loadFiles
	}))
	if base.vaultID == candidate.vaultID || base.collection == candidate.collection {
		t.Fatal("load subjects share an identity")
	}

	var before, after, search, read loadSeries
	for i := 1; i <= loadWarmups+loadSamples; i++ {
		data, token := loadNote(0, i)
		base.measureCheckpoint(ctx, data, &before)
		got := candidate.measureCheckpoint(ctx, data, &after)
		candidate.measureReads(ctx, got, token, data, &search, &read)
	}
	before.report(t, "P02 acknowledgement")
	after.report(t, "P07 acknowledgement")
	search.report(t, "P07 search readiness")
	read.report(t, "P07 current read")
	if !withinBudget(before.times, after.times) {
		t.Fatal("checkpoint p95 exceeds 125% of baseline")
	}
}
