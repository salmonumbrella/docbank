package main

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/canonical"
	"go.kenn.io/docbank/internal/daemonconn"
	"go.kenn.io/docbank/internal/store"
)

var watchCmd = &cobra.Command{
	Long: `Watched inboxes are configured in $DOCBANK_HOME/config.toml.
Use list to inspect them. Preview a Memory watch before enrollment, then
use wait to confirm the exact bytes of a Markdown save.`,
	GroupID: groupSources,
	Use:     "watch",
	Short:   "Inspect watched inboxes and checkpoint Markdown saves",
}

var watchListJSON bool

var watchListCmd = &cobra.Command{
	Example: `  docbank watch list --json`,
	Use:     "list",
	Short:   "List effective watch configuration and runner status",
	Args:    cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		c, err := daemonconn.Ensure(cmd.Context())
		if err != nil {
			return err
		}
		items, err := c.API().ListWatchedInboxes(cmd.Context())

		if err != nil {
			return err
		}
		if watchListJSON {
			return writeCLIJSON(cmd.OutOrStdout(), *items)
		}
		return writeWatchedInboxes(cmd.OutOrStdout(), items.Items)
	},
}

func writeWatchedInboxes(w io.Writer, items []api.WatchedInbox) error {
	if len(items) == 0 {
		if _, err := fmt.Fprintln(w, "no watched inboxes configured"); err != nil {
			return fmt.Errorf("writing empty watched-inbox list: %w", err)
		}
		return nil
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(tw,
		"NAME\tSTATUS\tCAPTURE\tSOURCE\tDESTINATION\tTAGS\tSETTLE\tMINIMUM AGE\tSCAN\tEXCLUDES\tERROR\tPROCESSING"); err != nil {
		return fmt.Errorf("writing watched-inbox header: %w", err)
	}
	for _, item := range items {
		status, problem := "unavailable", "-"
		if item.Job != nil {
			status = item.Job.DisplayStatus()
			if item.Job.Error != "" {
				problem = strconv.QuoteToASCII(item.Job.Error)
			}
		}
		capture := "settled"
		if item.CaptureOnChange {
			capture = "prompt"
		}
		if item.CaptureMode != "" {
			capture = item.CaptureMode
			if capture == "preview" || capture == "suspended" {
				status = "inactive"
			}
			if item.CollectionID != "" {
				capture += " (" + item.CollectionID + ")"
			}
		}
		tags := fmt.Sprintf("%q", item.Tags)
		if item.TagError != "" {
			tags += " (" + item.TagError + ")"
		}
		processing := "-"
		routes := item.ProcessingRoutes
		if item.Processing != nil {
			routes = append([]api.WatchProcessingStatus{*item.Processing}, routes...)
		}
		parts := make([]string, 0, len(routes))
		for _, route := range routes {
			part := route.Profile
			if route.MediaFamily != "" {
				part = route.MediaFamily + "=" + part
			}
			if route.Error != "" {
				part += " (" + route.Error + ")"
			} else if route.ConsentState != "active" {
				part += " (waiting on consent: " + route.ConsentState + ")"
			}
			parts = append(parts, part)
		}
		if len(parts) > 0 {
			processing = strings.Join(parts, ", ")
		}
		if _, err := fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%d\t%s\t%s\n",
			item.Name, status, capture, strconv.QuoteToASCII(item.Source),
			strconv.QuoteToASCII(item.Destination), tags, item.SettleTime,
			item.MinimumAge, item.ScanInterval, len(item.Exclude)+len(item.ExcludePatterns), problem, processing); err != nil {
			return fmt.Errorf("writing watched-inbox row: %w", err)
		}
	}
	if err := tw.Flush(); err != nil {
		return fmt.Errorf("writing watched-inbox list: %w", err)
	}
	return nil
}

func init() {
	watchListCmd.Flags().BoolVar(&watchListJSON, "json", false, "print JSON to stdout")
	watchPreviewCmd.Flags().BoolVar(&watchPreviewJSON, "json", false, "print JSON to stdout")
	watchWaitCmd.Flags().StringVar(&watchWaitHash, "sha256", "", "lowercase hex SHA-256 of the original bytes")
	watchWaitCmd.Flags().DurationVar(&watchWaitTimeout, "timeout", 30*time.Second, "maximum wait in whole seconds from 0s to 50s, 0s checks once")
	watchWaitCmd.Flags().BoolVar(&watchWaitJSON, "json", false, "print JSON to stdout")
	_ = watchWaitCmd.MarkFlagRequired("sha256")
	watchCmd.AddCommand(watchListCmd, watchPreviewCmd, watchWaitCmd)
	rootCmd.AddCommand(watchCmd)
}

