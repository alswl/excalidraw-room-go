package main

import (
	"github.com/alswl/excalidraw-room-go/pkg/cli/services"
	"github.com/spf13/cobra"
)

func init() {
	registerCommand(func() *cobra.Command {
		return roomCommand("leave", "Leave the room after checking for a complete replica", false, func(cmd *cobra.Command, opts *services.ClientOptions) {
			cmd.Flags().BoolVar(&opts.AllowLast, "allow-last-copy", false, "Leave after accepting the last-copy warning")
			cmd.Flags().BoolFunc("force", "Accept the last-copy warning and leave", func(value string) error {
				return cmd.Flags().Lookup("allow-last-copy").Value.Set(value)
			})
		})
	})
}
