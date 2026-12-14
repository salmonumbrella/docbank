package api

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"net/url"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"go.kenn.io/docbank/internal/canonical"
	"go.kenn.io/docbank/internal/processing"
	"go.kenn.io/docbank/internal/store"
)

type ListMemoryLinksRequest struct {
	CollectionID string `json:"collection_id"`
	Direction    string `json:"direction" enum:"from,to,broken"`
	LineageID    string `json:"lineage_id,omitzero"`
	Status       string `json:"status,omitzero" enum:"resolved,unresolved,ambiguous"`
	SourceKind   string `json:"source_kind,omitzero" enum:"note,index,log"`
	Limit        int    `json:"limit,omitzero" minimum:"1" maximum:"100"`
	Cursor       string `json:"cursor,omitzero"`
}

type ListMemoryLinksReport struct {
	CollectionID      string            `json:"collection_id"`
	Direction         string            `json:"direction"`
	LineageID         string            `json:"lineage_id,omitzero"`
	Status            string            `json:"status,omitzero"`
	SourceKind        string            `json:"source_kind,omitzero"`
	Population        string            `json:"population" enum:"indexed"`
	ReferringLineages int               `json:"referring_lineages"`
	ReferringNotes    int               `json:"referring_notes"`
	Occurrences       int               `json:"occurrences"`
	BySourceKind      []MemoryLinkCount `json:"by_source_kind"`
	Items             []MemoryLinkItem  `json:"items"`
	NextCursor        string            `json:"next_cursor,omitzero"`
	Truncated         bool              `json:"truncated"`
}

type MemoryLinkCount struct {
	SourceKind        string `json:"source_kind"`
	ReferringLineages int    `json:"referring_lineages"`
	Occurrences       int    `json:"occurrences"`
}

// MemoryLinkItem identifies the current target of an authored link. A dated
// mention cannot establish which version or lineage occupied a path that day.
type MemoryLinkItem struct {
	processing.AuthoredLink

	Source          store.MemoryObservation  `json:"source"`
	SourceReadiness string                   `json:"source_readiness"`
	SourceKind      string                   `json:"source_kind" enum:"note,index,log"`
	OKFKind         string                   `json:"okf_kind"`
	EditorialDate   string                   `json:"editorial_date,omitzero"`
	Status          string                   `json:"status" enum:"resolved,unresolved,ambiguous"`
	Resolution      string                   `json:"resolution,omitzero"`
	OKFEdge         bool                     `json:"okf_edge"`
	Target          *store.MemoryObservation `json:"target,omitempty"`
	TargetReadiness string                   `json:"target_readiness,omitzero"`
}

func (q ListMemoryLinksRequest) Validate() error {
	if !q.valid() || canonical.ValidateUUIDv4(q.CollectionID) != nil ||
		q.LineageID != "" && canonical.ValidateUUIDv4(q.LineageID) != nil {
		return processing.ErrMemoryInvalid
	}
	return nil
}

func (q ListMemoryLinksRequest) valid() bool {
	switch q.Direction {
	case "from", "to":
		if q.LineageID == "" || q.Direction == "to" && q.Status != "" && q.Status != "resolved" {
			return false
		}
	case "broken":
		if q.LineageID != "" || q.Status == "resolved" {
			return false
		}
	default:
		return false
	}
	switch q.Status {
	case "", "resolved", "unresolved", "ambiguous":
	default:
		return false
	}
	switch q.SourceKind {
	case "", "note", "index", "log":
	default:
		return false
	}
	return q.Limit >= 0 && q.Limit <= 100
}

// listLinks computes a complete, ordered result. The route binds its offset
// to the authorized snapshot and pages only after all counts are known.
func listLinks(ctx context.Context, notes []discoveryNote, q ListMemoryLinksRequest) (ListMemoryLinksReport, error) {
	if err := ctx.Err(); err != nil {
		return ListMemoryLinksReport{}, err
	}
	if !q.valid() {
		return ListMemoryLinksReport{}, processing.ErrMemoryInvalid
	}
	idx, err := indexLinkNotes(ctx, notes, q)
	if err != nil {
		return ListMemoryLinksReport{}, err
	}
	r := ListMemoryLinksReport{
		CollectionID: q.CollectionID, Direction: q.Direction, LineageID: q.LineageID,
		Status: q.Status, SourceKind: q.SourceKind, Population: "indexed",
		BySourceKind: []MemoryLinkCount{{SourceKind: "note"}, {SourceKind: "index"}, {SourceKind: "log"}},
		Items:        []MemoryLinkItem{},
	}
	if r.CollectionID == "" && len(idx.sources) > 0 {
		r.CollectionID = idx.sources[0].Ref.CollectionID
	}
	for _, src := range idx.sources {
		if err := ctx.Err(); err != nil {
			return ListMemoryLinksReport{}, err
		}
		if q.Direction == "from" && src.Ref.LineageID != q.LineageID {
			continue
		}
		count := &r.BySourceKind[0]
		switch src.Metadata.Kind {
		case "index":
			count = &r.BySourceKind[1]
		case "log":
			count = &r.BySourceKind[2]
		}
		if q.SourceKind != "" && q.SourceKind != count.SourceKind {
			continue
		}
		before := len(r.Items)
		if err := idx.appendLinks(ctx, src, q, count.SourceKind, &r); err != nil {
			return ListMemoryLinksReport{}, err
		}
		if delta := len(r.Items) - before; delta != 0 {
			count.ReferringLineages++
			count.Occurrences += delta
			r.ReferringLineages++
		}
	}
	r.ReferringNotes = r.BySourceKind[0].ReferringLineages
	r.Occurrences = len(r.Items)
	return r, nil
}

