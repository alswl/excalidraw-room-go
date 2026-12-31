package main

import "github.com/spf13/cobra"

func init() {
	registerCommand(func() *cobra.Command {
		return roomCommand("draw", "Preview a native drawing", true, nil)
	})
}
