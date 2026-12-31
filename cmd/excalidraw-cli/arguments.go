package main

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"
)

type commandIO struct {
	in       io.Reader
	out, err io.Writer
}

func commandStreams(cmd *cobra.Command) commandIO {
	return commandIO{in: cmd.InOrStdin(), out: cmd.OutOrStdout(), err: cmd.ErrOrStderr()}
}

type clientOptions struct {
	socket, input, format, output string
	after                         uint64
	payload, allowLast, preview   bool
	selection                     selectionFlags
}

func roomCommand(name, short string, payload bool, configure func(*cobra.Command, *clientOptions)) *cobra.Command {
	opts := clientOptions{payload: payload, input: "-", format: "excalidraw"}
	cmd := &cobra.Command{Use: name, Short: short, Args: cobra.NoArgs}
	cmd.Flags().StringVar(&opts.socket, "socket", "", "Private session socket")
	example := "excalidraw-cli " + name + " --socket /tmp/drawing/a.sock"
	if payload {
		cmd.Flags().StringVar(&opts.input, "input", "-", "JSON input file or stdin")
		example += " --input request.json"
	}
	cmd.Example = "  " + example
	if configure != nil {
		configure(cmd, &opts)
	}
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		if name == "export" && ((opts.socket != "" && cmd.Flags().Changed("input")) ||
			(opts.socket == "" && cmd.Flags().Changed("socket"))) {
			return fmt.Errorf("choose either --socket for a live export or --input for a local export")
		}
		return exitResult(runClient(cmd.Context(), commandStreams(cmd), name, opts))
	}
	return cmd
}

func argumentError(out io.Writer, message string) int {
	_, _ = fmt.Fprintln(out, message)
	return 2
}
