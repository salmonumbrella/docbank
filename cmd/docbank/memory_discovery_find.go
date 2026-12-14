package main

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/daemonconn"
)

func newMemoryFindCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use: "find", Short: "Find current notes citing an exact resource",
		Long: `Copy the resource string exactly from citations inspect. The audit includes
authorized notes skipped by search. If coverage is incomplete, an empty
page cannot establish that no notes cite the resource.`,
		Example: "  docbank memory citations find --collection <collection-id> --resource 'https://example.invalid/manual/' --json",
		Args:    cobra.NoArgs,
	}
	var q api.FindMemoryCitationsRequest
	memoryDiscoveryFlags(cmd, &q.CollectionID, &q.Limit, &q.Cursor)
	cmd.Flags().StringVar(&q.Resource, "resource", "", "exact case-sensitive resource string")
	_ = cmd.MarkFlagRequired("resource")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		return runMemoryDiscovery(cmd.Context(), cmd, q, (*daemonconn.Connection).FindMemoryCitations, formatMemoryAudit)
	}
	return cmd
}

func formatMemoryAudit(b *strings.Builder, r api.FindMemoryCitationsReport, agent bool) {
	fmt.Fprintf(b, "%s  resource=%q\n", r.Support, r.Resource)
	if r.Complete && r.Total != nil {
		fmt.Fprintf(b, "coverage=complete total=%d\n", *r.Total)
	} else {
		fmt.Fprintf(b, "coverage=incomplete reasons=%q. Additional notes may cite this resource.\n", r.Reasons)
	}
	for _, item := range r.Items {
		discoveryObservation(b, item.MemoryObservation, agent)
		fmt.Fprintf(b, "  title=%q readiness=%s reason=%q count=%d\n", item.Title, item.Readiness, item.Reason, item.Count)
		for _, label := range item.Labels {
			formatMemoryLabel(b, label)
		}
	}
	for _, d := range r.Diagnostics {
		fmt.Fprintf(b, "diagnostic readiness=%s reason=%q ", d.Readiness, d.Reason)
		discoveryObservation(b, d.MemoryObservation, agent)
		formatMemoryLabel(b, d.MemoryCitationLabel)
	}
	discoveryContinuation(b, r.NextCursor)
}
