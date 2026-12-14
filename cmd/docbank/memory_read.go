package main

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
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
	memoryCmd.AddCommand(newMemoryReadCommand(), newMemoryOutlineCommand(), newMemoryHistoryCommand())
}

func memoryPageFlags(cmd *cobra.Command, selection *api.MemorySelection, offset *int, unit string) *bool {
	flags := cmd.Flags()
	flags.StringVar(&selection.CollectionID, "collection", "", "collection UUID from memory collections")
	_ = cmd.MarkFlagRequired("collection")
	flags.StringVar(&selection.Path, "path", "", "current Markdown path relative to the collection")
	flags.StringVar(&selection.ContentVersionID, "version", "", "exact accepted content version UUID")
	cmd.MarkFlagsOneRequired("path", "version")
	cmd.MarkFlagsMutuallyExclusive("path", "version")
	flags.StringVar(&selection.LineageID, "lineage-id", "", "lineage UUID for the selected version")
	flags.StringVar(&selection.ObservedAt, "observed-at", "", "exact UTC observation time from the receipt or previous page")
	flags.IntVar(offset, "offset", 0, unit+" (positive offsets require --version and --lineage-id)")
	// An explicitly empty pin must never turn into a less specific read.
	cmd.PreRunE = func(_ *cobra.Command, _ []string) error {
		for _, name := range []string{"path", "version", "lineage-id", "observed-at"} {
			if flags.Changed(name) && flags.Lookup(name).Value.String() == "" {
				return usageError(fmt.Errorf("--%s cannot be empty", name))
			}
		}
		return nil
	}
	return flags.Bool("json", false, "print JSON to stdout")
}

func newMemoryReadCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use: "read", Short: "Show one page from a Markdown note or section",
		Long: `Choose a current --path or an exact --version in the collection. A section
includes its heading and subsections. For repeated titles use the absolute
start byte from memory outline. To continue, keep the section selector and
pass the returned version, lineage, observation time and next offset.
The page offset counts bytes from the start of the selected note or section.
Raw output preserves the source bytes and can contain terminal controls.
A page can split a UTF-8 character. Redirect output to a file and join pages
before decoding. Diagnostics go to stderr.`,
		Example: `  docbank memory read --collection <collection-id> --path runbooks/restore.md --heading Restore --json
  docbank memory read --collection <collection-id> --version <version-id> --heading-start 0 --raw > section.bin`,
		Args: cobra.NoArgs,
	}
	var request api.MemoryReadRequest
	asJSON := memoryPageFlags(cmd, &request.MemorySelection, &request.Offset, "page offset within the selection")
	heading := cmd.Flags().String("heading", "", "exact case-sensitive Markdown heading title")
	start := cmd.Flags().Int("heading-start", 0, "absolute heading start offset from memory outline")
	cmd.MarkFlagsMutuallyExclusive("heading", "heading-start")
	cmd.Flags().IntVar(&request.MaxBytes, "max-bytes", 65536, "page size limit (1-65536)")
	raw := cmd.Flags().Bool("raw", false, "write only the decoded page to stdout")
	cmd.MarkFlagsMutuallyExclusive("raw", "json")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		q := request
		if cmd.Flags().Changed("heading") {
			q.Heading = heading
		}
		if cmd.Flags().Changed("heading-start") {
			q.HeadingStart = start
		}
		c, err := memoryReadConnection(cmd.Context(), q)
		if err != nil {
			return err
		}
		page, err := c.ReadMemory(cmd.Context(), q)
		if err != nil {
			return memoryPageError(err)
		}
		return writeMemoryReadPage(cmd.OutOrStdout(), cmd.ErrOrStderr(), page, *raw, *asJSON)
	}
	return cmd
}

func newMemoryOutlineCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use: "outline", Short: "List Markdown headings and section boundaries",
		Long: `Choose a current --path or an exact --version. Each page lists up to
50 headings. Section bounds are byte offsets in the original Markdown.
Pass a heading's start to memory read --heading-start.
Continue with the returned version, lineage, observation time and next offset.`,
		Example: `  docbank memory outline --collection <collection-id> --path runbooks/restore.md --json`,
		Args:    cobra.NoArgs,
	}
	var q api.MemoryOutlineRequest
	asJSON := memoryPageFlags(cmd, &q.MemorySelection, &q.Offset, "headings to skip")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		c, err := memoryReadConnection(cmd.Context(), q)
		if err != nil {
			return err
		}
		page, err := c.GetMemoryOutline(cmd.Context(), q)
		if err != nil {
			return memoryPageError(err)
		}
		w := memoryPageWriter{cmd.OutOrStdout()}
		if *asJSON {
			return writeCLIJSON(w, page)
		}
		var b strings.Builder
		formatMemoryPage(&b, page.MemoryPage)
		fmt.Fprintf(&b, "Headings: %d total\n", page.Total)
		for _, h := range page.Headings {
			fmt.Fprintf(&b, "[%d,%d) level=%d title=%q truncated=%t\n", h.Start, h.End, h.Level, h.TitleMarkdown, h.TitleTruncated)
		}
		_, err = io.WriteString(w, b.String())
		return err
	}
	return cmd
}

func newMemoryHistoryCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use: "history", Short: "List recoverable Memory observations and checkpoint times",
		Long: `Use a former --path or one --lineage-id. A reused path can have several
lineages. A same-path candidate has no proven continuity with the old file.
Use the original observation for an exact read. To continue, pass next_cursor
as --cursor with the same collection, selector and limit.`,
		Example: `  docbank memory history --collection <collection-id> --path runbooks/restore.md --json
  docbank memory history --collection <collection-id> --lineage-id <lineage-id> --limit 10`,
		Args: cobra.NoArgs,
	}
	var q api.MemoryHistoryRequest
	flags := cmd.Flags()
	flags.StringVar(&q.CollectionID, "collection", "", "collection UUID from memory collections")
	_ = cmd.MarkFlagRequired("collection")
	flags.StringVar(&q.Path, "path", "", "former or current relative Markdown path")
	flags.StringVar(&q.LineageID, "lineage-id", "", "lineage UUID from an observation")
	cmd.MarkFlagsOneRequired("path", "lineage-id")
	cmd.MarkFlagsMutuallyExclusive("path", "lineage-id")
	flags.IntVar(&q.Limit, "limit", 20, "maximum observations to return (1-100)")
	flags.StringVar(&q.Cursor, "cursor", "", "next_cursor from the previous page")
	asJSON := flags.Bool("json", false, "print JSON to stdout")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		if flags.Changed("cursor") && strings.TrimSpace(q.Cursor) == "" {
			return usageError(errors.New("--cursor must contain the previous page's next_cursor"))
		}
		c, err := memoryReadConnection(cmd.Context(), q)
		if err != nil {
			return err
		}
		page, err := c.ListMemoryHistory(cmd.Context(), q)
		if err != nil {
			return memoryPageError(err)
		}
		w := memoryPageWriter{cmd.OutOrStdout()}
		if *asJSON {
			return writeCLIJSON(w, page)
		}
		var b strings.Builder
		for _, item := range page.Items {
			formatMemoryObservation(&b, item.Observation)
			if item.CheckpointTimesTruncated {
				b.WriteString("  Earlier checkpoint times omitted.\n")
			}
			for _, stamp := range item.CheckpointTimes {
				fmt.Fprintf(&b, "  checkpoint=%s\n", stamp.UTC().Format(time.RFC3339Nano))
			}
			if candidate := item.SamePathUnproven; candidate != nil {
				b.WriteString("  Same path, continuity unproven: ")
				formatMemoryObservation(&b, *candidate)
			}
		}
		if page.NextCursor != "" {
			fmt.Fprintf(&b, "Continue with --cursor %q\n", page.NextCursor)
		}
		_, err = io.WriteString(w, b.String())
		return err
	}
	return cmd
}

func memoryReadConnection(ctx context.Context, q interface{ Validate() error }) (*daemonconn.Connection, error) {
	if err := q.Validate(); err != nil {
		return nil, usageError(err)
	}
	payload, err := json.Marshal(q)
	if err != nil {
		return nil, usageError(err)
	}
	if len(payload) > 16<<10 {
		return nil, usageError(errors.New("memory request exceeds 16 KiB"))
	}
	return daemonconn.Ensure(ctx)
}

func memoryPageError(err error) error {
	switch code, _ := daemonconn.ProblemCode(err); code {
	case "memory_missing", "memory_unavailable", "memory_heading_missing":
		return &exitError{code: exitNotFound, err: err}
	case "memory_pending":
		return &exitError{code: exitBusy, err: err}
	case "memory_stale":
		return &exitError{code: exitStale, err: err}
	case "memory_invalid", "memory_limit":
		return usageError(err)
	case "memory_ambiguous_heading":
		return withHint(usageError(err), "use memory outline and select a unique --heading-start")
	case "memory_integrity":
		return integrityError(err)
	}
	return err
}

func formatMemoryObservation(b *strings.Builder, o store.MemoryObservation) {
	fmt.Fprintf(b, "path=%q collection=%s vault=%s node=%d version=%s lineage=%s observed_at=%s size=%d sha256=%s\n",
		o.Path, o.CollectionID, o.VaultID, o.NodeID, o.ContentVersionID, o.LineageID, o.ObservedAt.UTC().Format(time.RFC3339Nano), o.Size, o.SHA256)
}

func formatMemoryPage(b *strings.Builder, page api.MemoryPage) {
	formatMemoryObservation(b, page.Observation)
	fmt.Fprintf(b, "selection=%s is_current=%t lexical=%s offset=%d complete=%t", page.Selection, page.IsCurrent, page.Indexing.Lexical, page.Offset, page.Complete)
	if page.NextOffset != nil {
		fmt.Fprintf(b, " next_offset=%d", *page.NextOffset)
	}
	b.WriteByte('\n')
}

func writeMemoryReadPage(stdout, stderr io.Writer, page api.MemoryReadPage, raw, asJSON bool) error {
	w := memoryPageWriter{stdout}
	if asJSON {
		return writeCLIJSON(w, page)
	}
	data, err := base64.StdEncoding.DecodeString(page.DataBase64)
	if err != nil {
		return fmt.Errorf("decoding Memory page: %w", err)
	}
	var b strings.Builder
	formatMemoryPage(&b, page.MemoryPage)
	fmt.Fprintf(&b, "section=[%d,%d) bytes=[%d,%d)\n", page.SectionStart, page.SectionEnd, page.Start, page.End)
	if raw {
		if _, err = w.Write(data); err != nil {
			return err
		}
		_, err = io.WriteString(memoryPageWriter{stderr}, b.String())
		return err
	}
	fmt.Fprintf(&b, "%q\n", data)
	_, err = io.WriteString(w, b.String())
	return err
}

// Turn a silent short write into a failure even for JSON and diagnostic writers.
type memoryPageWriter struct{ io.Writer }

func (w memoryPageWriter) Write(p []byte) (int, error) {
	n, err := w.Writer.Write(p)
	if err == nil && n != len(p) {
		err = io.ErrShortWrite
	}
	if err != nil {
		return n, fmt.Errorf("writing Memory page: %w", err)
	}
	return n, nil
}
