package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"go.kenn.io/docbank/internal/daemonconn"
	"go.kenn.io/docbank/internal/store"
)

func init() {
	citations := &cobra.Command{
		Use: "citations", Short: "Trace literal footnotes in current Markdown",
		Long:        "Inspect one current note by lineage or find notes citing an exact resource. Both reads report attribution only. They never open a resource or create a hold.",
		Annotations: map[string]string{helpOnlyAnnotation: helpOnlyMarker}, RunE: commandGroupHelp,
	}
	citations.AddCommand(newMemoryInspectCommand(), newMemoryFindCommand())
	memoryCmd.AddCommand(newMemoryQueryCommand(), newMemoryLinksCommand(), citations)
}

func memoryDiscoveryFlags(cmd *cobra.Command, collection *string, limit *int, cursor *string) {
	f := cmd.Flags()
	f.StringVar(collection, "collection", "", "collection UUID from memory collections")
	_ = cmd.MarkFlagRequired("collection")
	if limit != nil {
		f.IntVar(limit, "limit", 20, "maximum rows on this page (1-100)")
		f.StringVar(cursor, "cursor", "", "previous next_cursor with the same selectors and limit")
	}
	f.Bool("json", false, "print one JSON report")
	f.Bool("agent", false, "print concise text with observation IDs")
	cmd.MarkFlagsMutuallyExclusive("json", "agent")
	cmd.PreRunE = func(_ *cobra.Command, _ []string) error {
		if limit != nil && (*limit < 1 || *limit > 100) {
			return usageError(errors.New("--limit must be between 1 and 100"))
		}
		for _, name := range []string{"cursor", "path", "folder", "by", "lineage-id", "source-kind", "status"} {
			if f.Changed(name) && strings.TrimSpace(f.Lookup(name).Value.String()) == "" {
				return usageError(fmt.Errorf("--%s cannot be empty", name))
			}
		}
		return nil
	}
}

func runMemoryDiscovery[Q interface{ Validate() error }, R any](ctx context.Context, cmd *cobra.Command, q Q,
	call func(*daemonconn.Connection, context.Context, Q) (R, error), format func(*strings.Builder, R, bool)) error {
	c, err := memoryReadConnection(ctx, q)
	if err != nil {
		return err
	}
	report, err := call(c, ctx, q)
	if err != nil {
		if code, _ := daemonconn.ProblemCode(err); code == "memory_unknown" {
			return &exitError{code: exitBusy, err: err}
		}
		return memoryPageError(err)
	}
	w := memoryPageWriter{cmd.OutOrStdout()}
	if asJSON, _ := cmd.Flags().GetBool("json"); asJSON {
		return writeCLIJSON(w, report)
	}
	agent, _ := cmd.Flags().GetBool("agent")
	var b strings.Builder
	format(&b, report, agent)
	_, err = io.WriteString(w, b.String())
	return err
}

func discoveryObservation(b *strings.Builder, o store.MemoryObservation, agent bool) {
	if !agent {
		formatMemoryObservation(b, o)
		return
	}
	fmt.Fprintf(b, "%q lineage=%s version=%s observed_at=%s\n", o.Path, o.LineageID, o.ContentVersionID, o.ObservedAt.UTC().Format(time.RFC3339Nano))
}

func discoveryContinuation(b *strings.Builder, next string) {
	if next != "" {
		fmt.Fprintf(b, "Continue with --cursor %q\n", next)
	}
}
