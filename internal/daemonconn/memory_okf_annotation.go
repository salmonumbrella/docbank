package daemonconn

import (
	"regexp"
	"slices"

	"go.kenn.io/docbank/internal/api"
)

var memoryOKFFinding = regexp.MustCompile(`^(base|profile|coverage)\.[a-z][a-z0-9_]*$`)

// Older daemons omit annotations. Keep raw metadata and arbitrary status
// text out of the CLI and the closed MCP result schema.
func validMemoryOKF(a *api.MemoryOKFAnnotation) bool {
	if a == nil {
		return true
	}
	if !slices.Contains([]string{"ordinary", "pass", "fail", "exempt", "unknown"}, a.ProfileState) || a.Findings == nil || len(a.Findings) > 8 {
		return false
	}
	for _, code := range a.Findings {
		if len(code) > 64 || !memoryOKFFinding.MatchString(code) {
			return false
		}
	}
	switch a.Kind {
	case "concept":
		return slices.Contains([]string{"draft", "stable", "deprecated", "unknown"}, a.Status) &&
			slices.Contains([]string{"fresh", "stale", "missing", "malformed", "unknown"}, a.Expiry) &&
			slices.Contains([]string{"human-reviewed", "machine-confirmed", "unverified", "unknown"}, a.RecordedTier) && a.ReviewApplicability == "unknown"
	case "log", "index", "untyped", "malformed", "unavailable":
		return a.Status == "" && a.Expiry == "" && a.RecordedTier == "" && a.ReviewApplicability == ""
	default:
		return false
	}
}
