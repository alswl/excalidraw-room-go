package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCLIHelpAndDiagnostics(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	dir := t.TempDir()
	bin := filepath.Join(dir, "excalidraw-cli")
	buildTestCLI(t, ctx, bin)
	batch := filepath.Join(dir, "batch.json")
	if err := os.WriteFile(batch, []byte(`{"protocol":1,"id":"dry-run","ops":[{"op":"rectangle","id":"node","x":0,"y":0,"width":20,"height":20}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	attemptDir := filepath.Join(dir, "attempts")
	if err := os.Mkdir(attemptDir, 0700); err != nil {
		t.Fatal(err)
	}
	const private = "private-argument-fixture"
	for _, tc := range []struct {
		name           string
		args           []string
		exit           int
		stdout, stderr string
	}{
		{"default", nil, 0, "Usage:", ""},
		{"root", []string{"-h"}, 0, "Excalidraw CLI", ""},
		{"group", []string{"scene", "--help"}, 0, "excalidraw-cli scene apply", ""},
		{"leaf", []string{"scene", "apply", "--help"}, 0, "excalidraw-cli scene apply --server", ""},
		{"stored_asset_help", []string{"asset", "get", "--help"}, 0, "--output PATH [--timeout DURATION]", ""},
		{"import_help", []string{"scene", "import", "--help"}, 0, "--confirm room", ""},
		{"group_example", []string{"scene", "--help"}, 0, "Examples:\n  excalidraw-cli scene list ", ""},
		{"leaf_example", []string{"scene", "apply", "--help"}, 0, "Examples:\n  excalidraw-cli scene apply --server ", ""},
		{"asset_example", []string{"asset", "get", "--help"}, 0, "Examples:\n  excalidraw-cli asset get --server ", ""},
		{"bad_storage_source", []string{"scene", "list", "--legacy", "--source", "storage", "--storage-origin", "https://" + private + "@localhost", "--invite-file", private}, 2, "", "Invalid --storage-origin"},
		{"bad_storage_peer", []string{"scene", "apply", "--legacy", "--server", "http://127.0.0.1:3002", "--dry-run", "--input", batch, "--storage-origin", "https://localhost/" + private}, 2, "", "Invalid --storage-origin"},
		{"bad_storage_upload", []string{"asset", "add", "--legacy", "--server", "http://127.0.0.1:3002", "--confirm", "storage", "--id", "request", "--attempt-dir", attemptDir, "--input", batch, "--storage-origin", "http://" + private + ".invalid"}, 2, "", "Invalid --storage-origin"},
		{"missing_server", []string{"scene", "list", "--invite-file", private}, 2, "", "--server is required"},
		{"invalid_server", []string{"scene", "list", "--server", "https://" + private + "@localhost", "--invite-file", private}, 2, "", "Invalid --server"},
		{"help_alias", []string{"help", "room", "watch"}, 0, "excalidraw-cli room watch", ""},
		{"unknown_option", []string{"scene", "apply", "--" + private + "=" + private}, 2, "", "Unrecognized option."},
		{"missing_value", []string{"scene", "apply", "--invite-file"}, 2, "", "An option requires a value."},
		{"invalid_value", []string{"room", "watch", "--count", private}, 2, "", "Invalid option or option value."},
		{"missing_required", []string{"scene", "apply", "--server", "http://127.0.0.1:3002", "--invite-file", private}, 2, "", "Check required options"},
		{"help_as_value", []string{"scene", "apply", "--server", "http://127.0.0.1:3002", "--invite-file", "--help"}, 2, "", "Check required options"},
		{"unknown_command", []string{private, "apply", "--help"}, 2, "", "excalidraw-cli --help"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stderr bytes.Buffer
			cmd := exec.CommandContext(ctx, bin, tc.args...)
			cmd.Stderr = &stderr
			stdout, err := cmd.Output()
			exit := 0
			if err != nil {
				var process *exec.ExitError
				if !errors.As(err, &process) {
					t.Fatal(err)
				}
				exit = process.ExitCode()
			}
			if bytes.Contains(stdout, []byte(private)) || strings.Contains(stderr.String(), private) {
				t.Fatal("CLI leaked a private argument")
			}
			t.Logf("exit=%d\nstdout: %s\nstderr: %s", exit, stdout, &stderr)
			if exit != tc.exit || (tc.stderr == "" && stderr.Len() != 0) ||
				(tc.stderr != "" && !strings.Contains(stderr.String(), tc.stderr)) {
				t.Fatal("unexpected exit or diagnostic")
			}
			if tc.exit == 0 {
				if !bytes.Contains(stdout, []byte(tc.stdout)) {
					t.Fatal("missing help")
				}
			} else {
				var result struct {
					Code     string `json:"code"`
					Protocol int    `json:"protocol"`
				}
				if err := json.Unmarshal(stdout, &result); err != nil || result.Code != "INVALID_INPUT" || result.Protocol != 1 {
					t.Fatal("failure stdout must remain JSON")
				}
			}
		})
	}
}
