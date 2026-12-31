package main

import (
	"github.com/alswl/excalidraw-room-go/pkg/cli/services"
	"github.com/spf13/cobra"
)

func init() {
	registerCommand(func() *cobra.Command {
		return roomCommand("export", "Export a local drawing or a live scene", false, func(cmd *cobra.Command, opts *services.ClientOptions) {
			flags := cmd.Flags()
			flags.StringVar(&opts.Input, "input", "-", "Drawing file or stdin for a local export")
			flags.StringVar(&opts.Format, "format", "excalidraw", "Export format: excalidraw, png, or svg")
			flags.StringVarP(&opts.Output, "output", "o", "", "New export file")
			flags.BoolVar(&opts.Preview, "preview", false, "Validate a proposed export without creating the file")
			cmd.Example += "\n  excalidraw-cli export --input drawing.excalidraw --output drawing.png --format png"
		})
	})
}
