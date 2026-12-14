package api

import (
	"bytes"
	"cmp"
	"context"
	"maps"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"go.kenn.io/docbank/document"
	"go.kenn.io/docbank/internal/canonical"
	"go.kenn.io/docbank/internal/processing"
	"go.kenn.io/docbank/internal/store"
)

const memoryQueryPath = "path"

type QueryMemoryRequest struct {
	CollectionID string            `json:"collection_id" format:"uuid"`
	Mode         string            `json:"mode" enum:"metadata,body,note,count,aggregate,path"`
	Text         string            `json:"text,omitzero"`
	Path         string            `json:"path,omitzero"`
	Folder       string            `json:"folder,omitzero"`
	Filters      map[string]string `json:"filters,omitempty"`
	OKFFilters   map[string]string `json:"okf_filters,omitempty"`
	By           string            `json:"by,omitzero"`
	Fuzzy        bool              `json:"fuzzy,omitzero"`
	Limit        int               `json:"limit,omitzero" minimum:"1" maximum:"100"`
	Cursor       string            `json:"cursor,omitzero"`
}

// QueryMemoryReport counts distinct indexed notes before paging. Suggestions
// are a separate list and never contribute to any count.
type QueryMemoryReport struct {
	CollectionID string              `json:"collection_id"`
	Mode         string              `json:"mode"`
	Coverage     string              `json:"coverage" enum:"indexed"`
	AsOf         time.Time           `json:"as_of"`
	Total        int                 `json:"total"`
	Concepts     int                 `json:"concepts"`
	ExactTotal   int                 `json:"exact_total"`
	Missing      int                 `json:"missing"`
	Items        []MemoryQueryItem   `json:"items"`
	Buckets      []MemoryQueryBucket `json:"buckets"`
	Suggestions  []MemoryQueryItem   `json:"suggestions"`
	NextCursor   string              `json:"next_cursor,omitzero"`
	Truncated    bool                `json:"truncated"`
}

type MemoryQueryItem struct {
	store.MemoryObservation

	Readiness string               `json:"readiness"`
	Excerpt   string               `json:"excerpt,omitzero"`
	OKF       *MemoryOKFAnnotation `json:"okf,omitempty"`
}

type MemoryQueryBucket struct {
	Key   string `json:"key"`
	Count int    `json:"count"`
}

func (q QueryMemoryRequest) Validate() error {
	if canonical.ValidateUUIDv4(q.CollectionID) != nil {
		return processing.ErrMemoryInvalid
	}
	_, err := normalizeMemoryQuery(q)
	return err
}

// Normalize before computing the cursor's request hash. Do not rewrite a
// caller's map or trim a literal authored field value.
func normalizeMemoryQuery(q QueryMemoryRequest) (QueryMemoryRequest, error) {
	switch q.Mode {
	case "metadata", "body", "note", "count", "aggregate", memoryQueryPath:
	default:
		return QueryMemoryRequest{}, processing.ErrMemoryInvalid
	}
	if q.Limit == 0 {
		q.Limit = 20
	}
	if q.Limit < 1 || q.Limit > 100 || q.Fuzzy && q.Mode != memoryQueryPath ||
		q.Mode == "aggregate" && !validMemoryQueryKey(q.By) || q.Mode != "aggregate" && q.By != "" ||
		!utf8.ValidString(q.Text) || strings.ContainsRune(q.Text, 0) {
		return QueryMemoryRequest{}, processing.ErrMemoryInvalid
	}
	if strings.TrimSpace(q.Text) == "" {
		q.Text = ""
	}
	if q.Folder != "" {
		q.Folder = strings.TrimSuffix(q.Folder, "/")
		if q.Folder == "" {
			return QueryMemoryRequest{}, processing.ErrMemoryInvalid
		}
	}
	for _, name := range []string{q.Path, q.Folder} {
		if name != "" && (!ValidMemorySourceRef(name) || strings.HasPrefix(name, ".") || strings.Contains(name, "/.")) {
			return QueryMemoryRequest{}, processing.ErrMemoryInvalid
		}
	}
	for _, filters := range []map[string]string{q.Filters, q.OKFFilters} {
		for k, v := range filters {
			if !validMemoryQueryKey(k) || strings.TrimSpace(v) == "" || !utf8.ValidString(v) || strings.ContainsRune(v, 0) {
				return QueryMemoryRequest{}, processing.ErrMemoryInvalid
			}
		}
	}
	for k, v := range q.OKFFilters {
		switch k {
		case "kind", "profile_state", "expiry", "status", "recorded_tier", "review_applicability", "reviewer", "findings":
		case "superseded":
			if v != "true" && v != "false" {
				return QueryMemoryRequest{}, processing.ErrMemoryInvalid
			}
		default:
			return QueryMemoryRequest{}, processing.ErrMemoryInvalid
		}
	}
	if q.OKFFilters["expiry"] == "expired" {
		q.OKFFilters = maps.Clone(q.OKFFilters)
		q.OKFFilters["expiry"] = "stale"
	}
	return q, nil
}

