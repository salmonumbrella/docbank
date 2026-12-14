package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/daemonconn"
)

func newMemoryQueryCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use: "query", Short: "Match, count or group current indexed Memory notes",
		Long: `Use literal text in metadata, body, either (note) or a path. Omit text to
select all. Counts cover distinct indexed notes before paging. Filters
intersect. Stale, draft and plain notes remain eligible unless filtered.
Use aggregate with --by folder or a field. Only path accepts --fuzzy.`,
		Example: `  docbank memory query --collection <collection-id> --mode count --filter type=Procedure --okf-filter expiry=expired
  docbank memory query --collection <collection-id> --mode aggregate --by tags --folder ops --json
  docbank memory query --collection <collection-id> --mode path --text restore.md --fuzzy --agent`,
		Args: cobra.NoArgs,
	}
	var q api.QueryMemoryRequest
	memoryDiscoveryFlags(cmd, &q.CollectionID, &q.Limit, &q.Cursor)
	f := cmd.Flags()
	f.StringVar(&q.Mode, "mode", "", "metadata, body, note, count, aggregate or path")
	_ = cmd.MarkFlagRequired("mode")
	f.StringVar(&q.Text, "text", "", "literal case-sensitive text to match")
	f.StringVar(&q.Path, "path", "", "exact collection-relative Markdown path")
	f.StringVar(&q.Folder, "folder", "", "restrict to a relative folder and its descendants")
	f.StringVar(&q.By, "by", "", "aggregate by folder or a top-level field")
	f.BoolVar(&q.Fuzzy, "fuzzy", false, "suggest one-edit basenames separately in path mode")
	filters := f.StringArray("filter", nil, "match a string field or list member (key=value, repeatable)")
	okf := f.StringArray("okf-filter", nil, "match an OKF annotation or reviewer claim (key=value, repeatable)")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		request := q
		var err error
		request.Filters, err = memoryFilterMap("filter", *filters)
		if err != nil {
			return err
		}
		request.OKFFilters, err = memoryFilterMap("okf-filter", *okf)
		if err != nil {
			return err
		}
		return runMemoryDiscovery(cmd.Context(), cmd, request, (*daemonconn.Connection).QueryMemory, formatMemoryQuery)
	}
	return cmd
}

func memoryFilterMap(flag string, values []string) (map[string]string, error) {
	result := make(map[string]string, len(values))
	for _, pair := range values {
		key, value, ok := strings.Cut(pair, "=")
		if !ok || key == "" || key != strings.TrimSpace(key) || strings.TrimSpace(value) == "" {
			return nil, usageError(fmt.Errorf("--%s requires key=value", flag))
		}
		if _, duplicate := result[key]; duplicate {
			return nil, usageError(fmt.Errorf("duplicate --%s key %q", flag, key))
		}
		result[key] = value
	}
	return result, nil
}

func formatMemoryQuery(b *strings.Builder, r api.QueryMemoryReport, agent bool) {
	fmt.Fprintf(b, "indexed total=%d concepts=%d as_of=%s\n", r.Total, r.Concepts, r.AsOf.UTC().Format(time.RFC3339Nano))
	switch r.Mode {
	case "aggregate":
		fmt.Fprintf(b, "missing=%d\n", r.Missing)
		for _, bucket := range r.Buckets {
			fmt.Fprintf(b, "%d  %q\n", bucket.Count, bucket.Key)
		}
	case "path":
		fmt.Fprintf(b, "exact_total=%d\n", r.ExactTotal)
	}
	for i, group := range [][]api.MemoryQueryItem{r.Items, r.Suggestions} {
		if i == 1 && len(group) > 0 {
			b.WriteString("Suggestions (excluded from totals)\n")
		}
		for _, item := range group {
			discoveryObservation(b, item.MemoryObservation, agent)
			fmt.Fprintf(b, "  readiness=%s%s\n", item.Readiness, memoryOKFLabels(item.OKF))
			if item.Excerpt != "" {
				fmt.Fprintf(b, "  %q\n", item.Excerpt)
			}
		}
	}
	discoveryContinuation(b, r.NextCursor)
}
