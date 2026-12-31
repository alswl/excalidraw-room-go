package main

import "github.com/spf13/cobra"

func init() {
	registerCommand(func() *cobra.Command {
		return roomCommand("undo", "Preview a conditional undo", true, nil)
	})
}
