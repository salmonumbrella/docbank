package document

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"gopkg.in/yaml.v3"
)

// OKFEvidence describes claims in the original frontmatter. A recorded tier
// cannot establish that anyone reviewed the bytes of this particular version.
type OKFEvidence struct {
	RecordedTier        string      `json:"recorded_tier,omitempty"`
	ReviewApplicability string      `json:"review_applicability,omitempty"`
	Expiry              string      `json:"expiry,omitempty"`
	StaleAfter          string      `json:"stale_after,omitempty"`
	StaleAfterUTC       *time.Time  `json:"stale_after_utc,omitempty"`
	Status              string      `json:"status,omitempty"`
	SupersededBy        string      `json:"superseded_by,omitempty"`
	Generated           *OKFEvent   `json:"generated,omitempty"`
	Verified            []OKFEvent  `json:"verified,omitempty"`
	Sources             []OKFSource `json:"sources,omitempty"`
	Tags                []string    `json:"tags,omitempty"`
	Aliases             []string    `json:"aliases,omitempty"`
	Warnings            []string    `json:"warnings,omitempty"`
}

// OKFEvent retains a valid generation or verification claim.
type OKFEvent struct {
	By string    `json:"by"`
	At time.Time `json:"at"`
}

// OKFSource identifies a declared source. Resource may be a scope description.
type OKFSource struct {
	ID           string     `json:"id,omitempty"`
	Resource     string     `json:"resource"`
	Title        string     `json:"title,omitempty"`
	Author       string     `json:"author,omitempty"`
	LastModified *time.Time `json:"last_modified,omitempty"`
}

// AssessOKF reads original YAML nodes and one-hop scalar aliases. It never
// follows resources or replacement links. Only concepts receive lifecycle
// and review labels.
func AssessOKF(n OKFNote, now time.Time) OKFEvidence {
	var e OKFEvidence
	if n.Kind != "concept" && n.Kind != "untyped" {
		return e
	}
	e.Tags = e.stringList(okfField(n.Fields, "tags"), "invalid_tag")
	e.Aliases = e.stringList(okfField(n.Fields, "aliases"), "invalid_alias")
	e.checkUsageWindow(n.Fields)
	for _, node := range okfItems(okfField(n.Fields, "sources")) {
		e.addSource(node)
	}
	e.readEvents(n.Fields, n.Kind == "concept")
	if n.Kind == "concept" {
		e.lifecycle(n.Fields, now)
	}
	return e
}

// Keep diagnostics bounded even when a long list repeats a malformed entry.
func (e *OKFEvidence) warn(code string) {
	if !slices.Contains(e.Warnings, code) {
		e.Warnings = append(e.Warnings, code)
	}
}

// OKF §11.2 treats nulls, empty strings and empty lists as omitted keys.
// Empty mappings are present and must still satisfy their required fields.
func okfAbsent(n *yaml.Node) bool {
	if n == nil {
		return true
	}
	if n.Kind == yaml.ScalarNode {
		return n.Tag == "!!null" || n.Tag == "!!str" && n.Value == ""
	}
	return n.Kind == yaml.SequenceNode && len(n.Content) == 0
}

func okfItems(n *yaml.Node) []*yaml.Node {
	if okfAbsent(n) {
		return nil
	}
	if n.Kind == yaml.SequenceNode {
		return n.Content
	}
	return []*yaml.Node{n}
}

func (e *OKFEvidence) stringList(n *yaml.Node, warning string) []string {
	var values []string
	for _, item := range okfItems(n) {
		item = okfResolveScalarAlias(item)
		if value := okfString(item); strings.TrimSpace(value) != "" {
			values = append(values, value)
		} else if !okfAbsent(item) {
			e.warn(warning)
		}
	}
	return values
}

// Footnote labels are literal. A plain decimal can have an integer, float
// or string tag in yaml.v3, depending on its spelling and magnitude. Keep
// the digits exactly as written instead of converting through a number.
var okfDecimalID = regexp.MustCompile(`^[0-9]+$`)

func (e *OKFEvidence) sourceID(id *yaml.Node) string {
	if okfAbsent(id) {
		return ""
	}
	if id.Kind == yaml.ScalarNode && (id.Style == 0 || id.Tag == "!!int") && okfDecimalID.MatchString(id.Value) {
		return id.Value
	}
	if label := okfString(id); strings.TrimSpace(label) != "" {
		return label
	}
	e.warn("invalid_source_id")
	return ""
}

func (e *OKFEvidence) addSource(n *yaml.Node) {
	// A valid resource survives a bad optional signal. Preserve the literal
	// resource and ID so an exact citation lookup can use them unchanged.
	s := OKFSource{Resource: okfString(okfField(n, "resource"))}
	if strings.TrimSpace(s.Resource) == "" {
		e.warn("invalid_source")
		return
	}
	s.ID = e.sourceID(okfField(n, "id"))
	s.Title = okfString(okfField(n, "title"))
	if author := okfField(n, "author"); !okfAbsent(author) {
		if by := okfString(author); validOKFActor(by) {
			s.Author = by
		} else {
			e.warn("invalid_author")
		}
	}
	if modified := okfField(n, "last_modified"); !okfAbsent(modified) {
		if at, ok := parseOKFTime(modified); ok {
			s.LastModified = &at
		} else {
			e.warn("invalid_last_modified")
		}
	}
	e.checkUsageWindow(n)
	e.Sources = append(e.Sources, s)
}

