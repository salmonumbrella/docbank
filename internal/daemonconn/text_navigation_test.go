package daemonconn

import (
	"crypto/sha256"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/docbank/document"
)

func TestTextNavigationClient(t *testing.T) {
	t.Parallel()
	citation := clientCitation(t).Citation
	request := document.TextOutlineRequest{Citation: citation}
	valid := document.TextOutlinePage{Citation: citation, DocumentChars: 9,
		EnclosingSection: document.TextSectionRange{Start: 0, End: 9}, Total: 2,
		Sections: []document.TextOutlineEntry{{Start: 0, End: 9},
			{Start: 0, End: 9, Level: 1, TitleMarkdown: "T"}}}
	for name, mutate := range map[string]func(*document.TextOutlinePage){
		"valid duplicate bounds": nil,
		"identity":               func(p *document.TextOutlinePage) { p.Citation.NodeID++ },
		"length":                 func(p *document.TextOutlinePage) { p.DocumentChars = 8 },
		"enclosure":              func(p *document.TextOutlinePage) { p.EnclosingSection.Start = 2 },
		"root":                   func(p *document.TextOutlinePage) { p.Sections[0].Level = 1 },
		"root title":             func(p *document.TextOutlinePage) { p.Sections[0].TitleMarkdown = "x" },
		"order": func(p *document.TextOutlinePage) {
			p.Sections = append(p.Sections, p.Sections[1])
			p.Total++
		},
		"label": func(p *document.TextOutlinePage) {
			p.Sections[1].TitleMarkdown = strings.Repeat("界", 161)
		},
		"count":  func(p *document.TextOutlinePage) { p.Total++ },
		"next":   func(p *document.TextOutlinePage) { p.NextOffset = new(2) },
		"offset": func(p *document.TextOutlinePage) { p.Offset = 1 },
	} {
		t.Run(name, func(t *testing.T) {
			response := valid
			response.Sections = slices.Clone(valid.Sections)
			if mutate != nil {
				mutate(&response)
			}
			encoded, err := json.Marshal(response)
			require.NoError(t, err)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/api/v1/text-citations/outline", r.URL.Path)
				var got document.TextOutlineRequest
				assert.NoError(t, json.UnmarshalRead(r.Body, &got))
				assert.Equal(t, request, got)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(encoded)
			}))
			defer server.Close()
			got, err := New(server.URL, "synthetic-key").GetTextOutline(t.Context(), request)
			if mutate == nil {
				require.NoError(t, err)
				require.Equal(t, valid, got)
			} else {
				require.Error(t, err)
			}
		})
	}
}

func TestTextNavigationClientSection(t *testing.T) {
	t.Parallel()
	quote := clientCitation(t)
	request := document.TextSectionRequest{Citation: quote.Citation,
		Section: document.TextSectionRange{Start: 0, End: 5}, Offset: 1, MaxChars: 3}
	valid := document.TextSectionPage{Citation: quote.Citation, Section: request.Section, Offset: 1,
		ActualStart: 1, ActualEnd: 4, NextOffset: 4, Text: quote.Text, TextBytes: quote.TextBytes,
		TextSHA256: quote.TextSHA256}
	for name, mutate := range map[string]func(*document.TextSectionPage){
		"valid":    nil,
		"identity": func(p *document.TextSectionPage) { p.Citation.NodeID++ },
		"section":  func(p *document.TextSectionPage) { p.Section.End++ },
		"offset":   func(p *document.TextSectionPage) { p.Offset++ },
		"start":    func(p *document.TextSectionPage) { p.ActualStart++ },
		"end":      func(p *document.TextSectionPage) { p.ActualEnd++ },
		"next":     func(p *document.TextSectionPage) { p.NextOffset++ },
		"complete": func(p *document.TextSectionPage) { p.Complete = true },
		"text length": func(p *document.TextSectionPage) {
			p.Text = "abcdefghi"
			p.TextBytes = 9
			p.TextSHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte(p.Text)))
		},
		"bytes":  func(p *document.TextSectionPage) { p.TextBytes++ },
		"digest": func(p *document.TextSectionPage) { p.TextSHA256 = strings.Repeat("0", 64) },
	} {
		t.Run(name, func(t *testing.T) {
			response := valid
			if mutate != nil {
				mutate(&response)
			}
			encoded, err := json.Marshal(response)
			require.NoError(t, err)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/api/v1/text-citations/section", r.URL.Path)
				var got document.TextSectionRequest
				assert.NoError(t, json.UnmarshalRead(r.Body, &got))
				assert.Equal(t, request, got)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(encoded)
			}))
			defer server.Close()
			got, err := New(server.URL, "synthetic-key").ReadTextSection(t.Context(), request)
			if mutate == nil {
				require.NoError(t, err)
				require.Equal(t, valid, got)
			} else {
				require.Error(t, err)
			}
		})
	}
}

