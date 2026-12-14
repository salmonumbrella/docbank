package processing

import (
	"context"
	"slices"
	"time"

	"gopkg.in/yaml.v3"

	"go.kenn.io/docbank/document"
)

// MemoryAttribution preserves every declared slot, including invalid entries.
// All indices are zero-based positions in Sources. A singleton occupies slot 0.
type MemoryAttribution struct {
	Sources        []document.OKFSource  `json:"sources"`
	UnkeyedIndices []int                 `json:"unkeyed_indices"`
	ShapeErrors    []int                 `json:"shape_errors"`
	DuplicateIDs   []string              `json:"duplicate_ids"`
	Labels         []MemoryCitationLabel `json:"labels"`
}

type MemoryCitationLabel struct {
	Label         string               `json:"label"`
	Status        string               `json:"status" enum:"matched,unmatched,ambiguous,invalid_resource"`
	Resource      string               `json:"resource,omitzero"`
	SourceIndices []int                `json:"source_indices"`
	Count         int                  `json:"count"`
	Spans         []MemoryCitationSpan `json:"spans"`
}

// MemoryCitationSpan includes the literal delimiters in the original bytes.
type MemoryCitationSpan struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

// InspectMemoryCitations joins prose labels and declarations from the same
// verified original. A unique match records attribution only, never support.
func InspectMemoryCitations(ctx context.Context, m MemoryMarkdown, n document.OKFNote) (MemoryAttribution, error) {
	if err := ctx.Err(); err != nil {
		return MemoryAttribution{}, err
	}
	if n.Kind == "unavailable" || slices.Contains(n.Warnings, "header_too_large") || len(m.Raw) > document.MaxTextNavigationBytes {
		return MemoryAttribution{}, ErrMemoryLimit
	}
	if m.BodyStart < 0 || m.BodyStart > len(m.Raw) || m.BodyStart != n.BodyStart ||
		(m.Frontmatter == nil) != (n.Fields == nil) {
		return MemoryAttribution{}, ErrMemoryInvalid
	}
	if m.Unclosed {
		// OKF flags every unmatched opening rule. Use the link scanner's
		// distinction between a thematic break and an unfinished mapping.
		if memoryUnclosedField.Match(m.Raw[m.BodyStart:]) {
			return MemoryAttribution{}, ErrMemoryInvalid
		}
	} else if n.Kind == "malformed" || len(n.Errors) != 0 {
		return MemoryAttribution{}, ErrMemoryInvalid
	}
	var r MemoryAttribution
	indices, err := r.indexSources(ctx, n.Fields)
	if err != nil {
		return MemoryAttribution{}, err
	}
	spans, err := memoryCitationSpans(ctx, m)
	if err != nil {
		return MemoryAttribution{}, err
	}
	seen := make(map[string]int)
	for _, span := range spans {
		if err := ctx.Err(); err != nil {
			return MemoryAttribution{}, err
		}
		id := string(m.Raw[span.Start+2 : span.End-1])
		i, ok := seen[id]
		if !ok {
			i = len(r.Labels)
			seen[id] = i
			label := MemoryCitationLabel{Label: id, SourceIndices: indices[id]}
			switch len(label.SourceIndices) {
			case 0:
				label.Status = "unmatched"
			case 1:
				label.Resource = r.Sources[label.SourceIndices[0]].Resource
				if label.Resource == "" {
					label.Status = "invalid_resource"
				} else {
					label.Status = "matched"
				}
			default:
				label.Status = "ambiguous"
			}
			r.Labels = append(r.Labels, label)
		}
		label := &r.Labels[i]
		label.Spans = append(label.Spans, MemoryCitationSpan(span))
		label.Count++
	}
	return r, nil
}

func (r *MemoryAttribution) indexSources(ctx context.Context, fields *yaml.Node) (map[string][]int, error) {
	indices := make(map[string][]int)
	sources := citationField(fields, "sources")
	if sources == nil || sources.Kind == yaml.ScalarNode && (sources.Tag == "!!null" || sources.Tag == "!!str" && sources.Value == "") {
		return indices, nil
	}
	slots := []*yaml.Node{sources}
	if sources.Kind == yaml.SequenceNode {
		slots = sources.Content
	}
	if len(slots) > MaxMemoryLinks {
		return nil, ErrMemoryLimit
	}
	// Scalar aliases can repeat a long value many times in a short header.
	remaining := 1 << 20
	for i, slot := range slots {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		source, malformed := citationSource(slot)
		remaining -= len(source.ID) + len(source.Resource) + len(source.Title) + len(source.Author)
		if remaining < 0 {
			return nil, ErrMemoryLimit
		}
		r.Sources = append(r.Sources, source)
		if malformed {
			r.ShapeErrors = append(r.ShapeErrors, i)
		}
		if source.ID == "" {
			r.UnkeyedIndices = append(r.UnkeyedIndices, i)
			continue
		}
		indices[source.ID] = append(indices[source.ID], i)
	}
	for i, source := range r.Sources {
		if slots := indices[source.ID]; len(slots) > 1 && slots[0] == i {
			r.DuplicateIDs = append(r.DuplicateIDs, source.ID)
		}
	}
	return indices, nil
}

func citationField(mapping *yaml.Node, name string) *yaml.Node {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i < len(mapping.Content); i += 2 {
		key := mapping.Content[i]
		if key.Kind == yaml.AliasNode {
			key = key.Alias
		}
		if key != nil && key.Kind == yaml.ScalarNode && key.Tag == "!!str" && key.Value == name {
			value := mapping.Content[i+1]
			if value.Kind == yaml.AliasNode && value.Alias != nil && value.Alias.Kind == yaml.ScalarNode {
				return value.Alias
			}
			return value
		}
	}
	return nil
}

// AssessOKF drops malformed sources, so assess each mapping separately to
// preserve indices. For an invalid resource, put the authored ID through the
// same OKF ID rules in isolation. Never mutate Fields or follow a mapping
// alias, and never return a resource from this second check.
func citationSource(slot *yaml.Node) (document.OKFSource, bool) {
	if slot.Kind != yaml.MappingNode {
		return document.OKFSource{}, true
	}
	assess := func(mapping *yaml.Node) document.OKFEvidence {
		fields := &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: "sources"}, mapping,
		}}
		return document.AssessOKF(document.OKFNote{Kind: "untyped", Fields: fields}, time.Time{})
	}
	if e := assess(slot); len(e.Sources) == 1 {
		return e.Sources[0], slices.Contains(e.Warnings, "invalid_source_id")
	}
	if id := citationField(slot, "id"); id != nil {
		onlyID := &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: "id"}, id,
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: "resource"},
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: "_"},
		}}
		if e := assess(onlyID); len(e.Sources) == 1 {
			return document.OKFSource{ID: e.Sources[0].ID}, true
		}
	}
	return document.OKFSource{}, true
}
