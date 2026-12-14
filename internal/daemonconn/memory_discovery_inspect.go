package daemonconn

import (
	"context"
	"slices"
	"strings"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/apiclient"
	"go.kenn.io/docbank/internal/processing"
)

const memorySupportUnchecked = "Support unchecked"

// InspectMemoryCitations inspects one current lineage, regardless of indexing.
func (c *Connection) InspectMemoryCitations(ctx context.Context, q api.InspectMemoryCitationsRequest) (api.InspectMemoryCitationsReport, error) {
	var wire struct {
		api.InspectMemoryCitationsReport

		Schema string `json:"$schema,omitzero"`
	}
	vault, err := c.readDiscovery(ctx, q, &wire, func(ctx context.Context, client *apiclient.Client) error {
		_, err := client.InspectMemoryCitations(ctx, &apiclient.InspectMemoryCitationsRequestOptions{Body: &q})
		return err
	})
	if err != nil {
		return api.InspectMemoryCitationsReport{}, err
	}
	if !validMemoryInspection(q, vault, wire.InspectMemoryCitationsReport) {
		return api.InspectMemoryCitationsReport{}, invalidMemoryResponse()
	}
	return wire.InspectMemoryCitationsReport, nil
}

func validMemoryInspection(q api.InspectMemoryCitationsRequest, vault string, r api.InspectMemoryCitationsReport) bool {
	if r.InspectMemoryCitationsRequest != q || r.Observation.VaultID != vault || r.Observation.LineageID != q.LineageID ||
		!validMemoryObservation(r.Observation, q.CollectionID) || r.Support != memorySupportUnchecked || r.Syntax == "" ||
		!indexedDiscoveryReadiness(r.Readiness) && r.Readiness != "not_indexed" && r.Readiness != "retrieval_excluded" {
		return false
	}
	indices := make(map[string][]int)
	var unkeyed []int
	for i, source := range r.Sources {
		if source.ID == "" {
			unkeyed = append(unkeyed, i)
			continue
		}
		indices[source.ID] = append(indices[source.ID], i)
	}
	if !slices.Equal(unkeyed, r.UnkeyedIndices) {
		return false
	}
	for _, i := range r.ShapeErrors {
		if i < 0 || i >= len(r.Sources) {
			return false
		}
	}
	for _, label := range r.Labels {
		if !validCitationLabel(label, r.Observation.Size) || !slices.Equal(indices[label.Label], label.SourceIndices) {
			return false
		}
		if len(label.SourceIndices) == 1 && r.Sources[label.SourceIndices[0]].Resource != label.Resource {
			return false
		}
	}
	return true
}

// Spans refer to the original UTF-8 bytes, including the literal [^ and ].
func validCitationLabel(label processing.MemoryCitationLabel, size int64) bool {
	if label.Label == "" || label.Count < 1 || label.Count != len(label.Spans) {
		return false
	}
	end := 0
	for _, span := range label.Spans {
		if span.Start < end || span.End <= span.Start || int64(span.End) > size || span.End-span.Start != len(label.Label)+3 {
			return false
		}
		end = span.End
	}
	for i, index := range label.SourceIndices {
		if index < 0 || index >= processing.MaxMemoryLinks || i > 0 && index <= label.SourceIndices[i-1] {
			return false
		}
	}
	switch label.Status {
	case "matched":
		return len(label.SourceIndices) == 1 && strings.TrimSpace(label.Resource) != ""
	case "invalid_resource":
		return len(label.SourceIndices) == 1 && label.Resource == ""
	case "ambiguous":
		return len(label.SourceIndices) > 1 && label.Resource == ""
	case "unmatched":
		return len(label.SourceIndices) == 0 && label.Resource == ""
	default:
		return false
	}
}