func validMemoryQueryKey(key string) bool {
	return key != "" && key == strings.TrimSpace(key) && utf8.ValidString(key) && !strings.ContainsAny(key, "=\x00\r\n")
}

// queryNotes is the in-memory first page. A continuation must come through
// queryNotesPage with an authenticated offset and the original asOf.
func queryNotes(notes []discoveryNote, q QueryMemoryRequest, asOf time.Time) (QueryMemoryReport, error) {
	// The context-free first-page interface has no request lifetime.
	return queryNotesPage(context.Background(), notes, q, asOf, 0)
}

func queryNotesPage(ctx context.Context, notes []discoveryNote, q QueryMemoryRequest, asOf time.Time, offset int) (QueryMemoryReport, error) {
	if offset < 0 || q.Cursor != "" && offset == 0 {
		return QueryMemoryReport{}, processing.ErrMemoryInvalid
	}
	q, err := normalizeMemoryQuery(q)
	if err != nil {
		return QueryMemoryReport{}, err
	}
	r, err := queryMemoryCandidates(ctx, notes, q, asOf)
	if err != nil {
		return QueryMemoryReport{}, err
	}
	// Items precede fuzzy suggestions in a single bounded page. Aggregate
	// queries have only buckets, and counts have no continuation.
	size := len(r.Items) + len(r.Suggestions) + len(r.Buckets)
	if offset > 0 && offset >= size {
		return QueryMemoryReport{}, store.ErrMemoryStale
	}
	end := min(size, offset+q.Limit)
	r.Truncated = end < size
	if q.Mode == "aggregate" {
		r.Buckets = r.Buckets[offset:end]
	} else {
		n := len(r.Items)
		r.Items = r.Items[min(n, offset):min(n, end)]
		r.Suggestions = r.Suggestions[max(0, offset-n):max(0, end-n)]
	}
	if err := ctx.Err(); err != nil {
		return QueryMemoryReport{}, err
	}
	return r, nil
}