// Keep a bound on the full result before the transport's per-page byte cap.
// A short repeated reference can point at a very long destination.
const maxDiscoveryLinkItems = 65536

func (idx *memoryLinkIndex) appendLinks(ctx context.Context, src *discoveryNote, q ListMemoryLinksRequest, role string, r *ListMemoryLinksReport) error {
	links, err := processing.MemoryLinks(ctx, src.Markdown)
	if err != nil {
		return err
	}
	fields, err := memoryPathFields(src)
	if err != nil {
		return err
	}
	if len(fields)+len(links) > processing.MaxMemoryLinks {
		return processing.ErrMemoryLimit
	}
	var entries []MemoryLogEntry
	if role == "log" {
		entries, _, err = walkMemoryLog(ctx, src.Markdown.Raw, src.Markdown)
		if err != nil {
			return err
		}
	}
	for _, link := range append(fields, links...) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(link.Destination)+len(link.Fragment) > idx.remaining {
			return processing.ErrMemoryLimit
		}
		idx.remaining -= len(link.Destination) + len(link.Fragment)
		item := MemoryLinkItem{AuthoredLink: link, Source: src.Ref, SourceReadiness: src.Readiness,
			SourceKind: role, OKFKind: src.Metadata.Kind, Status: "unresolved"}
		idx.resolve(src, &item)
		if q.Direction == "to" && (item.Target == nil || item.Target.LineageID != q.LineageID) ||
			q.Direction == "broken" && item.Target != nil || q.Status != "" && q.Status != item.Status {
			continue
		}
		for len(entries) > 0 && entries[0].End <= link.Start {
			entries = entries[1:]
		}
		if len(entries) > 0 && entries[0].Start <= link.Start && link.End <= entries[0].End {
			item.EditorialDate = entries[0].Date
		}
		if len(r.Items) == maxDiscoveryLinkItems {
			return processing.ErrMemoryLimit
		}
		r.Items = append(r.Items, item)
	}
	return nil
}

type memoryLinkIndex struct {
	sources          []*discoveryNote
	paths            map[string]*discoveryNote
	basenames, names map[string]memoryLinkCandidate
	remaining        int
}

type memoryLinkCandidate struct {
	note      *discoveryNote
	method    string
	ambiguous bool
}

func addLinkName(names map[string]memoryLinkCandidate, key, method string, n *discoveryNote) {
	if key == "" {
		return
	}
	if prior, found := names[key]; found {
		if prior.note != n {
			prior.ambiguous = true
			names[key] = prior
		}
		return
	}
	names[key] = memoryLinkCandidate{note: n, method: method}
}

func indexLinkNotes(ctx context.Context, notes []discoveryNote, q ListMemoryLinksRequest) (memoryLinkIndex, error) {
	idx := memoryLinkIndex{
		paths:     make(map[string]*discoveryNote),
		basenames: make(map[string]memoryLinkCandidate),
		names:     make(map[string]memoryLinkCandidate),
		remaining: 64 << 20,
	}
	seen := make(map[string]*discoveryNote)
	for i := range notes {
		if err := ctx.Err(); err != nil {
			return memoryLinkIndex{}, err
		}
		n := &notes[i]
		if !n.Eligible || n.Reason != "" || n.Readiness == "not_indexed" || n.Readiness == "retrieval_excluded" {
			continue
		}
		if n.Unavailable {
			return memoryLinkIndex{}, store.ErrMemoryUnknown
		}
		if q.CollectionID != "" && q.CollectionID != n.Ref.CollectionID || len(idx.sources) > 0 && (idx.sources[0].Ref.CollectionID != n.Ref.CollectionID || idx.sources[0].Ref.VaultID != n.Ref.VaultID) {
			return memoryLinkIndex{}, store.ErrMemoryUnavailable
		}
		if prior := seen[n.Ref.LineageID]; prior != nil {
			if !prior.Ref.Equal(n.Ref) || prior.Readiness != n.Readiness {
				return memoryLinkIndex{}, store.ErrMemoryStale
			}
			continue
		}
		if idx.paths[n.Ref.Path] != nil {
			return memoryLinkIndex{}, store.ErrMemoryStale
		}
		seen[n.Ref.LineageID] = n
		idx.paths[n.Ref.Path] = n
		idx.sources = append(idx.sources, n)
		base := path.Base(n.Ref.Path)
		addLinkName(idx.basenames, strings.TrimSuffix(base, path.Ext(base)), "basename", n)
		addLinkName(idx.names, n.Metadata.Title, "title", n)
		for _, alias := range n.Evidence.Aliases {
			addLinkName(idx.names, alias, "alias", n)
		}
	}
	if q.LineageID != "" && seen[q.LineageID] == nil {
		return memoryLinkIndex{}, store.ErrMemoryUnavailable
	}
	slices.SortFunc(idx.sources, func(a, b *discoveryNote) int { return cmp.Compare(a.Ref.Path, b.Ref.Path) })
	return idx, nil
}

