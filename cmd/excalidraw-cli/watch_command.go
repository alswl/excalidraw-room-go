package main

import (
	"github.com/alswl/excalidraw-room-go/pkg/cli/services"
	"github.com/spf13/cobra"
)

func init() {
	registerCommand(func() *cobra.Command {
		return roomCommand("watch", "Wait for a scene or connection change", false, func(cmd *cobra.Command, opts *services.ClientOptions) {
			cmd.Flags().Uint64Var(&opts.After, "after", 0, "Watch for the next revision after this value")
		})
	})
}
