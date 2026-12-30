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

const helpExamples = `excalidraw-cli version
excalidraw-cli room create --server "$relay" --create-token-file "$operator_file" --invite-out ./room.invite
excalidraw-cli room join --server "$relay" --invite-file ./room.invite --session-out ./room.session
excalidraw-cli room status --server "$relay" --invite-file ./room.invite
excalidraw-cli room members --server "$relay" --invite-file ./room.invite
excalidraw-cli room reconnect --server "$relay" --invite-file ./room.invite --session-file ./room.session
excalidraw-cli room leave --server "$relay" --invite-file ./room.invite --session-file ./room.session
excalidraw-cli room watch --server "$relay" --invite-file ./room.invite --session-file ./room.session --count 3
excalidraw-cli session serve --server "$relay" --invite-file ./room.invite --session-file ./room.session
excalidraw-cli scene list --server "$relay" --invite-file ./room.invite
excalidraw-cli scene get --server "$relay" --invite-file ./room.invite --id "$element_id"
excalidraw-cli scene query --server "$relay" --invite-file ./room.invite --region 0,0,300,200
excalidraw-cli scene apply --server "$relay" --invite-file ./room.invite --input ./batch.json --dry-run
excalidraw-cli scene undo --server "$relay" --invite-file ./room.invite --history ./room.history --id "$request_id" --confirm room
excalidraw-cli scene import --server "$relay" --invite-file ./room.invite --input ./drawing.excalidraw --id merge-one --dry-run
excalidraw-cli scene export --server "$relay" --invite-file ./room.invite --output ./archive.excalidraw
excalidraw-cli asset add --server "$relay" --invite-file ./room.invite --id stage-image --input ./image.png --dry-run
excalidraw-cli asset get --server "$relay" --invite-file ./room.invite --id "$file_id" --output ./original.png
excalidraw-cli request status --server "$relay" --invite-file ./room.invite --id "$request_id"`

func helpResponse(topic string) response {
	var out strings.Builder
	out.WriteString("Excalidraw CLI reads and edits collaborative drawing rooms.\n\nUsage:\n")
	for line := range strings.SplitSeq(usage, "\n") {
		if usageMatches(line, topic) {
			out.WriteString("  " + line + "\n")
		}
	}
	out.WriteString("\nExamples:\n")
	if topic == "" {
		out.WriteString("  excalidraw-cli version\n  excalidraw-cli scene apply --help\n")
	} else {
		for line := range strings.SplitSeq(helpExamples, "\n") {
			if usageMatches(line, topic) {
				out.WriteString("  " + line + "\n")
			}
		}
	}
	return response{"usage": out.String()}
}

type argumentError struct {
	topic   string
	message string
	cause   error
}

func (e *argumentError) Error() string {
	help := "excalidraw-cli --help"
	if e.topic != "" {
		help = "excalidraw-cli " + e.topic + " --help"
	}
	return e.message + " Run '" + help + "' for usage."
}

func (e *argumentError) Unwrap() error { return e.cause }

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
