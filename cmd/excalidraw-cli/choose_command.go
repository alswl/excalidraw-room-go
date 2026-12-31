package main

import "github.com/spf13/cobra"

func init() {
	registerCommand(func() *cobra.Command {
		return roomCommand("choose", "Answer an authorized host selection", true, nil)
	})
}
