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
)

var watchCmd = &cobra.Command{
	Long: `Watched inboxes are configured in $DOCBANK_HOME/config.toml. Edit that
config and restart the daemon to change what is watched. Use list to inspect
watches and wait to confirm that a watch accepted a file's exact bytes.`,
	GroupID: groupSources,
	Use:     "watch",
	Short:   "Inspect watched inboxes and confirm accepted files",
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

var watchWaitHash string
var watchWaitTimeout time.Duration
var watchWaitJSON bool

var watchWaitCmd = &cobra.Command{
	Example: `  docbank watch wait working-notes notes/today.md --sha256 <hex>
  docbank watch wait working-notes notes/today.md --sha256 <hex> --timeout 0s --json`,
	Use:   "wait <watch> <source-ref> --sha256 <hex>",
	Short: "Wait until a watch accepts a file's exact bytes",
	Long: `Wait up to --timeout for a watch to accept a file with the expected SHA-256.
<source-ref> is the file's path relative to the watch's source folder.

Outcomes: accepted (exit 0), source_missing (exit 3), source_changed (exit 4:
a later check saw other accepted bytes, and the accepted bytes still differ
from the expected ones at the deadline), or timeout (exit 5).
An accepted receipt names the document and a retained version holding those
bytes, not a particular save; merged or skipped saves get no receipt.
Lexical indexing is separate: accepted may report lexical=pending. To wait for
search, call again; an accepted hash returns at once with current readiness.
--json prints the receipt even when the exit code is nonzero.`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if watchWaitTimeout < 0 || watchWaitTimeout > 50*time.Second || watchWaitTimeout%time.Second != 0 {
			return usageError(errors.New("timeout must be a whole number of seconds between 0s and 50s"))
		}
		if !canonical.IsSHA256Hex(watchWaitHash) {
			return usageError(errors.New("--sha256 must contain 64 lowercase hexadecimal characters"))
		}
		c, err := daemonconn.Ensure(cmd.Context())
		if err != nil {
			return err
		}
		result, err := c.WaitWatchedSource(cmd.Context(), args[0], args[1], watchWaitHash, int64(watchWaitTimeout/time.Second))
		if err != nil {
			return err
		}
		return writeWatchWait(cmd.OutOrStdout(), result, watchWaitJSON)
	},
}

func writeWatchWait(w io.Writer, result api.WatchedSourceWait, asJSON bool) error {
	var err error
	if asJSON {
		err = writeCLIJSON(w, result)
	} else if result.Outcome == "accepted" {
		_, err = fmt.Fprintf(w, "%s node=%d version=%s sha256=%s size=%d lexical=%s\n", result.Outcome, result.NodeID, result.ContentVersionID, result.SHA256, *result.Size, result.Indexing.Lexical)
	} else {
		_, err = fmt.Fprintln(w, result.Outcome)
	}
	if err != nil {
		return fmt.Errorf("writing watch wait: %w", err)
	}
	switch result.Outcome {
	case "source_missing":
		return &exitError{code: exitNotFound, err: errors.New("watched source missing")}
	case "source_changed":
		return &exitError{code: exitStale, err: errors.New("watched source changed")}
	case "timeout":
		return &exitError{code: exitBusy, err: errors.New("watch wait timed out")}
	}
	return nil
}

func init() {
	watchListCmd.Flags().BoolVar(&watchListJSON, "json", false, "print JSON to stdout")
	watchWaitCmd.Flags().StringVar(&watchWaitHash, "sha256", "", "lowercase hex SHA-256 of the file bytes to confirm")
	watchWaitCmd.Flags().DurationVar(&watchWaitTimeout, "timeout", 30*time.Second, "maximum wait in whole seconds, 0s to 50s; 0s checks once")
	watchWaitCmd.Flags().BoolVar(&watchWaitJSON, "json", false, "print JSON to stdout")
	_ = watchWaitCmd.MarkFlagRequired("sha256")
	watchCmd.AddCommand(watchListCmd, watchWaitCmd)
	rootCmd.AddCommand(watchCmd)
}
