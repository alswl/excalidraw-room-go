package main

import (
	"fmt"
	"io"

	"github.com/alswl/excalidraw-room-go/pkg/cli/common"
	"github.com/alswl/excalidraw-room-go/pkg/cli/services"
	"github.com/spf13/cobra"
)

func commandStreams(cmd *cobra.Command) common.Streams {
	return common.Streams{In: cmd.InOrStdin(), Out: cmd.OutOrStdout(), Err: cmd.ErrOrStderr()}
}

func roomCommand(name, short string, payload bool, configure func(*cobra.Command, *services.ClientOptions)) *cobra.Command {
	opts := services.ClientOptions{Payload: payload, Input: "-", Format: "excalidraw"}
	cmd := &cobra.Command{Use: name, Short: short, Args: cobra.NoArgs}
	cmd.Flags().StringVar(&opts.Socket, "socket", "", "Private session socket")
	example := "excalidraw-cli " + name + " --socket /tmp/drawing/a.sock"
	if payload {
		cmd.Flags().StringVar(&opts.Input, "input", "-", "JSON input file or stdin")
		example += " --input request.json"
	}
	cmd.Example = "  " + example
	if configure != nil {
		configure(cmd, &opts)
	}
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		if name == "export" && ((opts.Socket != "" && cmd.Flags().Changed("input")) ||
			(opts.Socket == "" && cmd.Flags().Changed("socket"))) {
			return fmt.Errorf("choose either --socket for a live export or --input for a local export")
		}
		return exitResult(services.RunClient(cmd.Context(), commandStreams(cmd), name, opts))
	}
	return cmd
}

func argumentError(out io.Writer, message string) int {
	_, _ = fmt.Fprintln(out, message)
	return 2
}
