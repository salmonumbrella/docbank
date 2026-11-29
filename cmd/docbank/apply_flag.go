package main

import (
	"errors"

	"github.com/spf13/cobra"
)

type applyFlags struct {
	run, apply bool
}

func (f *applyFlags) register(cmd *cobra.Command) {
	cmd.Flags().BoolVar(&f.run, "run", false, "older spelling of --apply")
	cmd.Flags().BoolVar(&f.apply, "apply", false, "apply the change (default is a dry run)")
}

func (f *applyFlags) enabled(cmd *cobra.Command) (bool, error) {
	if cmd.Flags().Changed("run") && cmd.Flags().Changed("apply") && f.run != f.apply {
		return false, usageError(errors.New("--run and --apply disagree"))
	}
	return f.run || f.apply, nil
}
