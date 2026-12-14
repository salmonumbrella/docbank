package api

import (
	"context"
	"errors"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"go.kenn.io/docbank/document"
	"go.kenn.io/docbank/internal/canonical"
	"go.kenn.io/docbank/internal/processing"
	"go.kenn.io/docbank/internal/store"
)

const (
	okfNavigate      = "navigate"
	okfLog           = "log"
	okfUnavailable   = "unavailable"
	maxOKFFiles      = 4096
	maxOKFInputBytes = 64 << 20
	maxOKFLogEntries = 4096
	maxOKFLogBytes   = 4 << 20
)

type MemoryOKFRequest struct {
	CollectionID string `json:"collection_id" format:"uuid"`
	Mode         string `json:"mode" enum:"validate,navigate,log"`
	Folder       string `json:"folder,omitzero"`
	Path         string `json:"path,omitzero"`
	Date         string `json:"date,omitzero"`
}

func (in MemoryOKFRequest) Validate() error {
	if canonical.ValidateUUIDv4(in.CollectionID) != nil {
		return processing.ErrMemoryInvalid
	}
	return in.validateSelectors()
}

func (in MemoryOKFRequest) validateSelectors() error {
	if in.Mode != "validate" && in.Mode != okfNavigate && in.Mode != okfLog ||
		in.Mode == okfLog && !okfDay(in.Date) || in.Mode != okfLog && in.Date != "" ||
		in.Path != "" && (in.Mode != "validate" || in.Folder != "" || !strings.EqualFold(path.Ext(in.Path), ".md")) {
		return processing.ErrMemoryInvalid
	}
	for _, name := range []string{in.Folder, in.Path} {
		if name != "" && (!ValidMemorySourceRef(name) || strings.HasPrefix(name, ".") || strings.Contains(name, "/.")) {
			return processing.ErrMemoryInvalid
		}
	}
	return nil
}

func okfDay(value string) bool {
	date, err := time.Parse(time.DateOnly, value)
	return err == nil && date.Format(time.DateOnly) == value
}

type MemoryOKFReport struct {
	CollectionID     string                   `json:"collection_id" format:"uuid"`
	Mode             string                   `json:"mode" enum:"validate,navigate,log"`
	Folder           string                   `json:"folder,omitzero"`
	Path             string                   `json:"path,omitzero"`
	Date             string                   `json:"date,omitzero"`
	Profile          string                   `json:"profile"`
	Coverage         string                   `json:"coverage"`
	BaseState        string                   `json:"base_state"`
	ProfileState     string                   `json:"profile_state"`
	DeclaredVersion  string                   `json:"declared_version,omitzero"`
	Malformed        int                      `json:"malformed"`
	Inspected        int                      `json:"inspected"`
	Concepts         int                      `json:"concepts"`
	Plain            int                      `json:"plain"`
	Skills           int                      `json:"skills"`
	Reserved         int                      `json:"reserved"`
	Items            []MemoryOKFItem          `json:"items"`
	Origin           string                   `json:"origin,omitzero"`
	Drift            string                   `json:"drift,omitzero"`
	IndexObservation *store.MemoryObservation `json:"index_observation,omitempty"`
	IndexBytes       []byte                   `json:"index_bytes,omitzero"`
	Paths            []string                 `json:"paths,omitempty"`
	Logs             []MemoryLogSource        `json:"logs"`
	MatchedLogs      int                      `json:"matched_logs"`
	EntryCount       int                      `json:"entry_count"`
}

type MemoryOKFItem struct {
	store.MemoryObservation

	Kind           string                `json:"kind"`
	Type           string                `json:"type,omitzero"`
	Title          string                `json:"title,omitzero"`
	Description    string                `json:"description,omitzero"`
	License        string                `json:"license,omitzero"`
	Readiness      string                `json:"readiness"`
	ExcludedReason string                `json:"excluded_reason,omitzero"`
	Evidence       *document.OKFEvidence `json:"evidence,omitempty"`
	OKF            *MemoryOKFAnnotation  `json:"okf,omitempty"`
	Errors         []string              `json:"errors"`
	Warnings       []string              `json:"warnings"`
	LogFindings    []MemoryLogFinding    `json:"log_findings,omitempty"`
}

