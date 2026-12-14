package main

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/daemonconn"
)

func newMemoryLinksCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use: "links", Short: "List authored links, backlinks or broken destinations",
		Long: `Use a lineage ID from memory list for outgoing links (from) or resolved
backlinks (to). Use broken without a lineage to check the collection.
Targets reflect current observations. Log dates describe editorial entries.`,
		Example: `  docbank memory links --collection <collection-id> --direction to --lineage-id <lineage-id> --source-kind note
  docbank memory links --collection <collection-id> --direction broken --status unresolved --json`,
		Args: cobra.NoArgs,
	}
	var q api.ListMemoryLinksRequest
	memoryDiscoveryFlags(cmd, &q.CollectionID, &q.Limit, &q.Cursor)
	f := cmd.Flags()
	f.StringVar(&q.Direction, "direction", "", "from, to or broken")
	_ = cmd.MarkFlagRequired("direction")
	f.StringVar(&q.LineageID, "lineage-id", "", "lineage UUID from memory list (required for from and to)")
	f.StringVar(&q.Status, "status", "", "filter by resolved, ambiguous or unresolved")
	f.StringVar(&q.SourceKind, "source-kind", "", "filter referring sources by note, index or log")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		return runMemoryDiscovery(cmd.Context(), cmd, q, (*daemonconn.Connection).ListMemoryLinks, formatMemoryLinks)
	}
	return cmd
}

func formatMemoryLinks(b *strings.Builder, r api.ListMemoryLinksReport, agent bool) {
	fmt.Fprintf(b, "indexed referring_lineages=%d referring_notes=%d occurrences=%d\n", r.ReferringLineages, r.ReferringNotes, r.Occurrences)
	for _, c := range r.BySourceKind {
		fmt.Fprintf(b, "  %s referring_lineages=%d occurrences=%d\n", c.SourceKind, c.ReferringLineages, c.Occurrences)
	}
	for _, item := range r.Items {
		discoveryObservation(b, item.Source, agent)
		fmt.Fprintf(b, "  [%d,%d) %s %q destination=%q fragment=%q status=%s readiness=%s okf_kind=%q okf_edge=%t",
			item.Start, item.End, item.SourceKind, item.Kind, item.Destination, item.Fragment, item.Status, item.SourceReadiness, item.OKFKind, item.OKFEdge)
		if item.EditorialDate != "" {
			fmt.Fprintf(b, " editorial_date=%q", item.EditorialDate)
		}
		b.WriteByte('\n')
		if item.Target != nil {
			fmt.Fprintf(b, "  current target via %q readiness=%s ", item.Resolution, item.TargetReadiness)
			discoveryObservation(b, *item.Target, agent)
		}
	}
	discoveryContinuation(b, r.NextCursor)
}
