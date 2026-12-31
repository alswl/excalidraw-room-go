package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestRootCommand(t *testing.T) {
	for _, tc := range []struct {
		name     string
		args     []string
		out, err string
		exit     int
	}{
		{"root help", nil, "Collaborate in a native Excalidraw room", "", 0},
		{"command example", []string{"export", "--help"}, "excalidraw-cli export --input", "", 0},
		{"version", []string{"version"}, "excalidraw-cli ", "", 0},
		{"unknown flag", []string{"status", "--after", "0"}, "", "unknown flag", 2},
		{"unknown command", []string{"not-a-command"}, "", "unknown command", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := newRoot()
			var out, err bytes.Buffer
			root.SetArgs(tc.args)
			root.SetOut(&out)
			root.SetErr(&err)
			code := executeCommand(context.Background(), root)
			if code != tc.exit || !matchesOutput(out.String(), tc.out) || !matchesOutput(err.String(), tc.err) {
				t.Fatalf("exit %d stdout %q stderr %q", code, out.String(), err.String())
			}
		})
	}
}

func matchesOutput(output, want string) bool {
	if want == "" {
		return output == ""
	}
	return strings.Contains(output, want)
}
