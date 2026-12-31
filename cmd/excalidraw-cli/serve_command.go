package main

import (
	"fmt"

	"github.com/spf13/cobra"
)

type serveOptions struct {
	socket, relay, invite, inviteOut, seed, storageURL, fastProvider string
	create                                                           bool
}

func init() { registerCommand(newServeCommand) }

func newServeCommand() *cobra.Command {
	var opts serveOptions
	cmd := &cobra.Command{
		Use: "serve", Short: "Start a private native room session", Args: cobra.NoArgs,
		Example: "  excalidraw-cli serve --socket /tmp/drawing/a.sock --relay http://localhost:3002 --invite room.invite\n" +
			"  excalidraw-cli serve --socket /tmp/drawing/a.sock --relay http://localhost:3002 --create --invite-out room.invite",
	}
	flags := cmd.Flags()
	flags.StringVar(&opts.socket, "socket", "", "Private session socket")
	flags.StringVar(&opts.relay, "relay", "", "Native room relay URL")
	flags.BoolVar(&opts.create, "create", false, "Create and initialize a random new room")
	flags.StringVar(&opts.invite, "invite", "", "Private invitation file or stdin")
	flags.StringVar(&opts.inviteOut, "invite-out", "", "New private file for the generated invitation")
	flags.StringVar(&opts.seed, "seed", "", "Native drawing file for a newly created room")
	flags.StringVar(&opts.storageURL, "storage-url", "", "Self-hosted HTTP storage API base, including its prefix")
	flags.StringVar(&opts.fastProvider, "fast-provider", "", "Authorize openai or typesafe to receive fast layout geometry in this session")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		if opts.create && flags.Changed("invite") {
			return fmt.Errorf("use --invite only when joining an existing room")
		}
		if !opts.create {
			for _, name := range []string{"seed", "invite-out"} {
				if flags.Changed(name) {
					return fmt.Errorf("use --%s only with serve --create", name)
				}
			}
		}
		if opts.fastProvider != "" && !validDecisionProvider(opts.fastProvider) {
			return fmt.Errorf("use --fast-provider openai or --fast-provider typesafe")
		}
		return exitResult(serve(cmd.Context(), commandStreams(cmd), opts))
	}
	return cmd
}
