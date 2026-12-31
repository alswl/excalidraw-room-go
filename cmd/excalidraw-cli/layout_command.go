package main

import (
	"github.com/alswl/excalidraw-room-go/pkg/cli/services"
	"github.com/spf13/cobra"
)

func init() {
	registerCommand(func() *cobra.Command {
		return roomCommand("layout", "Preview an arrow label position", true, func(cmd *cobra.Command, opts *services.ClientOptions) {
			p := &opts.Selection
			flags := cmd.Flags()
			flags.StringVar(&p.Mode, "selector", "", "Label selector: fast (default), local, or agent")
			flags.StringVar(&p.Decision, "decision", "", "Authorize one provider for this layout: openai or typesafe")
			flags.BoolVar(&p.Preview, "decision-preview", false, "Authorize sanitized candidate PNG previews")
			flags.BoolVar(&p.Host, "host", false, "Enable a candidate exchange with the current host agent")
			flags.BoolVar(&p.FallbackAgent, "fallback-agent", false, "Allow the host inside the shared Decision fallback budget")
			flags.IntVar(&p.BudgetMS, "budget-ms", 0, "Total selector waiting budget in milliseconds")
			flags.IntVar(&p.DecisionMS, "decision-ms", 0, "Decision per-attempt limit in milliseconds")
			flags.IntVar(&p.AgentMS, "agent-ms", 0, "Host per-attempt limit in milliseconds")
		})
	})
}
