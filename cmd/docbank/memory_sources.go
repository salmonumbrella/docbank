package main

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/daemonconn"
	"go.kenn.io/docbank/internal/store"
)

func init() {
	memoryCmd.AddCommand(newMemoryCollectionsCommand(), newMemorySourcesCommand(false), newMemorySourcesCommand(true))
}

func newMemoryCollectionsCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "collections",
		Short:   "List accessible Memory collections and their vault IDs",
		Example: `  docbank memory collections --json`,
		Args:    cobra.NoArgs,
	}
	asJSON := cmd.Flags().Bool("json", false, "print JSON to stdout")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		c, err := daemonconn.Ensure(cmd.Context())
		if err != nil {
			return err
		}
		page, err := c.MemoryCollections(cmd.Context())
		if err != nil {
			return err
		}
		w := cmd.OutOrStdout()
		if *asJSON {
			return writeCLIJSON(w, page)
		}
		for _, ref := range page.Items {
			if _, err := fmt.Fprintf(w, "collection=%s  vault=%s\n", ref.CollectionID, ref.VaultID); err != nil {
				return fmt.Errorf("writing Memory collection: %w", err)
			}
		}
		return nil
	}
	return cmd
}

func newMemorySourcesCommand(search bool) *cobra.Command {
	cmd := &cobra.Command{
		Use:   listCommand,
		Short: "List observed Markdown sources in one Memory collection",
		Long: `Use the collection ID from docbank memory collections. Each path is relative
to the watched folder. Observed times reflect the daemon's view. A healthy
scan can still predate remote edits. Pending text may be absent from search.
Continue with --cursor set to next, keeping the same collection and limit.`,
		Example: `  docbank memory list --collection <collection-id> --json`,
		Args:    cobra.NoArgs,
	}
	var folders []string
	if search {
		cmd.Use = "search <query>"
		cmd.Short = "Search indexed Markdown text in one Memory collection"
		cmd.Long = `Quote a multiword query. Only indexed text in this collection can match.
Check memory list for pending notes. Continue with --cursor set to next,
keeping the same collection, folder, query and limit. Restart on a stale cursor.`
		cmd.Example = `  docbank memory search --collection <collection-id> "restore drill" --json
  docbank memory search --collection <collection-id> --folder ops/ restore`
		cmd.Args = cobra.ExactArgs(1)
		cmd.Flags().StringArrayVar(&folders, "folder", nil, "search one collection-relative folder and its descendants")
	}
	collection := cmd.Flags().String("collection", "", "collection UUID from docbank memory collections")
	_ = cmd.MarkFlagRequired("collection")
	limit := cmd.Flags().Int("limit", 20, "maximum sources to return (1-100)")
	cursor := cmd.Flags().String("cursor", "", "next from the previous page")
	asJSON := cmd.Flags().Bool("json", false, "print JSON to stdout")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		var q, folder string
		if search {
			q = args[0]
			if strings.TrimSpace(q) == "" {
				return usageError(errors.New("search query cannot be blank"))
			}
			if len(folders) > 0 {
				var ok bool
				folder, ok = api.NormalizeMemorySearchFolder(folders[0])
				if !ok || len(folders) != 1 {
					return usageError(errors.New("--folder requires one valid collection-relative folder"))
				}
			}
		}
		if *limit < 1 || *limit > 100 {
			return usageError(errors.New("--limit must be between 1 and 100"))
		}
		if cmd.Flags().Changed("cursor") && (strings.TrimSpace(*cursor) == "" || len(*cursor) > api.MaxDocumentCursorBytes) {
			return usageError(errors.New("invalid --cursor"))
		}
		c, err := memoryCollectionConnection(cmd.Context(), *collection)
		if err != nil {
			return err
		}
		var page api.MemorySourcePage
		if folder != "" {
			page, err = c.SearchMemoryFolder(cmd.Context(), *collection, q, folder, *cursor, *limit)
		} else {
			page, err = c.MemorySources(cmd.Context(), *collection, q, *cursor, *limit)
		}
		switch {
		case errors.Is(err, store.ErrMemoryStale):
			return &exitError{code: exitStale, err: err}
		case errors.Is(err, store.ErrMemoryUnavailable):
			return &exitError{code: exitNotFound, err: err}
		case err != nil:
			return err
		}
		w := cmd.OutOrStdout()
		if *asJSON {
			return writeCLIJSON(w, page)
		}
		return writeMemorySources(w, page)
	}
	return cmd
}

func writeMemorySources(w io.Writer, page api.MemorySourcePage) error {
	if _, err := fmt.Fprintf(w, "total=%d  complete_as_of=%s  capture_mode=%s\n",
		page.Total, page.CompleteAsOf.Format(time.RFC3339Nano), page.CaptureMode); err != nil {
		return fmt.Errorf("writing Memory scan status: %w", err)
	}
	for _, item := range page.Items {
		snippet := ""
		if item.Snippet != "" {
			snippet = fmt.Sprintf("  snippet=%q", item.Snippet)
		}
		if _, err := fmt.Fprintf(w, "%q  readiness=%s  observed_at=%s  lineage=%s  version=%s%s%s\n",
			item.Path, item.Readiness, item.ObservedAt.Format(time.RFC3339Nano),
			item.LineageID, item.ContentVersionID, snippet, memoryOKFLabels(item.OKF)); err != nil {
			return fmt.Errorf("writing Memory source: %w", err)
		}
	}
	if page.Next != "" {
		if _, err := fmt.Fprintf(w, "Continue with --cursor %s\n", page.Next); err != nil {
			return fmt.Errorf("writing Memory cursor: %w", err)
		}
	}
	return nil
}
