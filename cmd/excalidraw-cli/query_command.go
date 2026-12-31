package main

import "github.com/spf13/cobra"

func init() {
	registerCommand(func() *cobra.Command {
		return roomCommand("query", "Query selected elements and dependencies", true, nil)
	})
}
