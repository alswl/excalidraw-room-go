package main

import (
	"fmt"

	"github.com/alswl/excalidraw-room-go/pkg/cli/common"
	"github.com/alswl/excalidraw-room-go/pkg/cli/services"
	"github.com/spf13/cobra"
)

func init() { registerCommand(newServeCommand) }

func newServeCommand() *cobra.Command {
	var opts services.ServeOptions
	cmd := &cobra.Command{
		Use: "serve", Short: "Start a private native room session", Args: cobra.NoArgs,
		Example: "  excalidraw-cli serve --socket /tmp/drawing/a.sock --relay http://localhost:3002 --invite room.invite\n" +
			"  excalidraw-cli serve --socket /tmp/drawing/a.sock --relay http://localhost:3002 --create --invite-out room.invite",
	}
	flags := cmd.Flags()
	flags.StringVar(&opts.Socket, "socket", "", "Private session socket")
	flags.StringVar(&opts.Relay, "relay", "", "Native room relay URL")
	flags.BoolVar(&opts.Create, "create", false, "Create and initialize a random new room")
	flags.StringVar(&opts.Invite, "invite", "", "Private invitation file or stdin")
	flags.StringVar(&opts.InviteOut, "invite-out", "", "New private file for the generated invitation")
	flags.StringVar(&opts.Seed, "seed", "", "Native drawing file for a newly created room")
	flags.StringVar(&opts.StorageURL, "storage-url", "", "Self-hosted HTTP storage API base, including its prefix")
	flags.StringVar(&opts.FastProvider, "fast-provider", "", "Authorize openai or typesafe to receive fast layout geometry in this session")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		if opts.Create && flags.Changed("invite") {
			return fmt.Errorf("use --invite only when joining an existing room")
		}
		if !opts.Create {
			for _, name := range []string{"seed", "invite-out"} {
				if flags.Changed(name) {
					return fmt.Errorf("use --%s only with serve --create", name)
				}
			}
		}
		if opts.FastProvider != "" && !common.ValidDecisionProvider(opts.FastProvider) {
			return fmt.Errorf("use --fast-provider openai or --fast-provider typesafe")
		}
		return exitResult(services.Serve(cmd.Context(), commandStreams(cmd), opts))
	}
	return cmd
}