func writeWatchPreview(w io.Writer, p api.MemoryWatchPreview, asJSON bool) error {
	if asJSON {
		return writeCLIJSON(w, p)
	}
	if _, err := fmt.Fprintf(w, "action=%s collection_id=%s destination=%q profile=%q profiles=%q\n", p.Action, p.CollectionID, p.Destination, p.Profile, p.Profiles); err != nil {
		return fmt.Errorf("writing watch preview summary: %w", err)
	}
	for _, name := range p.Included {
		if _, err := fmt.Fprintf(w, "include %q\n", name); err != nil {
			return fmt.Errorf("writing watch preview included path: %w", err)
		}
	}
	for _, name := range p.Excluded {
		if _, err := fmt.Fprintf(w, "exclude %q\n", name); err != nil {
			return fmt.Errorf("writing watch preview excluded path: %w", err)
		}
	}
	_, err := fmt.Fprintf(w, "entry_units=%d entry_limit=%d polling_expected=%t\n%s\nmemory = %q\n",
		p.EntryUnits, p.EntryLimit, p.PollingExpected, p.Retention, p.Activation)
	if err != nil {
		return fmt.Errorf("writing watch preview activation: %w", err)
	}
	return nil
}

func writeWatchWait(w io.Writer, r api.WatchedSourceWait, asJSON bool) error {
	var err error
	switch {
	case asJSON:
		err = writeCLIJSON(w, r)
	case r.Outcome == "accepted":
		_, err = fmt.Fprintf(w, "accepted watch=%q path=%q vault=%s collection=%s lineage=%s node=%d version=%s sha256=%s size=%d observed_at=%s is_current=%t lexical=%s\n",
			r.Watch, r.Path, r.VaultID, r.CollectionID, r.LineageID, r.NodeID, r.ContentVersionID, r.SHA256, *r.Size, r.ObservedAt, *r.IsCurrent, r.Indexing.Lexical)
	case r.Outcome == "source_changed" && r.ObservedSize != nil:
		_, err = fmt.Fprintf(w, "source_changed expected_sha256=%s observed_sha256=%s observed_size=%d\n", r.ExpectedSHA256, r.ObservedSHA256, *r.ObservedSize)
	default:
		_, err = fmt.Fprintln(w, r.Outcome)
	}
	if err != nil {
		return fmt.Errorf("writing watch wait: %w", err)
	}
	code := exitGeneral
	switch r.Outcome {
	case "accepted":
		return nil
	case "source_missing", "source_retired", "unavailable":
		code = exitNotFound
	case "source_changed":
		code = exitStale
	case "timeout", "unobserved":
		code = exitBusy
	}
	return &exitError{code: code, err: fmt.Errorf("watch wait: %s", r.Outcome)}
}

var watchPreviewJSON bool
var watchPreviewCmd = &cobra.Command{
	Use:     "preview <name>",
	Short:   "Preview the files and retention policy for a local Memory watch",
	Example: "  docbank watch preview notes --json",
	Args:    cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		c, err := daemonconn.Ensure(cmd.Context())
		if err != nil {
			return err
		}
		preview, err := c.PreviewMemoryWatch(cmd.Context(), args[0])
		if err != nil {
			return err
		}
		return writeWatchPreview(cmd.OutOrStdout(), preview, watchPreviewJSON)
	},
}

var watchWaitHash string
var watchWaitTimeout time.Duration
var watchWaitJSON bool
var watchWaitCmd = &cobra.Command{
	Use:   "wait <name> <relative-path> --sha256 <digest>",
	Short: "Checkpoint one Memory file against the writer's SHA-256",
	Example: `  docbank watch wait notes runbooks/restore.md --sha256 <digest> --json
  docbank watch wait notes draft.md --sha256 <digest> --timeout 0s`,
	Long: `Supply the raw SHA-256 from the writing machine. The active watch checks
the relative Markdown path and may import it. Wait for acceptance before
overwriting a save. Indexing can still be pending. A receipt does not
prevent pruning.

Accepted exits 0. Inaccessible exits 1 and invalid usage exits 2.
Missing, retired or unavailable exits 3. Changed bytes or identity exit 4.
Unobserved or timed out exits 5. Use --json to inspect any outcome.`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if watchWaitTimeout < 0 || watchWaitTimeout > 50*time.Second || watchWaitTimeout%time.Second != 0 {
			return usageError(errors.New("timeout must be a whole number of seconds between 0s and 50s"))
		}
		if !canonical.IsSHA256Hex(watchWaitHash) {
			return usageError(errors.New("--sha256 must contain 64 lowercase hexadecimal characters"))
		}
		if !api.ValidMemorySourceRef(args[1]) {
			return usageError(errors.New("expected a canonical slash-separated relative path"))
		}
		c, err := daemonconn.Ensure(cmd.Context())
		if err != nil {
			return err
		}
		result, err := c.WaitWatchedSource(cmd.Context(), args[0], args[1], watchWaitHash, int64(watchWaitTimeout/time.Second))
		if errors.Is(err, store.ErrNotFound) {
			result = api.WatchedSourceWait{Watch: args[0], Path: args[1], ExpectedSHA256: watchWaitHash, Outcome: "unavailable"}
		} else if err != nil {
			return err
		}
		return writeWatchWait(cmd.OutOrStdout(), result, watchWaitJSON)
	},
}
