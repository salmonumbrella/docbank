package main

import (
	"strings"

	"go.kenn.io/docbank/internal/api"
)

func memoryOKFLabels(a *api.MemoryOKFAnnotation) string {
	if a == nil {
		return ""
	}
	var labels []string
	switch a.ProfileState {
	case "ordinary":
		if a.Kind == "untyped" {
			labels = append(labels, "Plain Markdown")
		}
	case "pass":
		labels = append(labels, "Curated")
	case "fail":
		labels = append(labels, "Curated check failed")
	case "unknown":
		labels = append(labels, "Profile unknown")
	}
	switch a.Kind {
	case "index", "log", "malformed", "unavailable":
		labels = append(labels, "OKF "+a.Kind)
	}
	if a.Status != "" {
		labels = append(labels, "status="+a.Status)
	}
	switch a.Expiry {
	case "stale":
		labels = append(labels, "Stale")
	case "malformed":
		labels = append(labels, "Malformed expiry")
	}
	switch a.RecordedTier {
	case "human-reviewed":
		labels = append(labels, "Recorded human review · applicability unknown")
	case "machine-confirmed":
		labels = append(labels, "Recorded machine confirmation · applicability unknown")
	}
	labels = append(labels, "Support unchecked")
	if len(a.Findings) > 0 {
		labels = append(labels, strings.Join(a.Findings, ", "))
	}
	return "  " + strings.Join(labels, " | ")
}