func (e *OKFEvidence) checkUsageWindow(parent *yaml.Node) {
	window := okfField(parent, "usage_window")
	if okfAbsent(window) {
		return
	}
	start, end := okfField(window, "from"), okfField(window, "to")
	from, fromOK := parseOKFTime(start)
	to, toOK := parseOKFTime(end)
	if !fromOK || !toOK || to.Before(from) || to.Equal(from) && okfSubnano(end) < okfSubnano(start) {
		e.warn("invalid_usage_window")
	}
}

// OKF §7 leaves actor schemes open and the identity after ':' opaque.
func validOKFActor(by string) bool {
	i := strings.IndexAny(by, ":/")
	return i > 0 && strings.IndexFunc(by[:i], unicode.IsSpace) < 0 &&
		strings.TrimSpace(by[i+1:]) != "" && strings.IndexFunc(by, unicode.IsControl) < 0
}

func okfEvent(n *yaml.Node) (OKFEvent, bool) {
	by := okfString(okfField(n, "by"))
	at, ok := parseOKFTime(okfField(n, "at"))
	return OKFEvent{By: by, At: at}, ok && validOKFActor(by)
}

func (e *OKFEvidence) readEvents(fields *yaml.Node, concept bool) {
	generated := okfField(fields, "generated")
	var generatedFraction string
	if !okfAbsent(generated) {
		if event, ok := okfEvent(generated); ok {
			e.Generated = &event
			generatedFraction = okfSubnano(okfField(generated, "at"))
		} else {
			e.warn("invalid_generated")
		}
	}
	if concept {
		e.RecordedTier = "unverified"
		e.ReviewApplicability = "unknown"
	}
	// An unusable generation claim is different from an omitted one. Keep
	// historical reviews available to exact reviewer queries in either case.
	canPromote := concept && (okfAbsent(generated) || e.Generated != nil)
	for _, item := range okfItems(okfField(fields, "verified")) {
		event, ok := okfEvent(item)
		if !ok {
			e.warn("invalid_review")
			continue
		}
		e.Verified = append(e.Verified, event)
		if !canPromote {
			continue
		}
		if g := e.Generated; g != nil {
			if event.At.Before(g.At) || event.At.Equal(g.At) && okfSubnano(okfField(item, "at")) < generatedFraction {
				continue
			}
		}
		if strings.HasPrefix(event.By, "human:") {
			e.RecordedTier = "human-reviewed"
		} else if e.RecordedTier == "unverified" {
			e.RecordedTier = "machine-confirmed"
		}
	}
}

func (e *OKFEvidence) lifecycle(fields *yaml.Node, now time.Time) {
	e.Status = "stable"
	if status := okfField(fields, "status"); !okfAbsent(status) {
		e.Status = okfString(status)
		switch e.Status {
		case "stable", "draft", "deprecated":
		default:
			if e.Status == "" {
				e.Status = "unknown"
			}
			e.warn("unknown_status")
		}
	}
	if next := okfField(fields, "superseded_by"); e.Status == "deprecated" && !okfAbsent(next) {
		target := okfString(next)
		if u, err := url.Parse(target); err != nil || u.Path == "" || strings.IndexFunc(target, unicode.IsSpace) >= 0 {
			e.warn("invalid_superseded_by")
		} else {
			e.SupersededBy = target
		}
	}

	deadline := okfField(fields, "stale_after")
	if okfAbsent(deadline) {
		e.Expiry = "missing"
		return
	}
	if deadline.Kind == yaml.ScalarNode {
		e.StaleAfter = deadline.Value
	}
	at, ok := parseOKFTime(deadline)
	// Round a finer deadline up to the first representable clock tick.
	if ok && okfSubnano(deadline) != "" {
		at = at.Add(time.Nanosecond)
	}
	if !ok || at.Year() > 9999 {
		e.Expiry = "malformed"
		e.warn("invalid_stale_after")
		return
	}
	e.StaleAfterUTC = &at
	e.Expiry = "stale"
	if now.Before(at) {
		e.Expiry = "fresh"
	}
}

// For equal time.Time values compare the remaining RFC 3339 digits as
// decimal fractions. Removing trailing zeros makes lexical order exact.
func okfSubnano(n *yaml.Node) string {
	_, fraction, ok := strings.Cut(n.Value, ".")
	if !ok {
		return ""
	}
	end := strings.IndexAny(fraction, "Zz+-")
	if end <= 9 {
		return ""
	}
	return strings.TrimRight(fraction[9:end], "0")
}

// time.Parse alone also accepts a one-digit hour, comma fractions and
// offsets such as +24:00 or +00:60. Limit the syntax before calendar checks.
var okfDateTime = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}[Tt]\d{2}:\d{2}:\d{2}(\.\d+)?([Zz]|[+-]([01]\d|2[0-3]):[0-5]\d)$`)

func parseOKFTime(n *yaml.Node) (time.Time, bool) {
	if n == nil || n.Kind != yaml.ScalarNode || n.Tag != "!!str" && n.Tag != "!!timestamp" {
		return time.Time{}, false
	}
	value := n.Value
	if len(value) == len(time.DateOnly) {
		at, err := time.Parse(time.DateOnly, value)
		return at, err == nil
	}
	if !okfDateTime.MatchString(value) {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, strings.ToUpper(value))
	// Normalizing an offset can put the UTC year outside the JSON wire range.
	at = at.UTC()
	return at, err == nil && at.Year() >= 0 && at.Year() <= 9999
}
