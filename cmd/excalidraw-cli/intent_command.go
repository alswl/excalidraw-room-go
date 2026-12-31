package main

import "github.com/spf13/cobra"

func init() {
	registerCommand(func() *cobra.Command {
		return roomCommand("intent", "Preview a managed drawing intent", true, nil)
	})
}
