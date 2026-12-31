package main

import "github.com/spf13/cobra"

func init() {
	registerCommand(func() *cobra.Command {
		return roomCommand("readback", "Verify an operation through an independent session", true, nil)
	})
}
