package main

import "github.com/spf13/cobra"

func init() {
	registerCommand(func() *cobra.Command {
		return roomCommand("watch", "Wait for a scene or connection change", false, func(cmd *cobra.Command, opts *clientOptions) {
			cmd.Flags().Uint64Var(&opts.after, "after", 0, "Watch for the next revision after this value")
		})
	})
}
