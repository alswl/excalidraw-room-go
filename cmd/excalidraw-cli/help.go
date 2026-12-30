package main

import "strings"

func helpFlag(value string) bool {
	return value == "-h" || value == "--help"
}

func usageMatches(line, topic string) bool {
	if topic == "" {
		return true
	}
	words := strings.Fields(topic)
	fields := strings.Fields(line)
	if len(words) > 2 || len(fields) <= len(words) || fields[1] != words[0] {
		return false
	}
	return len(words) == 1 || fields[2] == words[1]
}

func knownHelpTopic(topic string) bool {
	if strings.Join(strings.Fields(topic), " ") != topic {
		return false
	}
	for line := range strings.SplitSeq(usage, "\n") {
		if usageMatches(line, topic) {
			return true
		}
	}
	return false
}

func helpResponse(topic string) response {
	var out strings.Builder
	out.WriteString("Excalidraw CLI reads and edits collaborative drawing rooms.\n\nUsage:\n")
	for line := range strings.SplitSeq(usage, "\n") {
		if usageMatches(line, topic) {
			out.WriteString("  " + line + "\n")
		}
	}
	out.WriteString("\nExamples:\n  excalidraw-cli version\n  excalidraw-cli scene apply --help\n")
	return response{"usage": out.String()}
}

type argumentError struct {
	topic   string
	message string
}

func (e *argumentError) Error() string {
	help := "excalidraw-cli --help"
	if e.topic != "" {
		help = "excalidraw-cli " + e.topic + " --help"
	}
	return e.message + " Run '" + help + "' for usage."
}

func (e *argumentError) Unwrap() error { return invalidInput }

func argumentDiagnostic(parseErr error) string {
	if parseErr == nil {
		return "Check required options, option combinations, and command arguments."
	}
	// The flag package includes raw arguments in its errors. Use the category
	// only, even when an unrecognized flag name might contain a secret.
	message := parseErr.Error()
	switch {
	case strings.HasPrefix(message, "flag provided but not defined:"):
		return "Unrecognized option."
	case strings.HasPrefix(message, "flag needs an argument:"):
		return "An option requires a value."
	default:
		return "Invalid option or option value."
	}
}