type MemoryLogSource struct {
	store.MemoryObservation

	Entries []MemoryLogEntry `json:"entries"`
}

type MemoryLogEntry struct {
	Date  string `json:"date"`
	Text  string `json:"text"`
	Start int    `json:"start"`
	End   int    `json:"end"`
}

type MemoryLogFinding struct {
	Code  string `json:"code"`
	Start int    `json:"start"`
	End   int    `json:"end"`
}

// loadOKFFile is shared with discovery. Callers pin and recheck their own
// population and epoch. The validation report's size limits do not apply here.
func loadOKFFile(ctx context.Context, d Deps, scope store.MemoryScope, hit store.MemoryHit) (okfFile, error) {
	return newOKFResolver(d).loadOKFFile(ctx, scope, hit)
}

func okfLimit() error {
	return NewError(http.StatusRequestEntityTooLarge, "memory_okf_limit", "Memory report exceeds the limit. Please narrow the selection.")
}

func (in MemoryOKFRequest) includes(name string) bool {
	if in.Path != "" {
		return name == in.Path
	}
	if in.Folder != "" && !strings.HasPrefix(name, in.Folder+"/") {
		return false
	}
	return in.Mode != okfLog || path.Base(name) == "log.md"
}

type okfPageReader func(context.Context, store.MemoryScope, store.MemoryQuery) (store.MemoryResult, error)

// okfInventory captures only the authorized subtree. Even pages outside it
// contribute to the epoch check, never to the report or its input budget.
func okfInventory(ctx context.Context, scope store.MemoryScope, in MemoryOKFRequest, read okfPageReader) ([]store.MemoryHit, string, error) {
	if scope.Eligible == nil {
		return nil, "", store.ErrNotFound
	}
	var hits []store.MemoryHit
	var epoch string
	var complete time.Time
	var seen, total int
	q := store.MemoryQuery{Limit: 100}
	for {
		if err := ctx.Err(); err != nil {
			return nil, "", err
		}
		page, err := read(ctx, scope, q)
		if err != nil {
			return nil, "", err
		}
		if page.Epoch == "" || page.CompleteAsOf.IsZero() || page.More && len(page.Items) == 0 {
			return nil, "", store.ErrMemoryUnknown
		}
		if epoch == "" {
			epoch, total, complete = page.Epoch, page.Total, page.CompleteAsOf
		} else if page.Epoch != epoch || page.Total != total || !complete.Equal(page.CompleteAsOf) {
			return nil, "", store.ErrMemoryStale
		}
		for _, hit := range page.Items {
			if hit.Path <= q.AfterPath || hit.LineageID == "" {
				return nil, "", store.ErrMemoryStale
			}
			q.AfterPath, q.AfterLineage = hit.Path, hit.LineageID
			seen++
			if !in.includes(hit.Path) {
				continue
			}
			if hit.CollectionID != scope.CollectionID || hit.VaultID != scope.VaultID || !scope.Eligible(hit.Path) {
				return nil, "", store.ErrNotFound
			}
			if len(hits) >= maxOKFFiles {
				return nil, "", okfLimit()
			}
			hits = append(hits, hit)
		}
		if !page.More {
			if seen != total {
				return nil, "", store.ErrMemoryUnknown
			}
			if err := in.checkInputSize(hits); err != nil {
				return nil, "", err
			}
			return hits, epoch, nil
		}
		if seen >= total {
			return nil, "", store.ErrMemoryUnknown
		}
	}
}

func (in MemoryOKFRequest) synthesizeIndex(hits []store.MemoryHit) bool {
	index := path.Join(in.Folder, "index.md")
	return in.Mode == okfNavigate && !slices.ContainsFunc(hits, func(hit store.MemoryHit) bool { return hit.Path == index })
}

