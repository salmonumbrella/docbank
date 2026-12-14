package daemonconn

import (
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/docbank/internal/api"
)

func TestMemoryOKFClient(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		a     *api.MemoryOKFAnnotation
		valid bool
	}{
		{"older daemon", nil, true},
		{"plain", &api.MemoryOKFAnnotation{Kind: "untyped", ProfileState: "ordinary", Findings: []string{}}, true},
		{"unrecognized status", &api.MemoryOKFAnnotation{Kind: "concept", ProfileState: "fail", Status: "unsafe\nclaim"}, false},
		{"invalid claim", &api.MemoryOKFAnnotation{Kind: "untyped", ProfileState: "ordinary", RecordedTier: "human-reviewed"}, false},
		{"finding text", &api.MemoryOKFAnnotation{Kind: "malformed", ProfileState: "unknown", Findings: []string{"base.raw content"}}, false},
		{"too many findings", &api.MemoryOKFAnnotation{Kind: "malformed", ProfileState: "unknown", Findings: make([]string, 9)}, false},
		{"oversize", &api.MemoryOKFAnnotation{Kind: "malformed", ProfileState: "unknown", Findings: []string{"base." + strings.Repeat("x", 1024)}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, p := memoryClientPage()
			q := api.MemoryReadRequest{MemorySelection: s, MaxBytes: 8}
			read := api.MemoryReadPage{MemoryPage: p, SectionEnd: 8, End: 8, DataBase64: "IyBBCiMgQgo=", OKF: tc.a}
			got, err := memoryClientServer(t, "read", q, read).ReadMemory(t.Context(), q)
			if tc.valid {
				require.NoError(t, err)
				require.Equal(t, read, got)
			} else {
				require.True(t, IsResponseDecodeError(err))
				require.Zero(t, got)
			}
			req, _ := memoryHoldFixture()
			o := req.Observation
			page := api.MemorySourcePage{Items: []api.MemorySource{{MemoryObservation: o, Readiness: "pending", OKF: tc.a}}, CompleteAsOf: o.ObservedAt, CaptureMode: "native", Total: 1}
			c := memoryDiscoveryClient(t, "/api/v1/memory/collections/"+o.CollectionID+"/sources", url.Values{"limit": {"20"}}, page)
			gotPage, err := c.MemorySources(t.Context(), o.CollectionID, "", "", 0)
			if tc.valid {
				require.NoError(t, err)
				require.Equal(t, page, gotPage)
			} else {
				require.True(t, IsResponseDecodeError(err))
				require.Zero(t, gotPage)
			}
		})
	}
}