// queryMemoryCandidates computes the full deterministic result for a
// normalized query. All filtering and counting precede pagination.
func queryMemoryCandidates(ctx context.Context, notes []discoveryNote, q QueryMemoryRequest, asOf time.Time) (QueryMemoryReport, error) {
	var empty QueryMemoryReport
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	r := QueryMemoryReport{CollectionID: q.CollectionID, Mode: q.Mode, Coverage: "indexed", AsOf: asOf.UTC()}
	seen := make(map[string]int, len(notes))
	buckets := make(map[string]int)
	var vault string
	for i := range notes {
		if err := ctx.Err(); err != nil {
			return empty, err
		}
		n := &notes[i]
		if !n.Eligible || n.Reason != "" || n.Readiness == "not_indexed" || n.Readiness == "retrieval_excluded" {
			continue
		}
		if n.Unavailable || n.Readiness != discoveryReady && n.Readiness != "partial" && n.Readiness != "pending" {
			return empty, store.ErrMemoryUnknown
		}
		ref := n.Ref
		if r.CollectionID == "" {
			r.CollectionID = ref.CollectionID
		}
		if vault == "" {
			vault = ref.VaultID
		}
		if ref.CollectionID != r.CollectionID || ref.VaultID != vault {
			return empty, store.ErrMemoryUnavailable
		}
		if prev, ok := seen[ref.LineageID]; ok {
			if !notes[prev].Ref.Equal(ref) || notes[prev].Readiness != n.Readiness {
				return empty, store.ErrMemoryStale
			}
			continue
		}
		seen[ref.LineageID] = i
		if q.Path != "" && ref.Path != q.Path || q.Folder != "" && !strings.HasPrefix(ref.Path, q.Folder+"/") || !matchesMemoryFields(n.Metadata, q.Filters) {
			continue
		}
		matched, suggestion, excerpt := matchMemoryText(n, q)
		if !matched && !suggestion {
			continue
		}
		// Use the OKF summary over the already verified parse. A cursor can hold
		// expiry fixed across midnight without reparsing YAML or trusting a tier.
		evidence := document.AssessOKF(n.Metadata, r.AsOf)
		a := memoryOKFSummary(ref.Path, n.Metadata, evidence, n.Selection)
		if !matchesMemoryOKF(n, evidence, a, q.OKFFilters) {
			continue
		}
		item := MemoryQueryItem{MemoryObservation: ref, Readiness: n.Readiness, Excerpt: excerpt, OKF: &a}
		if suggestion {
			r.Suggestions = append(r.Suggestions, item)
			continue
		}
		r.Total++
		if a.Kind == "concept" {
			r.Concepts++
		}
		switch q.Mode {
		case "count":
		case "aggregate":
			if q.By == "folder" {
				buckets[path.Dir(ref.Path)]++
				continue
			}
			values := memoryQueryValues(n.Metadata, q.By)
			if len(values) == 0 {
				r.Missing++
			}
			for _, value := range values {
				buckets[value]++
			}
		default:
			if q.Mode == memoryQueryPath && q.Text == ref.Path {
				r.ExactTotal++
			}
			r.Items = append(r.Items, item)
		}
	}
	for key, count := range buckets {
		r.Buckets = append(r.Buckets, MemoryQueryBucket{Key: key, Count: count})
	}
	slices.SortFunc(r.Buckets, func(a, b MemoryQueryBucket) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), strings.Compare(a.Key, b.Key))
	})
	order := func(a, b MemoryQueryItem) int {
		return cmp.Or(strings.Compare(a.Path, b.Path), strings.Compare(a.LineageID, b.LineageID))
	}
	slices.SortFunc(r.Items, func(a, b MemoryQueryItem) int {
		if q.Mode == memoryQueryPath {
			if diff := memoryPathRank(a.Path, q.Text) - memoryPathRank(b.Path, q.Text); diff != 0 {
				return diff
			}
		}
		return order(a, b)
	})
	slices.SortFunc(r.Suggestions, order)
	if err := ctx.Err(); err != nil {
		return QueryMemoryReport{}, err
	}
	return r, nil
}

func matchesMemoryFields(note document.OKFNote, filters map[string]string) bool {
	for key, value := range filters {
		if !slices.Contains(memoryQueryValues(note, key), value) {
			return false
		}
	}
	return true
}

// A malformed member invalidates the whole field. In particular a YAML
// boolean, number, mapping or alias must never compare as a string.
func memoryQueryValues(note document.OKFNote, key string) []string {
	if note.Fields == nil || note.Fields.Kind != yaml.MappingNode {
		return nil
	}
	fields := note.Fields.Content
	for i := 0; i+1 < len(fields); i += 2 {
		if fields[i].Tag != "!!str" || fields[i].Value != key {
			continue
		}
		v := fields[i+1]
		nodes := fields[i+1 : i+2]
		if v.Kind == yaml.SequenceNode {
			nodes = v.Content
		}
		values := make([]string, 0, len(nodes))
		for _, node := range nodes {
			if node.Kind != yaml.ScalarNode || node.Tag != "!!str" || strings.TrimSpace(node.Value) == "" {
				return nil
			}
			values = append(values, node.Value)
		}
		slices.Sort(values)
		return slices.Compact(values)
	}
	return nil
}