func TestTextNavigationClientTransport(t *testing.T) {
	t.Parallel()
	request := document.TextOutlineRequest{Citation: clientCitation(t).Citation, Offset: 1}
	valid := document.TextOutlinePage{Citation: request.Citation, DocumentChars: 5, Total: 1,
		Offset:           1,
		EnclosingSection: document.TextSectionRange{Start: 0, End: 5},
		Sections:         []document.TextOutlineEntry{}}
	encoded, err := json.Marshal(valid)
	require.NoError(t, err)
	for _, tc := range []struct {
		name, body string
		ok         bool
		length     string
	}{
		{"terminal", string(encoded), true, ""},
		{"schema", strings.TrimSuffix(string(encoded), "}") + `,"$schema":"synthetic"}`, true, ""},
		{"extra", strings.TrimSuffix(string(encoded), "}") + `,"other":true}`, false, ""},
		{"exact cap", strings.Repeat(" ", (256<<10)-len(encoded)) + string(encoded), true, ""},
		{"over cap", strings.Repeat(" ", (256<<10)-len(encoded)+1) + string(encoded), false, ""},
		{"dropped", `{"citation":`, false, "400"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if tc.length != "" {
					w.Header().Set("Content-Length", tc.length)
				}
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			_, err := New(server.URL, "synthetic-key").GetTextOutline(t.Context(), request)
			if tc.ok {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
			if tc.name == "dropped" {
				require.ErrorIs(t, err, io.ErrUnexpectedEOF)
			}
		})
	}
}