// Charge precisely the originals about to be read. Deep descendants supply
// names only, and an oversized source gets an unavailable row without an open.
func (in MemoryOKFRequest) checkInputSize(hits []store.MemoryHit) error {
	index, synthesize := path.Join(in.Folder, "index.md"), in.synthesizeIndex(hits)
	var size int64
	for _, hit := range hits {
		if in.Mode == okfNavigate && !okfNavigationRead(hit.Path, index, synthesize) {
			continue
		}
		if hit.Size >= 0 && hit.Size <= document.MaxTextNavigationBytes {
			size += hit.Size
			if size > maxOKFInputBytes {
				return okfLimit()
			}
		}
	}
	return nil
}

func inspectOKF(ctx context.Context, d Deps, in MemoryOKFRequest) (MemoryOKFReport, error) {
	var empty MemoryOKFReport
	if err := in.Validate(); err != nil {
		return empty, err
	}
	scope, err := resolveMemoryScope(ctx, d, in.CollectionID)
	if err != nil {
		return empty, err
	}
	if scope.Eligible == nil {
		return empty, store.ErrNotFound
	}
	if in.Path != "" {
		return inspectOKFPath(ctx, d, scope, in)
	}
	indexPath := path.Join(in.Folder, "index.md")
	if in.Mode == okfNavigate && !scope.Eligible(indexPath) {
		return empty, store.ErrNotFound
	}
	hits, epoch, err := okfInventory(ctx, scope, in, d.Store.MemoryPage)
	if err != nil {
		return empty, err
	}
	synthesize := in.synthesizeIndex(hits)
	if synthesize {
		if err := confirmOKFAbsence(ctx, d, scope, indexPath); err != nil {
			return empty, err
		}
	}
	resolver := newOKFResolver(d)
	files := make([]okfFile, 0, len(hits))
	for _, hit := range hits {
		// Descendants establish folder names. Only a stored index or the
		// immediate notes in a virtual listing need original bytes.
		if in.Mode == okfNavigate && !okfNavigationRead(hit.Path, indexPath, synthesize) {
			files = append(files, okfFile{Ref: hit.MemoryObservation, Unavailable: true})
			continue
		}
		if err := checkOKFEpoch(d, scope, epoch); err != nil {
			return empty, err
		}
		f, err := resolver.loadOKFFile(ctx, scope, hit)
		if err != nil {
			return empty, err
		}
		files = append(files, f)
	}
	report, err := buildOKF(ctx, files, in, time.Now())
	if err != nil {
		return empty, err
	}
	report.Profile = memoryOKFProfile(d, in.CollectionID)

	// A second enumeration catches additions and disappearing archive heads
	// as well as changed hits. Readiness may advance without changing bytes.
	current, err := resolveMemoryScope(ctx, d, in.CollectionID)
	if err != nil {
		return empty, err
	}
	if current.MemoryCollection != scope.MemoryCollection {
		return empty, store.ErrMemoryStale
	}
	again, next, err := okfInventory(ctx, current, in, d.Store.MemoryPage)
	if err != nil {
		return empty, err
	}
	if epoch != next || !slices.EqualFunc(hits, again, func(a, b store.MemoryHit) bool { return a.Equal(b.MemoryObservation) }) {
		return empty, store.ErrMemoryStale
	}
	if synthesize {
		if err := confirmOKFAbsence(ctx, d, current, indexPath); err != nil {
			return empty, err
		}
	}
	if err := checkOKFEpoch(d, current, epoch); err != nil {
		return empty, err
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	return report, nil
}

// An explicit selection uses the fresh P04 path proof at both boundaries.
// P04 returns the durable history time, which can predate the current cursor.
func inspectOKFPath(ctx context.Context, d Deps, scope store.MemoryScope, in MemoryOKFRequest) (MemoryOKFReport, error) {
	var empty MemoryOKFReport
	epoch, err := d.Store.MemoryEpoch(scope)
	if err != nil {
		return empty, err
	}
	q := MemorySelection{CollectionID: in.CollectionID, Path: in.Path}
	ref, err := resolveMemorySelection(ctx, d, q)
	if err != nil {
		return empty, err
	}
	current, readiness, err := d.Store.MemoryReadiness(ctx, ref)
	if err != nil {
		return empty, err
	}
	if !current {
		return empty, store.ErrMemoryStale
	}
	cursor, err := d.Store.ResolveMemoryCurrent(ctx, scope, ref.LineageID)
	if err != nil {
		return empty, okfCurrentError(err)
	}
	accepted := cursor
	accepted.ObservedAt = ref.ObservedAt
	if !ref.Equal(accepted) {
		return empty, store.ErrMemoryStale
	}
	f, err := loadOKFFile(ctx, d, scope, store.MemoryHit{MemoryObservation: cursor, Readiness: readiness})
	if err != nil {
		return empty, err
	}
	f.Ref = ref
	f.Selection.Profile = memoryOKFProfile(d, in.CollectionID)
	report, err := buildOKF(ctx, []okfFile{f}, in, time.Now())
	if err != nil {
		return empty, err
	}
	again, err := resolveMemorySelection(ctx, d, q)
	if err != nil {
		return empty, okfCurrentError(err)
	}
	if !ref.Equal(again) {
		return empty, store.ErrMemoryStale
	}
	if err := checkOKFEpoch(d, scope, epoch); err != nil {
		return empty, err
	}
	return report, nil
}

// A healthy inventory alone cannot rule out an unobserved entry at a
// reserved path. A dangling cursor (including pruned evidence), inaccessible
// ancestor or unsettled watcher must block a synthetic result.
func confirmOKFAbsence(ctx context.Context, d Deps, scope store.MemoryScope, ref string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if scope.Eligible == nil || !scope.Eligible(ref) {
		return store.ErrNotFound
	}
	_, err := d.Store.MemoryObservation(ctx, scope.CollectionID, ref)
	if err == nil || errors.Is(err, store.ErrMemoryUnavailable) {
		return store.ErrMemoryUnknown
	}
	if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	w := activeMemoryWatch(d, scope.WatchName, scope.CollectionID)
	if w == nil {
		return store.ErrNotFound
	}
	if err := w.VerifyMemoryAbsence(ctx, ref); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return store.ErrMemoryUnknown
	}
	return ctx.Err()
}