func matchesMemoryOKF(n *discoveryNote, e document.OKFEvidence, a MemoryOKFAnnotation, filters map[string]string) bool {
	for key, want := range filters {
		var got string
		switch key {
		case "kind":
			got = a.Kind
		case "profile_state":
			got = a.ProfileState
		case "expiry":
			got = a.Expiry
		case "status":
			got = a.Status
		case "recorded_tier":
			got = a.RecordedTier
		case "review_applicability":
			got = a.ReviewApplicability
		case "reviewer":
			if a.Kind != "concept" || !slices.ContainsFunc(e.Verified, func(event document.OKFEvent) bool { return event.By == want }) {
				return false
			}
			continue
		case "superseded":
			if a.Kind != "concept" || (a.Status == "deprecated" && e.SupersededBy != "") != (want == "true") {
				return false
			}
			continue
		case "findings":
			if !memoryHasFinding(n, e, a, want) {
				return false
			}
			continue
		default:
			return false
		}
		if got == "" || got != want {
			return false
		}
	}
	return true
}

// Display findings are bounded. Match against the unabridged codes under
// the same profile and ownership decision as the displayed annotation.
func memoryHasFinding(n *discoveryNote, e document.OKFEvidence, a MemoryOKFAnnotation, want string) bool {
	if slices.Contains(a.Findings, want) {
		return true
	}
	prefix, code, _ := strings.Cut(want, ".")
	switch prefix {
	case "base":
		return slices.Contains(n.Metadata.Errors, code) || slices.Contains(n.Metadata.Warnings, code) || slices.Contains(e.Warnings, code)
	case "profile":
		if n.Selection.Profile == "base" || !n.Selection.OwnershipKnown && !okfIndependentPath(n.Ref.Path) {
			return false
		}
		_, codes := document.CheckCurated(n.Ref.Path, n.Metadata, n.Selection.Selected, n.Selection.SkillResource)
		return slices.Contains(codes, code)
	}
	return false
}

func matchMemoryText(n *discoveryNote, q QueryMemoryRequest) (match, suggestion bool, excerpt string) {
	text := q.Text
	if q.Mode == memoryQueryPath {
		if strings.Contains(n.Ref.Path, text) {
			return true, false, ""
		}
		return false, q.Fuzzy && memoryOneEdit(path.Base(n.Ref.Path), path.Base(text)), ""
	}
	md := &n.Markdown
	metadata := text == "" || strings.Contains(n.Ref.Path, text)
	if !md.Unclosed {
		metadata = metadata || strings.Contains(n.Metadata.Title, text) || strings.Contains(n.Metadata.Description, text) ||
			slices.ContainsFunc(md.Headings, func(h processing.MemoryHeading) bool { return strings.Contains(h.TitleMarkdown, text) })
	}
	if q.Mode == "metadata" {
		return metadata, false, ""
	}
	if md.Unclosed {
		return text == "" || q.Mode != "body" && metadata, false, ""
	}
	body := md.Raw[md.BodyStart:]
	at := bytes.Index(body, []byte(text))
	if at >= 0 {
		if q.Mode == "body" || q.Mode == "note" {
			excerpt = memoryBodyExcerpt(body, at)
		}
		return true, false, excerpt
	}
	return q.Mode != "body" && metadata, false, ""
}

func memoryBodyExcerpt(body []byte, at int) string {
	const limit = 256
	start := at
	for i := 0; start > 0 && i < limit/4; i++ {
		_, size := utf8.DecodeLastRune(body[:start])
		start -= size
	}
	end := start
	for i := 0; end < len(body) && i < limit; i++ {
		_, size := utf8.DecodeRune(body[end:])
		end += size
	}
	return string(body[start:end])
}

func memoryPathRank(name, text string) int {
	if name == text {
		return 0
	}
	if strings.HasPrefix(name, text) {
		return 1
	}
	return 2
}

// One insertion, deletion or substitution of a Unicode code point.
func memoryOneEdit(a, b string) bool {
	for a != "" && b != "" {
		x, i := utf8.DecodeRuneInString(a)
		y, j := utf8.DecodeRuneInString(b)
		if x != y {
			return a[i:] == b || a == b[j:] || a[i:] == b[j:]
		}
		a, b = a[i:], b[j:]
	}
	return utf8.RuneCountInString(a)+utf8.RuneCountInString(b) == 1
}
