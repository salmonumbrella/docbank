//go:build memory_acceptance

package acceptance

import (
	"encoding/json/v2"
	"slices"
	"strings"
	"testing"
)

func TestOKFOriginalSpans(t *testing.T) {
	const source = "é\r\nClaim[^s][^s] [Guide](guide.md)"
	at := strings.Index(source, "[^s]")
	good := okfLabel{Label: "s", Status: "matched", Resource: okfResource, Count: 2,
		Indices: []int{0}, Spans: []okfSpan{{at, at + 4}, {at + 4, at + 8}}}
	if !good.matches(source) {
		t.Fatal("rejected two original byte spans")
	}
	for _, field := range []string{"label", "resource", "status", "count", "index"} {
		bad := good
		switch field {
		case "label":
			bad.Label = "S"
		case "resource":
			bad.Resource = "urn:fixture:"
		case "status":
			bad.Status = "ambiguous"
		case "count":
			bad.Count = 1
		case "index":
			bad.Indices = []int{1}
		}
		if bad.matches(source) {
			t.Fatal("accepted changed citation", field)
		}
	}
	for _, spans := range [][]okfSpan{
		nil, {{at, at + 4}, {at, at + 4}}, {{at - 1, at + 3}, {at + 4, at + 8}},
		{{at, at + 4}, {at + 4, len(source) + 1}},
	} {
		bad := good
		bad.Spans = spans
		if bad.matches(source) {
			t.Fatal("accepted missing, repeated or shifted citation")
		}
	}
}

func TestOKFVirtualEvidence(t *testing.T) {
	if !okfVirtual([]byte(`{"origin":"synthesized","items":[{"sha256":"child"}]}`)) {
		t.Fatal("real child observations should be allowed")
	}
	for _, field := range []string{"observation", "receipt", "sha256", "content_version_id", "hold", "copy_reference", "index_observation", "index_bytes"} {
		if okfVirtual([]byte(`{"origin":"synthesized","` + field + `":"invented"}`)) {
			t.Fatal("virtual navigation carried evidence", field)
		}
	}
}

const okfResource = "urn:fixture:one"

type okfSpan struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

type okfLabel struct {
	Label    string    `json:"label"`
	Status   string    `json:"status"`
	Resource string    `json:"resource"`
	Count    int       `json:"count"`
	Indices  []int     `json:"source_indices"`
	Spans    []okfSpan `json:"spans"`
}

func (l okfLabel) matches(body string) bool {
	at := strings.Index(body, "[^s][^s]")
	return at >= 0 && l.Label == "s" && l.Status == "matched" && l.Resource == okfResource &&
		l.Count == 2 && slices.Equal(l.Indices, []int{0}) &&
		slices.Equal(l.Spans, []okfSpan{{at, at + 4}, {at + 4, at + 8}})
}

// Inspect the envelope before decoding into the generated type, which
// would silently drop any unexpected evidence attached to a virtual index.
func okfVirtual(raw []byte) bool {
	var envelope map[string]any
	if json.Unmarshal(raw, &envelope) != nil || envelope["origin"] != "synthesized" {
		return false
	}
	for _, field := range []string{"observation", "receipt", "sha256", "digest", "content_version_id", "version_id", "path", "node_id", "lineage_id", "hold", "hold_id", "copy_reference", "reference", "index_observation", "index_bytes"} {
		if _, present := envelope[field]; present {
			return false
		}
	}
	return true
}
