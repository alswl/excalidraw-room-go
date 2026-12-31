package main

import (
	"github.com/alswl/excalidraw-room-go/pkg/cli/services"
	"github.com/spf13/cobra"
)

func init() {
	registerCommand(func() *cobra.Command {
		var base, invite string
		cmd := &cobra.Command{
			Use: "storage-snapshot", Short: "Read a scene from the configured storage API", Args: cobra.NoArgs,
			Example: "  excalidraw-cli storage-snapshot --storage-url http://localhost:8080/api/v2 --invite room.invite",
			RunE: func(cmd *cobra.Command, _ []string) error {
				return exitResult(services.StorageSnapshot(cmd.Context(), commandStreams(cmd), base, invite))
			},
		}
		cmd.Flags().StringVar(&base, "storage-url", "", "Self-hosted HTTP storage API base")
		cmd.Flags().StringVar(&invite, "invite", "", "Private invitation file or stdin")
		return cmd
	})
}
