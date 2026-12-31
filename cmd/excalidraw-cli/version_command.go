package main

import (
	"fmt"

	"github.com/spf13/cobra"
)

func init() {
	registerCommand(func() *cobra.Command {
		return &cobra.Command{
			Use: "version", Short: "Print the CLI version", Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				_, err := fmt.Fprintln(cmd.OutOrStdout(), cliVersion())
				return err
			},
		}
	})
}
