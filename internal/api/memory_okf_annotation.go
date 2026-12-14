package api

import (
	"context"
	"errors"
	"path"
	"time"

	"go.kenn.io/docbank/document"
	"go.kenn.io/docbank/internal/store"
)

// MemoryOKFAnnotation summarizes claims from one verified original. Only
// concepts carry lifecycle fields. Findings never contain YAML or parser text.
type MemoryOKFAnnotation struct {
	Kind                string   `json:"kind" enum:"concept,index,log,untyped,malformed,unavailable"`
	ProfileState        string   `json:"profile_state" enum:"ordinary,pass,fail,exempt,unknown"`
	Expiry              string   `json:"expiry,omitzero" enum:"fresh,stale,missing,malformed,unknown"`
	Status              string   `json:"status,omitzero" enum:"draft,stable,deprecated,unknown"`
	RecordedTier        string   `json:"recorded_tier,omitzero" enum:"unverified,machine-confirmed,human-reviewed,unknown"`
	ReviewApplicability string   `json:"review_applicability,omitzero" enum:"unknown"`
	Findings            []string `json:"findings" maxItems:"8"`
}

type okfSelection struct {
	Profile                                 string
	Selected, SkillResource, OwnershipKnown bool
	budget                                  bool
}

func memoryOKFProfile(d Deps, collectionID string) string {
	return d.Cfg.EffectiveMemoryOKFProfile(collectionID)
}

// One resolver per request and collection. Never cache a decision across
// policy changes, observations or requests.
type okfResolver struct {
	deps      Deps
	remaining int
	probes    map[string]okfOwnership
	probe     func(context.Context, store.MemoryScope, string) (bool, bool)
}

type okfOwnership struct{ present, known bool }

func newOKFResolver(d Deps) *okfResolver {
	r := &okfResolver{deps: d, remaining: -1, probes: make(map[string]okfOwnership)}
	r.probe = r.skillObservation
	return r
}

// A cursor alone cannot prove that a skill is still present. A missing
// cursor alone cannot prove absence either (the file may be pending).
func (r *okfResolver) skillObservation(ctx context.Context, scope store.MemoryScope, name string) (bool, bool) {
	w := activeMemoryWatch(r.deps, scope.WatchName, scope.CollectionID)
	if w == nil {
		return false, false
	}
	s := r.deps.Store
	ref, err := s.MemoryObservation(ctx, scope.CollectionID, name)
	if errors.Is(err, store.ErrNotFound) {
		return false, w.VerifyMemoryAbsence(ctx, name) == nil
	}
	if err != nil || ref.Path != name || ref.CollectionID != scope.CollectionID || ref.VaultID != scope.VaultID {
		return false, false
	}
	current, err := s.ResolveMemoryCurrent(ctx, scope, ref.LineageID)
	if err != nil || !current.Equal(ref) || w.VerifyMemoryEntry(ctx, name, ref.Size) != nil {
		return false, false
	}
	return true, true
}

// Call only for an authorized current observation under a pinned scan epoch.
// SKILL.md defines its own profile, even when nested in a different skill.
func (r *okfResolver) resolveOKFSelection(ctx context.Context, scope store.MemoryScope, ref store.MemoryObservation) okfSelection {
	if scope.Eligible == nil || ref.CollectionID != scope.CollectionID || ref.VaultID != scope.VaultID || !ValidMemorySourceRef(ref.Path) || !scope.Eligible(ref.Path) {
		return okfSelection{}
	}
	sel := okfSelection{Profile: memoryOKFProfile(r.deps, ref.CollectionID), Selected: r.deps.Cfg.MemoryCuratedPath(ref.CollectionID, ref.Path)}
	if sel.Profile == "base" || okfIndependentPath(ref.Path) {
		sel.OwnershipKnown = true
		return sel
	}
	for dir := path.Dir(ref.Path); ; dir = path.Dir(dir) {
		name := path.Join(dir, "SKILL.md")
		if ctx.Err() != nil || !scope.Eligible(name) {
			return sel
		}
		ownership, ok := r.probes[name]
		if !ok {
			if r.remaining == 0 {
				sel.budget = true
				return sel
			}
			if r.remaining > 0 {
				r.remaining--
			}
			ownership.present, ownership.known = r.probe(ctx, scope, name)
			r.probes[name] = ownership
		}
		if !ownership.known {
			return sel
		}
		if ownership.present || dir == "." {
			sel.OwnershipKnown = true
			sel.SkillResource = ownership.present
			return sel
		}
	}
}

