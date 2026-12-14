package main

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/daemonconn"
)

func init() {
	group := &cobra.Command{
		Use: "okf", Short: "Inspect Markdown as an Open Knowledge Format bundle",
		Long: `Check current notes, browse an index or read log entries for a given day.
Use the UUID from memory collections. These commands leave the watched
folder unchanged.`,
		Annotations: map[string]string{helpOnlyAnnotation: helpOnlyMarker}, RunE: commandGroupHelp,
	}
	group.AddCommand(
		newMemoryOKFCommand("validate", "Check base OKF and the collection profile", "--path ops/restore.md --strict --json"),
		newMemoryOKFCommand("navigate", "Read a stored index or list a folder with no index", "--folder ops --json"),
		newMemoryOKFCommand("log", "Read matching entries from authorized editorial logs", "--date 2026-12-14 --folder ops --json"),
	)
	memoryCmd.AddCommand(group)
}

func newMemoryOKFCommand(mode, short, example string) *cobra.Command {
	cmd := &cobra.Command{
		Use: mode, Short: short, Args: cobra.NoArgs,
		Example: fmt.Sprintf("  docbank memory okf %s --collection <collection-id> %s", mode, example),
	}
	q := api.MemoryOKFRequest{Mode: mode}
	flags := cmd.Flags()
	flags.StringVar(&q.CollectionID, "collection", "", "collection UUID from memory collections")
	_ = cmd.MarkFlagRequired("collection")
	flags.StringVar(&q.Folder, "folder", "", "relative folder (default collection root)")
	asJSON := flags.Bool("json", false, "print JSON to stdout")
	var strict bool
	switch mode {
	case "validate":
		cmd.Long = `Check authorized current Markdown recursively. Use --path to apply the
collection profile to a single file, even an untyped page. Findings are
advisory unless you request --strict.`
		flags.StringVar(&q.Path, "path", "", "select one current Markdown file relative to the collection")
		cmd.MarkFlagsMutuallyExclusive("folder", "path")
		flags.BoolVar(&strict, "strict", false, "exit 1 after reporting a failed or incomplete assessment")
	case "log":
		flags.StringVar(&q.Date, "date", "", "literal editorial day (YYYY-MM-DD)")
		_ = cmd.MarkFlagRequired("date")
	}
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		if flags.Changed("folder") && q.Folder == "" || flags.Changed("path") && q.Path == "" {
			return usageError(errors.New("an explicit Memory selector cannot be empty"))
		}
		c, err := memoryReadConnection(cmd.Context(), q)
		if err != nil {
			return err
		}
		report, err := c.InspectMemoryBundle(cmd.Context(), q)
		if err != nil {
			switch code, _ := daemonconn.ProblemCode(err); code {
			case "memory_okf_limit", "validation":
				return usageError(err)
			case "memory_unknown":
				return &exitError{code: exitBusy, err: err}
			}
			return memoryPageError(err)
		}
		if err := writeMemoryOKF(cmd.OutOrStdout(), report, *asJSON); err != nil {
			return err
		}
		if strict && (report.BaseState != "pass" || report.ProfileState != "pass" || report.Coverage != "complete") {
			return &exitError{code: exitGeneral, err: errors.New("strict OKF validation failed or coverage was incomplete")}
		}
		return nil
	}
	return cmd
}

func writeMemoryOKF(w io.Writer, r api.MemoryOKFReport, asJSON bool) error {
	if asJSON {
		return writeCLIJSON(w, r)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "profile=%s coverage=%s base=%s profile_state=%s inspected=%d concepts=%d plain=%d skills=%d reserved=%d malformed=%d\n",
		r.Profile, r.Coverage, r.BaseState, r.ProfileState, r.Inspected, r.Concepts, r.Plain, r.Skills, r.Reserved, r.Malformed)
	switch r.Mode {
	case "navigate":
		fmt.Fprintf(&b, "origin=%s drift=%q\n", r.Origin, r.Drift)
		if r.IndexObservation != nil {
			fmt.Fprintf(&b, "index=%q\n", r.IndexBytes)
		}
		for _, child := range r.Paths {
			fmt.Fprintf(&b, "%q\n", child)
		}
	case "log":
		fmt.Fprintf(&b, "date=%s matched_logs=%d entries=%d\n", r.Date, r.MatchedLogs, r.EntryCount)
	}
	logs := r.Logs
	for _, item := range r.Items {
		formatMemoryObservation(&b, item.MemoryObservation)
		fmt.Fprintf(&b, "kind=%q readiness=%q title=%q description=%q errors=%q warnings=%q\n", item.Kind, item.Readiness, item.Title, item.Description, item.Errors, item.Warnings)
		if labels := memoryOKFLabels(item.OKF); labels != "" {
			fmt.Fprintln(&b, labels)
		}
		if len(logs) > 0 && logs[0].Path == item.Path {
			for _, entry := range logs[0].Entries {
				fmt.Fprintf(&b, "[%d,%d) %q\n", entry.Start, entry.End, entry.Text)
			}
			logs = logs[1:]
		}
	}
	n, err := io.WriteString(w, b.String())
	if err == nil && n != b.Len() {
		return io.ErrShortWrite
	}
	return err
}
