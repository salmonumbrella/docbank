package mcp

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMemoryOKFSchema(t *testing.T) {
	t.Parallel()
	s := memoryOKFAnnotationSchema()
	plain := map[string]any{"kind": "untyped", "profile_state": "ordinary", "findings": []any{}}
	assertSchemaAccepts(t, s, plain)
	for _, label := range []string{"Plain Markdown", "Curated", "Curated check failed", "Stale", "Recorded human review · applicability unknown", "Support unchecked"} {
		require.Contains(t, s["description"], label)
	}
	plain["yaml"] = "untrusted"
	assertSchemaRejects(t, s, plain)
	delete(plain, "yaml")
	plain["findings"] = []any{"raw claim"}
	assertSchemaRejects(t, s, plain)
	plain["findings"] = []any{"profile.missing_type"}
	plain["profile_state"] = "approved"
	assertSchemaRejects(t, s, plain)
}