func okfIndependentPath(name string) bool {
	switch path.Base(name) {
	case "index.md", "log.md", "SKILL.md":
		return true
	}
	return false
}

const (
	maxOKFFindings = 8
	maxOKFProbes   = 32
)

func (a *MemoryOKFAnnotation) addFindings(prefix string, codes ...string) {
	for _, code := range codes {
		if len(a.Findings) == maxOKFFindings {
			return
		}
		if len(prefix)+len(code) > 64 || prefix == "base." && code == "missing_type" {
			continue
		}
		a.Findings = append(a.Findings, prefix+code)
	}
}

func annotateMemoryOKFForSelection(ref store.MemoryObservation, raw []byte, sel okfSelection, now time.Time) MemoryOKFAnnotation {
	n := document.ParseOKF(ref.Path, raw)
	e := document.AssessOKF(n, now)
	return memoryOKFSummary(ref.Path, n, e, sel)
}

func memoryOKFSummary(name string, n document.OKFNote, e document.OKFEvidence, sel okfSelection) MemoryOKFAnnotation {
	a := MemoryOKFAnnotation{Kind: n.Kind, ProfileState: "unknown", Findings: []string{}}
	if n.Kind == "concept" {
		a.Expiry, a.RecordedTier, a.ReviewApplicability = e.Expiry, e.RecordedTier, e.ReviewApplicability
		switch e.Status {
		case "draft", "stable", "deprecated":
			a.Status = e.Status
		default:
			a.Status = "unknown"
		}
	}
	a.addFindings("base.", n.Errors...)
	switch {
	case sel.Profile == "base":
		a.ProfileState = "ordinary"
	case sel.OwnershipKnown || okfIndependentPath(name):
		state, findings := document.CheckCurated(name, n, sel.Selected, sel.SkillResource)
		a.ProfileState = state
		a.addFindings("profile.", findings...)
	case sel.budget:
		a.addFindings("coverage.", "budget")
	}
	a.addFindings("base.", n.Warnings...)
	a.addFindings("base.", e.Warnings...)
	return a
}

func unavailableOKF(reason string) *MemoryOKFAnnotation {
	return &MemoryOKFAnnotation{Kind: "unavailable", ProfileState: "unknown", Findings: []string{"coverage." + reason}}
}

// Historical selection cannot recover ancestor observations as of an old
// receipt. Keep the original's claims even when live discovery is suspended.
func (r memoryReader) readOKF(ctx context.Context, ref store.MemoryObservation, raw []byte, historical bool) (MemoryOKFAnnotation, error) {
	d := r.deps
	if historical {
		sel := okfSelection{Profile: memoryOKFProfile(d, ref.CollectionID), Selected: d.Cfg.MemoryCuratedPath(ref.CollectionID, ref.Path)}
		return annotateMemoryOKFForSelection(ref, raw, sel, r.cursors.now()), ctx.Err()
	}
	scope, err := resolveMemoryScope(ctx, d, ref.CollectionID)
	if errors.Is(err, errMemoryCollectionUnavailable) {
		return MemoryOKFAnnotation{}, store.ErrNotFound
	}
	if err != nil {
		return MemoryOKFAnnotation{}, err
	}
	epoch, err := d.Store.MemoryEpoch(scope)
	if err != nil {
		return MemoryOKFAnnotation{}, err
	}
	resolver := newOKFResolver(d)
	resolver.remaining = maxOKFProbes
	sel := resolver.resolveOKFSelection(ctx, scope, ref)
	a := annotateMemoryOKFForSelection(ref, raw, sel, r.cursors.now())
	if err := checkOKFEpoch(d, scope, epoch); err != nil {
		return MemoryOKFAnnotation{}, err
	}
	return a, ctx.Err()
}

func checkOKFEpoch(d Deps, scope store.MemoryScope, epoch string) error {
	current, err := d.Store.MemoryEpoch(scope)
	if err != nil {
		return err
	}
	if epoch == "" || current != epoch {
		return store.ErrMemoryStale
	}
	return nil
}