func (idx *memoryLinkIndex) resolve(src *discoveryNote, item *MemoryLinkItem) {
	c := idx.lookup(src, item.AuthoredLink)
	if c.ambiguous {
		item.Status = "ambiguous"
		return
	}
	if c.note == nil {
		return
	}
	if item.Fragment != "" {
		heading, err := url.PathUnescape(item.Fragment)
		if err != nil || !utf8.ValidString(heading) || strings.ContainsRune(heading, 0) {
			return
		}
		if _, err = c.note.Markdown.Section(&heading, nil); err != nil {
			if errors.Is(err, processing.ErrMemoryAmbiguous) {
				item.Status = "ambiguous"
			}
			return
		}
	}
	item.Status, item.Resolution = "resolved", c.method
	item.Target, item.TargetReadiness = &c.note.Ref, c.note.Readiness
	item.OKFEdge = src.Metadata.Kind == "concept" && c.note.Metadata.Kind == "concept" &&
		item.Kind != "wikilink" && c.method == "exact"
}

func (idx *memoryLinkIndex) lookup(src *discoveryNote, link processing.AuthoredLink) memoryLinkCandidate {
	if link.Destination == "" && link.Fragment != "" {
		return memoryLinkCandidate{note: src, method: "exact"}
	}
	raw := link.Destination
	name, err := url.PathUnescape(raw)
	if err != nil || name == "" || !utf8.ValidString(name) || strings.ContainsAny(name, "\\\x00:") ||
		strings.HasPrefix(name, "//") || strings.HasSuffix(name, "/") || strings.HasPrefix(name, "~/") ||
		path.Base(name) == "." || path.Base(name) == ".." ||
		strings.Count(name, "/") != strings.Count(raw, "/") {
		return memoryLinkCandidate{}
	}
	// A relative ".." may stay inside the bundle. Reject encoded traversal
	// before cleaning so a hostile spelling cannot silently select a sibling.
	if strings.Contains(raw, "%") {
		for part := range strings.SplitSeq(name, "/") {
			var segment string
			segment, raw, _ = strings.Cut(raw, "/")
			if part == ".." && segment != ".." {
				return memoryLinkCandidate{}
			}
		}
	}
	dir := path.Dir(src.Ref.Path)
	if strings.HasPrefix(name, "/") {
		dir = "."
	}
	key := path.Join(dir, strings.TrimPrefix(name, "/"))
	if key == ".." || strings.HasPrefix(key, "../") || key == "." {
		return memoryLinkCandidate{}
	}
	if exact := idx.paths[key]; exact != nil {
		return memoryLinkCandidate{note: exact, method: "exact"}
	}
	// A fully specified path must never jump to a different visible note.
	if path.Ext(name) != "" {
		return memoryLinkCandidate{}
	}
	if local := idx.paths[key+".md"]; local != nil {
		return memoryLinkCandidate{note: local, method: "omitted_extension"}
	}
	if strings.Contains(name, "/") {
		return memoryLinkCandidate{}
	}
	if c, ok := idx.basenames[name]; ok {
		return c
	}
	return idx.names[name]
}

