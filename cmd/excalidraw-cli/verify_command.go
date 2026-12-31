package main

import "github.com/spf13/cobra"

func init() {
	registerCommand(func() *cobra.Command {
		return roomCommand("verify", "Record independent intent verification", true, nil)
	})
}
