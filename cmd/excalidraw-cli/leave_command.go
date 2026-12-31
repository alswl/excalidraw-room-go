package main

import "github.com/spf13/cobra"

func init() {
	registerCommand(func() *cobra.Command {
		return roomCommand("leave", "Leave the room after checking for a complete replica", false, func(cmd *cobra.Command, opts *clientOptions) {
			cmd.Flags().BoolVar(&opts.allowLast, "allow-last-copy", false, "Leave after accepting the last-copy warning")
		})
	})
}
