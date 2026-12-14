package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/daemonconn"
	"go.kenn.io/docbank/internal/processing"
)

func newMemoryInspectCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use: "inspect", Short: "Match literal footnotes to the current note's declared sources",
		Long: `Use a lineage ID from memory list. Footnote labels match source IDs exactly,
including case. Spans use byte offsets in the original Markdown. A match
establishes attribution only.`,
		Example: "  docbank memory citations inspect --collection <collection-id> --lineage-id <lineage-id> --json",
		Args:    cobra.NoArgs,
	}
	var q api.InspectMemoryCitationsRequest
	memoryDiscoveryFlags(cmd, &q.CollectionID, nil, nil)
	cmd.Flags().StringVar(&q.LineageID, "lineage-id", "", "current lineage UUID from memory list")
	_ = cmd.MarkFlagRequired("lineage-id")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		return runMemoryDiscovery(cmd.Context(), cmd, q, (*daemonconn.Connection).InspectMemoryCitations, formatMemoryInspection)
	}
	return cmd
}

func formatMemoryInspection(b *strings.Builder, r api.InspectMemoryCitationsReport, agent bool) {
	fmt.Fprintf(b, "%s  readiness=%s\n", r.Support, r.Readiness)
	discoveryObservation(b, r.Observation, agent)
	fmt.Fprintf(b, "syntax=%q\n", r.Syntax)
	for i, s := range r.Sources {
		fmt.Fprintf(b, "source[%d] id=%q resource=%q", i, s.ID, s.Resource)
		if !agent {
			fmt.Fprintf(b, " title=%q author=%q", s.Title, s.Author)
			if s.LastModified != nil {
				fmt.Fprintf(b, " last_modified=%s", s.LastModified.Format(time.RFC3339Nano))
			}
		}
		b.WriteByte('\n')
	}
	fmt.Fprintf(b, "unkeyed_indices=%v shape_errors=%v duplicate_ids=%q\n", r.UnkeyedIndices, r.ShapeErrors, r.DuplicateIDs)
	for _, label := range r.Labels {
		formatMemoryLabel(b, label)
	}
}

func formatMemoryLabel(b *strings.Builder, label processing.MemoryCitationLabel) {
	fmt.Fprintf(b, "  label=%q status=%s resource=%q source_indices=%v count=%d", label.Label, label.Status, label.Resource, label.SourceIndices, label.Count)
	for _, span := range label.Spans {
		fmt.Fprintf(b, " [%d,%d)", span.Start, span.End)
	}
	b.WriteByte('\n')
}