func checkOKFCurrent(ctx context.Context, d Deps, scope store.MemoryScope, ref store.MemoryObservation) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if scope.Eligible == nil || ref.CollectionID != scope.CollectionID || ref.VaultID != scope.VaultID || !scope.Eligible(ref.Path) {
		return store.ErrNotFound
	}
	current, err := d.Store.ResolveMemoryCurrent(ctx, scope, ref.LineageID)
	if errors.Is(err, store.ErrMemoryMissing) {
		return store.ErrMemoryStale
	}
	if err != nil {
		return err
	}
	if !ref.Equal(current) {
		return store.ErrMemoryStale
	}
	return nil
}

// An annotation contains only fixed codes. Even 8 findings of 64 bytes
// each fit within 1 KiB. At most 20 full annotations plus 80 budget markers
// (under 128 bytes each including the field name) fit within 48 KiB.
func annotateMemoryPage(ctx context.Context, d Deps, scope store.MemoryScope, epoch string, items []MemorySource, now time.Time) error {
	resolver := newOKFResolver(d)
	resolver.remaining = maxOKFProbes
	opens, remaining := 20, int64(8<<20)
	for i := range items {
		item := &items[i]
		if err := ctx.Err(); err != nil {
			return err
		}
		ref := item.MemoryObservation
		if opens == 0 || ref.Size < 0 || ref.Size > document.MaxTextNavigationBytes || ref.Size > remaining {
			item.OKF = unavailableOKF("budget")
			continue
		}
		if err := checkOKFEpoch(d, scope, epoch); err != nil {
			return err
		}
		opens--
		remaining -= ref.Size
		f, err := resolver.loadOKFFile(ctx, scope, store.MemoryHit{MemoryObservation: ref, Readiness: item.Readiness})
		if err != nil {
			return err
		}
		if f.Unavailable {
			item.OKF = unavailableOKF("unavailable")
			continue
		}
		a := annotateMemoryOKFForSelection(ref, f.Raw, f.Selection, now)
		item.OKF = &a
	}
	return ctx.Err()
}

type okfFile struct {
	Ref                       store.MemoryObservation
	Raw                       []byte
	Readiness, ExcludedReason string
	Unavailable               bool
	Selection                 okfSelection
}

// okfExclusionReason is also used by discovery before loading any bytes.
// Only an explicit restriction means retrieval_excluded. Missing lexical
// evidence and pending work are distinct from that policy decision.
func okfExclusionReason(hit store.MemoryHit) string {
	switch hit.Readiness {
	case "not_indexed", "retrieval_excluded":
		return hit.Readiness
	}
	return ""
}

func (r *okfResolver) loadOKFFile(ctx context.Context, scope store.MemoryScope, hit store.MemoryHit) (okfFile, error) {
	d := r.deps
	ref := hit.MemoryObservation
	if err := checkOKFCurrent(ctx, d, scope, ref); err != nil {
		return okfFile{}, okfCurrentError(err)
	}
	f := okfFile{Ref: ref, Readiness: hit.Readiness, ExcludedReason: okfExclusionReason(hit)}
	if ref.Size < 0 || ref.Size > document.MaxTextNavigationBytes || d.Processing == nil {
		f.Unavailable = true
		return f, nil
	}
	raw, err := d.Processing.ReadMemorySource(ctx, ref)
	if ctx.Err() != nil {
		return okfFile{}, ctx.Err()
	}
	if err != nil {
		if errors.Is(err, store.ErrMemoryUnavailable) || errors.Is(err, store.ErrNotFound) {
			return okfFile{}, store.ErrMemoryStale
		}
		f.Unavailable = true
		return f, nil
	}
	f.Raw = raw
	f.Selection = r.resolveOKFSelection(ctx, scope, ref)
	if err := ctx.Err(); err != nil {
		return okfFile{}, err
	}
	return f, nil
}

func okfCurrentError(err error) error {
	if errors.Is(err, store.ErrMemoryMissing) || errors.Is(err, store.ErrMemoryUnavailable) {
		return store.ErrMemoryStale
	}
	return err
}
