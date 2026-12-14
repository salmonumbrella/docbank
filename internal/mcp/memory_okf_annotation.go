package mcp

const memoryKindField = "kind"

// MCP clients receive the same codes as CLI JSON. Keep display guidance in
// the schema so it cannot be mistaken for an additional claim by the file.
func memoryOKFAnnotationSchema() schema {
	finding := stringSchema(64)
	finding["pattern"] = `^(base|profile|coverage)\.[a-z][a-z0-9_]*$`
	s := objectSchema(schema{
		memoryKindField:        enumSchema("concept", "index", "log", "untyped", "malformed", "unavailable"),
		"profile_state":        enumSchema("ordinary", "pass", "fail", "exempt", "unknown"),
		"status":               enumSchema("draft", "stable", "deprecated", "unknown"),
		"expiry":               enumSchema("fresh", "stale", "missing", "malformed", "unknown"),
		"recorded_tier":        enumSchema("unverified", "machine-confirmed", "human-reviewed", "unknown"),
		"review_applicability": enumSchema("unknown"),
		"findings":             arraySchema(finding, 8),
	}, memoryKindField, "profile_state", "findings")
	s["description"] = "Support unchecked. Show ordinary untyped notes as Plain Markdown, pass as Curated, fail as Curated check failed. Show status separately, stale as Stale and human-reviewed as Recorded human review · applicability unknown."
	return s
}
