package main

import "github.com/spf13/cobra"

func init() {
	registerCommand(func() *cobra.Command {
		return roomCommand("preview", "Preview edit records without writing", true, nil)
	})
}
