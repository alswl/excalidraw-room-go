package main

import (
	"github.com/alswl/excalidraw-room-go/pkg/cli/services"
	"github.com/spf13/cobra"
)

func init() {
	registerCommand(func() *cobra.Command {
		return roomCommand("export", "Export a local drawing or a live scene", false, func(cmd *cobra.Command, opts *services.ClientOptions) {
			flags := cmd.Flags()
			inputFlags(cmd, opts, "Drawing file or stdin for a local export")
			flags.StringVar(&opts.Format, "format", "excalidraw", "Export format: excalidraw, png, or svg")
			flags.StringVarP(&opts.Output, "output", "o", "", "New export file or - for stdout (use ./- for a file named -)")
			flags.BoolVar(&opts.Preview, "preview", false, "Validate a proposed export without creating the file")
			flags.BoolFunc("dry-run", "Validate a proposed export without creating the file", func(value string) error {
				return flags.Lookup("preview").Value.Set(value)
			})
			flags.BoolVar(&opts.Stdout, "stdout", false, "Stream the drawing bytes to stdout, like --output -")
			cmd.Example += "\n  excalidraw-cli export --input - --output - < drawing.excalidraw > copy.excalidraw" +
				"\n  excalidraw-cli export --input drawing.excalidraw -o - --format png > drawing.png"
		})
	})
}
