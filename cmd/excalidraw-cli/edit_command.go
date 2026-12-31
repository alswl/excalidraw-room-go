package main

import "github.com/spf13/cobra"

func init() {
	registerCommand(func() *cobra.Command {
		return roomCommand("edit", "Preview a native edit", true, nil)
	})
}
