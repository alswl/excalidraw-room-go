package main

import (
	"encoding/json"
	"fmt"

	"github.com/spf13/cobra"
)

func init() {
	registerCommand(func() *cobra.Command {
		return &cobra.Command{
			Use: "version", Short: "Print the CLI version", Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				jsonOutput, _ := cmd.Flags().GetBool("json")
				if jsonOutput {
					release, commit := versionFields()
					return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]string{
						"version": release, "commit": commit, "build_time": buildTime,
					})
				}
				output := cliVersion()
				if verbose, _ := cmd.Flags().GetBool("verbose"); verbose {
					output += "\nBuild time: " + buildTime
				}
				_, err := fmt.Fprintln(cmd.OutOrStdout(), output)
				return err
			},
		}
	})
}
