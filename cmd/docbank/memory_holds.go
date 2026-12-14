package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/spf13/cobra"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/canonical"
	"go.kenn.io/docbank/internal/daemonconn"
	"go.kenn.io/docbank/internal/store"
)

func init() {
	holds := &cobra.Command{
		Use:   "holds",
		Short: "Protect exact versions from cleanup and manage their holds",
		Long: `Create a hold from the saved JSON output of watch wait. List the collection's
active and released holds to check for other users of a version. Release each
hold separately when its evidence is no longer needed.

For a detached watch or an excluded path, list and release support explicit
archive administration with --archive-admin. The daemon requires its master
key and a loopback connection. A local proxy can appear as a loopback peer.`,
		Annotations: map[string]string{helpOnlyAnnotation: helpOnlyMarker},
		RunE:        commandGroupHelp,
	}
	holds.AddCommand(newMemoryHoldCreateCommand(), newMemoryHoldListCommand(), newMemoryHoldReleaseCommand())
	memoryCmd.AddCommand(holds)
}

func newMemoryHoldCreateCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Protect the version in an accepted watch receipt",
		Long: `Save the output of watch wait --json locally. Check the digest and size
against the bytes you wrote. Use a distinct key per claim and keep secrets
out of the key and reason. To retry, reuse the original file, key and reason.
Replaying a released hold exits 4. With --json it prints the released hold
so you can inspect it. A retry cannot reactivate the hold.`,
		Example: `  docbank memory holds create --receipt receipt.json --key drill-01 --reason "Restore drill" --json`,
		Args:    cobra.NoArgs,
	}
	receipt := cmd.Flags().String("receipt", "", "local watch wait JSON file (up to 64 KiB)")
	key := cmd.Flags().String("key", "", "idempotency key (1-128 ASCII letters, digits, or . _ : # -)")
	reason := cmd.Flags().String("reason", "", "retention reason (1-256 UTF-8 bytes, no surrounding whitespace, control characters, slashes or backslashes)")
	asJSON := cmd.Flags().Bool("json", false, "print JSON to stdout")
	for _, name := range []string{"receipt", "key", "reason"} {
		_ = cmd.MarkFlagRequired(name)
	}
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		ctx := cmd.Context()
		obs, err := readMemoryHoldReceipt(ctx, *receipt)
		if err != nil {
			return err
		}
		req := store.MemoryHoldRequest{Observation: obs, Key: *key, Reason: *reason}
		if err := store.ValidateMemoryHoldRequest(req); err != nil {
			return usageError(err)
		}
		c, err := daemonconn.Ensure(ctx)
		if err != nil {
			return err
		}
		vault, err := c.API().VaultIdentity(ctx)
		if err != nil {
			return err
		}
		if vault == nil || vault.VaultID != obs.VaultID {
			return errors.New("receipt vault does not match the selected vault")
		}
		hold, err := c.CreateMemoryHold(ctx, req)
		if errors.Is(err, daemonconn.ErrMemoryHoldReleased) {
			if *asJSON {
				if writeErr := writeCLIJSON(cmd.OutOrStdout(), hold); writeErr != nil {
					return writeErr
				}
			}
			return withHint(&exitError{code: exitStale, err: err},
				"inspect the collection's holds before using this version as evidence")
		}
		if err != nil {
			return err
		}
		return writeMemoryHold(cmd.OutOrStdout(), hold, *asJSON)
	}
	return cmd
}

func readMemoryHoldReceipt(ctx context.Context, path string) (store.MemoryObservation, error) {
	var obs store.MemoryObservation
	if err := ctx.Err(); err != nil {
		return obs, err
	}
	f, err := os.Open(path)
	if err != nil {
		return obs, fmt.Errorf("opening watch receipt: %w", err)
	}
	defer func() { _ = f.Close() }()
	const limit = 64 << 10
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return obs, fmt.Errorf("reading watch receipt: %w", err)
	}
	if len(data) > limit {
		return obs, usageError(errors.New("watch receipt exceeds 64 KiB"))
	}
	// The HTTP response may include Huma's schema link. Only the observation
	// is forwarded, whether the receipt came from HTTP or watch wait --json.
	var wait struct {
		api.WatchedSourceWait

		Schema string `json:"$schema,omitzero"`
	}
	if err := json.Unmarshal(data, &wait, json.RejectUnknownMembers(true)); err != nil {
		return obs, usageError(errors.New("receipt must contain one watch wait JSON result"))
	}
	if wait.Outcome != "accepted" {
		return obs, usageError(errors.New("watch receipt must have outcome accepted"))
	}
	if !canonical.IsSHA256Hex(wait.ExpectedSHA256) || wait.ExpectedSHA256 != wait.SHA256 {
		return obs, usageError(errors.New("receipt sha256 must match expected_sha256"))
	}
	if wait.Size == nil || wait.Watch == "" || wait.IsCurrent == nil || wait.Indexing == nil ||
		wait.ObservedSHA256 != "" || wait.ObservedSize != nil {
		return obs, usageError(errors.New("incomplete or contradictory accepted watch receipt"))
	}
	observedAt, err := time.Parse(time.RFC3339Nano, wait.ObservedAt)
	if err != nil || observedAt.UTC().Format(time.RFC3339Nano) != wait.ObservedAt {
		return obs, usageError(errors.New("receipt observed_at must be a UTC RFC3339Nano timestamp"))
	}
	return store.MemoryObservation{
		CollectionID: wait.CollectionID, LineageID: wait.LineageID, VaultID: wait.VaultID,
		Path: wait.Path, NodeID: wait.NodeID, ContentVersionID: wait.ContentVersionID,
		SHA256: wait.SHA256, Size: *wait.Size, ObservedAt: observedAt,
	}, nil
}

func newMemoryHoldListCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   listCommand,
		Short: "List active and released holds in one collection",
		Long: `Use collection_id from the watch receipt. Continue with --after set to
next_after from the previous page until that value is empty.`,
		Example: `  docbank memory holds list --collection <collection-id> --json`,
		Args:    cobra.NoArgs,
	}
	collection := cmd.Flags().String("collection", "", "collection UUID from the watch receipt")
	_ = cmd.MarkFlagRequired("collection")
	archiveAdmin := cmd.Flags().Bool("archive-admin", false, "use loopback archive administration for detached watches or excluded paths (requires the daemon master key)")
	after := cmd.Flags().String("after", "", "next_after from the previous page")
	limit := cmd.Flags().Int("limit", 100, "maximum holds to return (1-250)")
	asJSON := cmd.Flags().Bool("json", false, "print JSON to stdout")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		if *limit < 1 || *limit > 250 {
			return usageError(errors.New("--limit must be between 1 and 250"))
		}
		if *after != "" && !daemonconn.IsCanonicalUUIDv4(*after) {
			return usageError(errors.New("--after must be a hold UUID"))
		}
		c, err := memoryCollectionConnection(cmd.Context(), *collection)
		if err != nil {
			return err
		}
		list := c.ListMemoryHolds
		if *archiveAdmin {
			list = c.ListArchiveMemoryHolds
		}
		page, err := list(cmd.Context(), *collection, *after, *limit)
		if err != nil {
			return err
		}
		w := cmd.OutOrStdout()
		if *asJSON {
			return writeCLIJSON(w, page)
		}
		for _, hold := range page.Items {
			if err := writeMemoryHold(w, hold, false); err != nil {
				return err
			}
		}
		if page.NextAfter != "" {
			if _, err := fmt.Fprintf(w, "Continue with --after %s\n", page.NextAfter); err != nil {
				return fmt.Errorf("writing hold cursor: %w", err)
			}
		}
		return nil
	}
	return cmd
}

func newMemoryHoldReleaseCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "release <hold-id>",
		Short: "Release one hold by its UUID",
		Long: `Check references to this version before releasing its hold. Release leaves
other holds intact. A later prune or trash cleanup can remove an unprotected
version.`,
		Example: `  docbank memory holds release <hold-id> --collection <collection-id> --json`,
		Args:    cobra.ExactArgs(1),
	}
	collection := cmd.Flags().String("collection", "", "collection UUID from the watch receipt")
	_ = cmd.MarkFlagRequired("collection")
	archiveAdmin := cmd.Flags().Bool("archive-admin", false, "use loopback archive administration for detached watches or excluded paths (requires the daemon master key)")
	asJSON := cmd.Flags().Bool("json", false, "print JSON to stdout")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if !daemonconn.IsCanonicalUUIDv4(args[0]) {
			return usageError(errors.New("hold ID must be a UUID"))
		}
		c, err := memoryCollectionConnection(cmd.Context(), *collection)
		if err != nil {
			return err
		}
		release := c.ReleaseMemoryHold
		if *archiveAdmin {
			release = c.ReleaseArchiveMemoryHold
		}
		hold, err := release(cmd.Context(), *collection, args[0])
		if err != nil {
			return err
		}
		return writeMemoryHold(cmd.OutOrStdout(), hold, *asJSON)
	}
	return cmd
}

func memoryCollectionConnection(ctx context.Context, collection string) (*daemonconn.Connection, error) {
	if !daemonconn.IsCanonicalUUIDv4(collection) {
		return nil, usageError(errors.New("--collection must be a collection UUID"))
	}
	return daemonconn.Ensure(ctx)
}

func writeMemoryHold(w io.Writer, hold store.MemoryHold, asJSON bool) error {
	if asJSON {
		return writeCLIJSON(w, hold)
	}
	state := "active"
	if hold.ReleasedAt != nil {
		state = "released"
	}
	obs := hold.Observation
	_, err := fmt.Fprintf(w, "%s %s  collection=%s  version=%s  path=%q  key=%q  owner=%q  reason=%q\n",
		hold.ID, state, obs.CollectionID, obs.ContentVersionID, obs.Path, hold.Key, hold.Owner, hold.Reason)
	if err != nil {
		return fmt.Errorf("writing memory hold: %w", err)
	}
	return nil
}
