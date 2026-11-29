package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"go.kenn.io/docbank/internal/apiclient"
	"go.kenn.io/docbank/internal/daemonconn"
)

var gcApply applyFlags

var gcCmd = &cobra.Command{
	Example: `  docbank vault gc
  docbank vault gc --apply`,
	GroupID: groupOperations,
	Use:     "gc",
	Short:   "Reclaim unreachable blobs (dry-run unless --apply)",
	Long: `Remove authority for blobs with no remaining references. With --apply, loose
files are reclaimed immediately; packed payload becomes logically dead and
requires a separate storage repack to reclaim physical pack space.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		run, err := gcApply.enabled(cmd)
		if err != nil {
			return err
		}
		c, err := daemonconn.Ensure(cmd.Context())
		if err != nil {
			return err
		}
		rep, err := c.API().Gc(cmd.Context(), &apiclient.GcRequestOptions{Body: &apiclient.GcBody{Run: run}})

		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(),
			"%d candidate blob(s), %d untracked file(s), %d loose byte(s) reclaimable\n",
			rep.CandidateBlobs, rep.UntrackedFiles, rep.ReclaimableBytes)
		if rep.PendingPackedBlobs > 0 {
			_, _ = fmt.Fprintf(cmd.OutOrStdout(),
				"%d packed blob(s), %d stored byte(s) pending repack\n",
				rep.PendingPackedBlobs, rep.PendingPackedBytes)
			if run {
				_, _ = fmt.Fprintln(cmd.OutOrStdout(), "Run docbank storage repack to reclaim space. Default thresholds can skip recent or small sparse packs; see docbank storage repack --help.")
			}
		}
		if !run {
			if rep.CandidateBlobs+rep.UntrackedFiles > 0 {
				_, _ = fmt.Fprintln(cmd.OutOrStdout(), "dry run — pass --run to delete")
			}
			return nil
		}
		if rep.Removed > 0 {
			_, _ = fmt.Fprintf(cmd.OutOrStdout(),
				"removed %d blob record(s); reclaimed %d loose file(s), %d byte(s)\n",
				rep.RemovedBlobs, rep.ReclaimedFiles, rep.ReclaimableBytes)
		}
		return nil
	},
}

func init() {
	gcApply.register(gcCmd)
	registerGroupedCommand(vaultCmd, gcCmd, "gc")
}