// buildOKF only sees authorized receipts. Work on a private slice so the
// caller retains its exact page order for the final membership check.
func buildOKF(ctx context.Context, files []okfFile, in MemoryOKFRequest, now time.Time) (MemoryOKFReport, error) {
	if err := ctx.Err(); err != nil {
		return MemoryOKFReport{}, err
	}
	if err := in.validateSelectors(); err != nil {
		return MemoryOKFReport{}, err
	}
	r := MemoryOKFReport{
		CollectionID: in.CollectionID, Mode: in.Mode, Folder: in.Folder, Path: in.Path, Date: in.Date,
		Profile: "curated", Coverage: "complete", BaseState: "pass", ProfileState: "pass",
		Items: []MemoryOKFItem{}, Logs: []MemoryLogSource{},
	}
	selected := make([]okfFile, 0, len(files))
	for _, f := range files {
		if !in.includes(f.Ref.Path) {
			continue
		}
		if in.CollectionID != "" && f.Ref.CollectionID != in.CollectionID {
			return MemoryOKFReport{}, store.ErrNotFound
		}
		if f.Selection.Profile != "" {
			r.Profile = f.Selection.Profile
		}
		if in.Path != "" {
			f.Selection.Selected = true
		}
		selected = append(selected, f)
	}
	if in.Path != "" && len(selected) != 1 {
		return MemoryOKFReport{}, store.ErrNotFound
	}
	slices.SortFunc(selected, func(a, b okfFile) int { return strings.Compare(a.Ref.Path, b.Ref.Path) })
	var nav okfNavigation
	if in.Mode == okfNavigate {
		nav = prepareOKFNavigation(selected, in.Folder)
	}
	budget := maxOKFLogBytes
	for _, f := range selected {
		if err := ctx.Err(); err != nil {
			return MemoryOKFReport{}, err
		}
		if in.Mode == okfNavigate && !okfNavigationRead(f.Ref.Path, nav.index, !nav.stored) {
			continue
		}
		if err := r.inspectFile(ctx, f, now, &nav, &budget); err != nil {
			return MemoryOKFReport{}, err
		}
	}
	if in.Mode == okfNavigate {
		nav.finish(&r)
	}
	r.MatchedLogs = len(r.Logs)
	if in.Mode == okfLog {
		// Items and sources have already been charged as they were added.
		// Also account for the selection, counts and other report fields.
		envelope := r
		envelope.Items, envelope.Logs = nil, nil
		if err := chargeOKFLog(&budget, envelope); err != nil {
			return MemoryOKFReport{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return MemoryOKFReport{}, err
	}
	return r, nil
}

func (r *MemoryOKFReport) inspectFile(ctx context.Context, f okfFile, now time.Time, nav *okfNavigation, budget *int) error {
	name := f.Ref.Path
	item := MemoryOKFItem{MemoryObservation: f.Ref, Readiness: f.Readiness, ExcludedReason: f.ExcludedReason}
	available := !f.Unavailable && f.Ref.Size >= 0 && f.Ref.Size <= document.MaxTextNavigationBytes && int64(len(f.Raw)) == f.Ref.Size
	if r.Mode == okfNavigate && nav.index == name {
		if !available {
			return store.ErrMemoryUnknown
		}
		r.IndexBytes, r.IndexObservation = f.Raw, &f.Ref
	}
	n := document.OKFNote{Kind: okfUnavailable}
	if available && utf8.Valid(f.Raw) {
		n = document.ParseOKF(name, f.Raw)
		if name == "index.md" {
			r.DeclaredVersion = n.Version
		}
		item.Type, item.Title, item.Description, item.License = n.Type, n.Title, n.Description, n.License
		if n.Kind == "index" || n.Kind == okfLog {
			md, err := processing.ParseMemoryMarkdown(ctx, f.Raw)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				n.Kind = okfUnavailable
			} else if n.Kind == "index" {
				if !validOKFIndex(md) {
					n.Errors = append(n.Errors, "index_structure")
				} else if r.Mode == okfNavigate && nav.index == name && !md.Unclosed {
					if err := nav.compare(ctx, md); err != nil {
						return err
					}
				}
			} else if err := r.inspectLog(ctx, &item, &n, md, budget); err != nil {
				return err
			}
		}
	}
	item.Kind, item.Errors, item.Warnings = n.Kind, n.Errors, n.Warnings
	if n.Kind == okfUnavailable {
		item.OKF = unavailableOKF(okfUnavailable)
		r.Coverage = "partial"
		r.BaseState = "unknown"
	} else {
		r.Inspected++
		switch {
		case n.Kind == "concept":
			r.Concepts++
		case n.Kind == "index" || n.Kind == okfLog:
			r.Reserved++
		case n.Kind == "malformed":
			r.Malformed++
		case path.Base(name) == "SKILL.md":
			r.Skills++
		case n.Kind == "untyped":
			r.Plain++
		}
		evidence := document.AssessOKF(n, now)
		if n.Kind == "concept" || n.Kind == "untyped" {
			item.Evidence = &evidence
		}
		item.Warnings = append(item.Warnings, evidence.Warnings...)
		annotation := memoryOKFSummary(name, n, evidence, f.Selection)
		item.OKF = &annotation
		if len(item.Errors) > 0 && r.BaseState != "unknown" {
			r.BaseState = "fail"
		}
	}
	switch item.OKF.ProfileState {
	case "unknown":
		r.ProfileState = "unknown"
		if n.Kind != "malformed" {
			r.Coverage = "partial"
		}
	case "fail":
		if r.ProfileState != "unknown" {
			r.ProfileState = "fail"
		}
	}
	if r.Mode == okfLog {
		if err := chargeOKFLog(budget, item); err != nil {
			return err
		}
	}
	r.Items = append(r.Items, item)
	return nil
}
