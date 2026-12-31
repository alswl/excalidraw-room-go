package main

import "github.com/spf13/cobra"

func init() {
	registerCommand(func() *cobra.Command {
		return roomCommand("reconnect", "Reconnect the session and await a complete scene", false, nil)
	})
}
