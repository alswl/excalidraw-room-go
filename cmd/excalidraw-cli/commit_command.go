package main

import "github.com/spf13/cobra"

func init() {
	registerCommand(func() *cobra.Command {
		return roomCommand("commit", "Submit a reviewed operation", true, nil)
	})
}
