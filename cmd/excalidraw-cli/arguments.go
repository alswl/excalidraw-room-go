package main

import (
	"fmt"
	"io"

	"github.com/alswl/excalidraw-room-go/pkg/cli/common"
	"github.com/alswl/excalidraw-room-go/pkg/cli/services"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

func commandStreams(cmd *cobra.Command) common.Streams {
	io := common.Streams{In: cmd.InOrStdin(), Out: cmd.OutOrStdout(), Err: cmd.ErrOrStderr(), Mode: common.JSON}
	jsonOutput, _ := cmd.Flags().GetBool("json")
	plainOutput, _ := cmd.Flags().GetBool("plain")
	io.Quiet, _ = cmd.Flags().GetBool("quiet")
	io.Verbose, _ = cmd.Flags().GetBool("verbose")
	if plainOutput {
		io.Mode = common.Plain
	} else if !jsonOutput {
		if file, ok := io.Out.(interface{ Fd() uintptr }); ok && term.IsTerminal(int(file.Fd())) {
			io.Mode = common.Human
		}
	}
	return io
}

func roomCommand(name, short string, payload bool, configure func(*cobra.Command, *services.ClientOptions)) *cobra.Command {
	opts := services.ClientOptions{Payload: payload, Input: "-", Format: "excalidraw"}
	cmd := &cobra.Command{Use: name, Short: short, Args: cobra.NoArgs}
	cmd.Flags().StringVar(&opts.Socket, "socket", "", "Private session socket")
	example := "excalidraw-cli " + name + " --socket /tmp/drawing/a.sock"
	if payload {
		inputFlags(cmd, &opts, "JSON input file or stdin")
		example += " --input request.json"
	}
	cmd.Example = "  " + example
	if configure != nil {
		configure(cmd, &opts)
	}
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		if name == "export" {
			explicitSocket := cmd.Flags().Changed("socket")
			explicitInput := cmd.Flags().Changed("input") || cmd.Flags().Changed("file")
			if explicitSocket && (explicitInput || opts.Socket == "") {
				return fmt.Errorf("choose either --socket for a live export or --input for a local export")
			}
			if explicitInput {
				opts.Socket = ""
			}
		}
		return exitResult(services.RunClient(cmd.Context(), commandStreams(cmd), name, opts))
	}
	return cmd
}

func inputFlags(cmd *cobra.Command, opts *services.ClientOptions, usage string) {
	cmd.Flags().StringVar(&opts.Input, "input", "-", usage)
	cmd.Flags().StringVarP(&opts.Input, "file", "f", "-", "Alias for --input")
}

func argumentError(out io.Writer, message string) int {
	_, _ = fmt.Fprintln(out, message)
	return 2
}
