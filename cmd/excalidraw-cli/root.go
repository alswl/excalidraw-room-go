package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/alswl/excalidraw-room-go/pkg/cli/config"
	"github.com/spf13/cobra"
)

var commandFactories []func() *cobra.Command

func registerCommand(factory func() *cobra.Command) {
	commandFactories = append(commandFactories, factory)
}

func newRoot() *cobra.Command {
	var settingsFile string
	root := &cobra.Command{
		Use: "excalidraw-cli", Short: "Collaborate in a native Excalidraw room from the command line.",
		Example:       "  excalidraw-cli status --socket /tmp/drawing/a.sock",
		SilenceErrors: true, SilenceUsage: true, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	flags := root.PersistentFlags()
	flags.StringVar(&settingsFile, "config", "", "CLI defaults file")
	flags.Bool("json", false, "Write the machine-readable JSON response")
	flags.Bool("plain", false, "Write unstyled status and compact data")
	flags.BoolP("verbose", "v", false, "Show command progress and build information")
	flags.BoolP("quiet", "q", false, "Suppress progress messages")
	root.PersistentPreRunE = func(cmd *cobra.Command, _ []string) error {
		jsonOutput, _ := cmd.Flags().GetBool("json")
		plainOutput, _ := cmd.Flags().GetBool("plain")
		if jsonOutput && plainOutput {
			return errors.New("choose either --json or --plain")
		}
		if cmd == root || cmd.Name() == "version" || cmd.Name() == "help" || cmd.Name() == "completion" {
			return nil
		}
		return config.Apply(cmd.Flags(), settingsFile, flags.Changed("config"))
	}
	for _, factory := range commandFactories {
		root.AddCommand(factory())
	}
	return root
}

func Execute() int {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	root := newRoot()
	root.SetIn(os.Stdin)
	root.SetOut(processOutput{ctx: ctx, file: os.Stdout})
	// Keep cancellation diagnostics best-effort even if stderr is redirected
	// to the same unread pipe.
	root.SetErr(processOutput{ctx: ctx, file: os.Stderr, grace: 100 * time.Millisecond})
	args := os.Args[1:]
	if len(args) > 1 && (args[0] == "--help" || args[0] == "-h") {
		return argumentError(root.ErrOrStderr(), "Help accepts no extra arguments.")
	}
	root.SetArgs(compatibleArgs(root, args))
	return executeCommand(ctx, root)
}

type commandExit int

func (e commandExit) Error() string { return fmt.Sprintf("command exited %d", e) }

func exitResult(code int) error {
	if code == 0 {
		return nil
	}
	return commandExit(code)
}

func executeCommand(ctx context.Context, root *cobra.Command) int {
	err := root.ExecuteContext(ctx)
	if err == nil {
		return 0
	}
	var code commandExit
	if errors.As(err, &code) {
		return int(code)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return 1
	}
	_, _ = fmt.Fprintln(root.ErrOrStderr(), err)
	return 2
}

// Standard flag previously accepted either one or two dashes for long names.
func compatibleArgs(root *cobra.Command, args []string) []string {
	if len(args) == 0 {
		return args
	}
	if args[0] == "--version" {
		return append([]string{"version"}, args[1:]...)
	}
	cmd, _, err := root.Find(args)
	if err != nil || cmd == root {
		return args
	}
	cmd.InitDefaultHelpFlag()
	out := append([]string(nil), args...)
	consume := false
	for i := 1; i < len(out); i++ {
		token := out[i]
		if consume {
			consume = false
			continue
		}
		if token == "--" {
			break
		}
		name := strings.TrimLeft(token, "-")
		name, _, assigned := strings.Cut(name, "=")
		if !strings.HasPrefix(token, "-") {
			continue
		}
		flag := cmd.Flags().Lookup(name)
		if flag == nil && len(name) == 1 {
			flag = cmd.Flags().ShorthandLookup(name)
		}
		if flag == nil {
			continue
		}
		if !strings.HasPrefix(token, "--") && len(name) > 1 {
			out[i] = "-" + token
		}
		consume = !assigned && flag.NoOptDefVal == ""
	}
	return out
}