func TestTextQuoteClient(t *testing.T) {
	t.Parallel()
	quote := clientCitation(t)
	c := quote.Citation
	r := document.TextQuoteRequest{VaultUID: c.VaultUID, NodeID: c.NodeID, ContentVersionID: c.ContentVersionID,
		ContentSHA256: c.ContentSHA256, RenditionAttachmentID: c.RenditionAttachmentID, BuildID: c.BuildID,
		RenditionSHA256: c.RenditionSHA256, Quote: quote.Text, Within: &document.TextSectionRange{Start: 1, End: 4}}
	valid := document.TextQuoteResult{Status: "unique", Match: "exact", TotalMatches: 1,
		Matches: []document.TextQuoteMatch{{Citation: c, Text: quote.Text, LineStart: 1, LineEnd: 1}}}
	normalizedRequest := r
	normalizedRequest.Quote, normalizedRequest.Match, normalizedRequest.Within = "a-b c", document.TextQuoteNormalized, nil
	normalizedCitation := c
	normalizedCitation.Start, normalizedCitation.End = 0, 7
	normalized := document.TextQuoteResult{Status: "unique", Match: normalizedRequest.Match, TotalMatches: 1,
		Matches: []document.TextQuoteMatch{{Citation: normalizedCitation, Text: "a\\-b\n c", LineStart: 1, LineEnd: 2}}}
	countRequest := r
	countRequest.Quote, countRequest.Match, countRequest.Within = "a b", document.TextQuoteNormalized, nil
	countCitation := c
	countCitation.Start, countCitation.End = 0, 3
	counts := document.TextQuoteResult{Status: document.TextQuoteAmbiguous, Match: countRequest.Match, TotalMatches: 2,
		Truncated: true, Matches: []document.TextQuoteMatch{{Citation: countCitation, Text: "a b", LineStart: 1, LineEnd: 1}}}
	tests := []struct {
		name    string
		request document.TextQuoteRequest
		result  document.TextQuoteResult
		change  func(*document.TextQuoteRequest, *document.TextQuoteResult)
		ok      bool
	}{
		{"valid", r, valid, nil, true},
		{"wrong version", r, valid, func(_ *document.TextQuoteRequest, p *document.TextQuoteResult) {
			p.Matches[0].Citation.ContentVersionID = c.VaultUID
		}, false},
		{"wrong quote", r, valid, func(_ *document.TextQuoteRequest, p *document.TextQuoteResult) { p.Matches[0].Text = "abc" }, false},
		{"wrong span", r, valid, func(_ *document.TextQuoteRequest, p *document.TextQuoteResult) { p.Matches[0].Citation.End-- }, false},
		{"outside", r, valid, func(_ *document.TextQuoteRequest, p *document.TextQuoteResult) {
			p.Matches[0].Citation.Start++
			p.Matches[0].Citation.End++
		}, false},
		{"context", r, valid, func(_ *document.TextQuoteRequest, p *document.TextQuoteResult) {
			p.Matches[0].After = strings.Repeat("🙂", 81)
		}, false},
		{"line", r, valid, func(_ *document.TextQuoteRequest, p *document.TextQuoteResult) { p.Matches[0].LineEnd++ }, false},
		{"wrong mode", r, valid, func(_ *document.TextQuoteRequest, p *document.TextQuoteResult) { p.Match = "normalized" }, false},
		{"status", r, valid, func(_ *document.TextQuoteRequest, p *document.TextQuoteResult) { p.Status = "not_found" }, false},
		{"truncated", r, valid, func(_ *document.TextQuoteRequest, p *document.TextQuoteResult) { p.Truncated = true }, false},
		{"duplicate", r, valid, func(_ *document.TextQuoteRequest, p *document.TextQuoteResult) {
			p.TotalMatches++
			p.Status = "ambiguous"
			p.Matches = append(p.Matches, p.Matches[0])
		}, false},
		{"normalized", normalizedRequest, normalized, nil, true},
		{"normalized mismatch", normalizedRequest, normalized, func(_ *document.TextQuoteRequest, p *document.TextQuoteResult) { p.Matches[0].Text = "a\\-b\n d" }, false},
		{"bounded candidates", countRequest, counts, nil, true},
		{"missing first", countRequest, counts, func(_ *document.TextQuoteRequest, p *document.TextQuoteResult) {
			p.Matches = []document.TextQuoteMatch{}
		}, false},
		{"nil candidates", countRequest, counts, func(_ *document.TextQuoteRequest, p *document.TextQuoteResult) { p.Matches = nil }, false},
		{"unmarked omission", countRequest, counts, func(_ *document.TextQuoteRequest, p *document.TextQuoteResult) { p.Truncated = false }, false},
		{"too many", countRequest, counts, func(_ *document.TextQuoteRequest, p *document.TextQuoteResult) {
			p.Matches = make([]document.TextQuoteMatch, 21)
			p.TotalMatches = 21
		}, false},
		{"more than total", countRequest, counts, func(_ *document.TextQuoteRequest, p *document.TextQuoteResult) {
			p.TotalMatches = 0
			p.Status = document.TextQuoteNotFound
			p.Truncated = false
		}, false},
		{"exact omitted", countRequest, counts, func(r *document.TextQuoteRequest, p *document.TextQuoteResult) {
			r.Match = document.TextQuoteExact
			p.Match = r.Match
		}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			request, result := tc.request, tc.result
			result.Matches = slices.Clone(result.Matches)
			if tc.change != nil {
				tc.change(&request, &result)
			}
			err := validateTextQuoteResult(t.Context(), request, result)
			if tc.ok {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
	t.Run("transport", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			assert.Equal(t, "/api/v1/text-citations/locate", req.URL.Path)
			var sent document.TextQuoteRequest
			assert.NoError(t, json.UnmarshalRead(req.Body, &sent))
			assert.Equal(t, r, sent)
			w.Header().Set("Content-Type", "application/json")
			assert.NoError(t, json.MarshalWrite(w, valid))
		}))
		defer server.Close()
		client := New(server.URL, "synthetic-key")
		defer func() { require.NoError(t, client.Close()) }()
		got, err := client.LocateTextQuote(t.Context(), r)
		require.NoError(t, err)
		require.Equal(t, valid, got)
	})
}
