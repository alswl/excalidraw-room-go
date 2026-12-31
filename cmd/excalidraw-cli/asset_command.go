package main

import "github.com/spf13/cobra"

func init() {
	registerCommand(func() *cobra.Command {
		return roomCommand("asset", "Check bytes for an image reference", true, nil)
	})
}