// memoryPathFields visits only OKF path-bearing fields in authored order.
// A sources resource may instead be prose or a URI. Never use it to infer
// verification, a citation match or a link from arbitrary extension keys.
func memoryPathFields(src *discoveryNote) ([]processing.AuthoredLink, error) {
	fields, span := src.Metadata.Fields, src.Markdown.Frontmatter
	if src.Metadata.Kind != "concept" || fields == nil || span == nil {
		return nil, nil
	}
	payload := src.Markdown.Raw[span.Start:span.End]
	var links []processing.AuthoredLink
	// YAML columns count runes. Advance monotonically, even for a long
	// single-line sequence containing many resource mappings.
	line, column, pos := 1, 1, 0
	add := func(kind string, n *yaml.Node) error {
		// The OKF reader permits one scalar alias hop. Keep the occurrence at the
		// use site and never traverse an aliased mapping or sequence.
		value := n
		if n.Kind == yaml.AliasNode {
			value = n.Alias
		}
		if value == nil || value.Kind != yaml.ScalarNode || value.Tag != "!!str" || value.Value == "" ||
			processing.ExternalMemoryLink(value.Value) || strings.IndexFunc(value.Value, unicode.IsSpace) >= 0 {
			return nil
		}
		if len(links) == processing.MaxMemoryLinks {
			return processing.ErrMemoryLimit
		}
		for pos < len(payload) && (line < n.Line || line == n.Line && column < n.Column) {
			if width := memoryYAMLBreak(payload[pos:]); width != 0 {
				pos += width
				line++
				column = 1
			} else {
				_, size := utf8.DecodeRune(payload[pos:])
				pos += size
				column++
			}
		}
		if line != n.Line || column != n.Column {
			return processing.ErrMemoryInvalid
		}
		size := memoryPathScalarSize(payload[pos:], n)
		if size == 0 {
			return processing.ErrMemoryInvalid
		}
		dest, fragment, _ := strings.Cut(value.Value, "#")
		links = append(links, processing.AuthoredLink{Kind: kind, Destination: dest, Fragment: fragment, Start: span.Start + pos, End: span.Start + pos + size})
		return nil
	}
	for i := 0; i < len(fields.Content); i += 2 {
		key, value := fields.Content[i], fields.Content[i+1]
		if key.Kind != yaml.ScalarNode || key.Tag != "!!str" {
			continue
		}
		switch key.Value {
		case "resource", "computation", "superseded_by":
			if key.Value == "superseded_by" && src.Evidence.SupersededBy == "" {
				continue
			}
			if err := add(key.Value, value); err != nil {
				return nil, err
			}
		case "sources", "executor", "attester":
			items := []*yaml.Node{value}
			if key.Value == "sources" && value.Kind == yaml.SequenceNode {
				items = value.Content
			}
			for _, item := range items {
				if item.Kind != yaml.MappingNode {
					continue
				}
				for j := 0; j < len(item.Content); j += 2 {
					if k := item.Content[j]; k.Kind == yaml.ScalarNode && k.Value == "resource" {
						if err := add(key.Value+".resource", item.Content[j+1]); err != nil {
							return nil, err
						}
					}
				}
			}
		}
	}
	return links, nil
}

// Match yaml.v3's mark advancement without normalizing the original bytes.
// CRLF is a single line break even though it occupies two bytes.
func memoryYAMLBreak(raw []byte) int {
	r, size := utf8.DecodeRune(raw)
	switch r {
	case '\r':
		if len(raw) > 1 && raw[1] == '\n' {
			return 2
		}
	case '\n', '\u0085', '\u2028', '\u2029':
	default:
		return 0
	}
	return size
}

// yaml.Node locates the first token but provides no ending offset.
// Include authored properties and quotes in the span and exclude comments.
func memoryPathScalarSize(raw []byte, n *yaml.Node) int {
	if n.Kind == yaml.AliasNode && bytes.HasPrefix(raw, []byte("*"+n.Value)) {
		return len(n.Value) + 1
	}
	start := len(raw)
	for len(raw) > 0 && (raw[0] == '!' || raw[0] == '&') {
		i := bytes.IndexAny(raw, " \t\r\n")
		if i < 0 {
			return 0
		}
		raw = bytes.TrimLeft(raw[i:], " \t\r\n")
	}
	if n.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		end := bytes.IndexAny(raw, "\r\n\u0085\u2028\u2029")
		if end < 0 {
			return 0
		}
		raw = bytes.TrimLeft(raw[end+memoryYAMLBreak(raw[end:]):], " \t")
	}
	prefix := start - len(raw)
	if len(raw) == 0 {
		return 0
	}
	if n.Style&(yaml.SingleQuotedStyle|yaml.DoubleQuotedStyle) != 0 {
		quote := raw[0]
		if quote != '\'' && quote != '"' {
			return 0
		}
		for i := 1; i < len(raw); i++ {
			if quote == '"' && raw[i] == '\\' {
				i++
				continue
			}
			if raw[i] != quote {
				continue
			}
			if quote == '\'' && i+1 < len(raw) && raw[i+1] == quote {
				i++
				continue
			}
			return prefix + i + 1
		}
		return 0
	}
	if bytes.HasPrefix(raw, []byte(n.Value)) {
		return prefix + len(n.Value)
	}
	return 0
}
