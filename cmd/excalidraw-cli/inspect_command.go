package main

import "github.com/spf13/cobra"

func init() {
	registerCommand(func() *cobra.Command {
		return roomCommand("inspect", "Inspect the complete scene and dependency tokens", false, nil)
	})
}
