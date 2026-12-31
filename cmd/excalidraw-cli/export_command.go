package main

import "github.com/spf13/cobra"

func init() {
	registerCommand(func() *cobra.Command {
		return roomCommand("export", "Export a local drawing or a live scene", false, func(cmd *cobra.Command, opts *clientOptions) {
			flags := cmd.Flags()
			flags.StringVar(&opts.input, "input", "-", "Drawing file or stdin for a local export")
			flags.StringVar(&opts.format, "format", "excalidraw", "Export format: excalidraw, png, or svg")
			flags.StringVarP(&opts.output, "output", "o", "", "New export file")
			flags.BoolVar(&opts.preview, "preview", false, "Validate a proposed export without creating the file")
			cmd.Example += "\n  excalidraw-cli export --input drawing.excalidraw --output drawing.png --format png"
		})
	})
}
