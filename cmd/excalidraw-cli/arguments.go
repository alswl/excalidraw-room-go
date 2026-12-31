package main

import (
	"flag"
	"fmt"
	"os"
)

func takesJSON(command string) bool {
	switch command {
	case "preview", "draw", "query", "intent", "commit", "readback", "verify", "asset", "edit", "undo", "import", "layout", "choose":
		return true
	default:
		return false
	}
}

func validateFlags(command string, flags *flag.FlagSet, online bool) string {
	var invalid string
	flags.Visit(func(f *flag.Flag) {
		if invalid != "" {
			return
		}
		var allowed bool
		switch f.Name {
		case "socket":
			allowed = online
		case "input":
			allowed = takesJSON(command) || command == "export" && !online
		case "after":
			allowed = command == "watch"
		case "allow-last-copy":
			allowed = command == "leave"
		case "format", "output", "preview":
			allowed = command == "export"
		case "selector", "decision", "decision-preview", "host", "fallback-agent", "budget-ms", "decision-ms", "agent-ms":
			allowed = command == "layout"
		}
		if !allowed {
			invalid = fmt.Sprintf("Flag --%s does not apply to this invocation of %s.", f.Name, command)
		}
	})
	return invalid
}

func argumentError(message string) int {
	_, _ = fmt.Fprintln(os.Stderr, message)
	return 2
}
