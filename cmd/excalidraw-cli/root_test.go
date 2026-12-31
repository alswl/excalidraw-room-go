package main

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alswl/excalidraw-room-go/pkg/cli/common"
)

func TestRootCommand(t *testing.T) {
	socketDir := t.TempDir()
	if err := os.Chmod(socketDir, 0700); err != nil {
		t.Fatal(err)
	}
	missingSocket := filepath.Join(socketDir, "unused.sock")
	for _, tc := range []struct {
		name     string
		args     []string
		out, err string
		exit     int
	}{
		{"root help", nil, "Collaborate in a native Excalidraw room", "", 0},
		{"command example", []string{"export", "--help"}, "excalidraw-cli export --input", "", 0},
		{"stdout example", []string{"export", "--help"}, "--output - <", "", 0},
		{"version", []string{"version"}, "excalidraw-cli ", "", 0},
		{"unknown flag", []string{"status", "--after", "0"}, "", "unknown flag", 2},
		{"output is export only", []string{"storage-snapshot", "--output", "-"}, "", "unknown flag", 2},
		{"serve missing socket", []string{"serve", "--relay", "http://127.0.0.1:1", "--invite", "unused.invite"}, "", "--socket", 2},
		{"serve missing relay", []string{"serve", "--socket", "unused.sock", "--invite", "unused.invite"}, "", "--relay", 2},
		{"serve missing join invite", []string{"serve", "--socket", "unused.sock", "--relay", "http://127.0.0.1:1"}, "", "--invite", 2},
		{"serve missing create invite", []string{"serve", "--create", "--socket", "unused.sock", "--relay", "http://127.0.0.1:1"}, "", "--invite-out", 2},
		{"storage missing invite", []string{"storage-snapshot", "--storage-url", "http://127.0.0.1:1"}, "", "--invite", 2},
		{"storage missing URL", []string{"storage-snapshot", "--invite", "unused.invite"}, "", "--storage-url", 2},
		{"serve socket directory I/O", []string{"serve", "--socket", "missing-dir/unused.sock", "--relay", "http://127.0.0.1:1", "--invite", "unused.invite"}, "", "private", 1},
		{"storage invitation I/O", []string{"storage-snapshot", "--storage-url", "http://127.0.0.1:1", "--invite", "unused.invite"}, "", "owner-only", 1},
		{"local export missing output", []string{"export", "--input", "-"}, "", "--output", 2},
		{"local export invalid format", []string{"export", "--input", "-", "--output", "-", "--format", "pdf"}, "", "--format", 2},
		{"online rendered export missing output", []string{"export", "--socket", missingSocket, "--format", "png"}, "", "--output", 2},
		{"online dry run missing output", []string{"export", "--socket", missingSocket, "--dry-run"}, "", "--output", 2},
		{"online export invalid format without output", []string{"export", "--socket", missingSocket, "--format", "pdf"}, "", "--format", 2},
		{"online export invalid format with output", []string{"export", "--socket", missingSocket, "--output", "-", "--format", "pdf"}, "", "--format", 2},
		{"online plain scene remains valid", []string{"export", "--socket", missingSocket}, "", "session socket is unavailable", 1},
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

func TestStatusFromConfigPreservesWireEnvelope(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "n396-cli-config-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	socket := filepath.Join(dir, "status.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	if err := os.Chmod(socket, 0600); err != nil {
		t.Fatal(err)
	}
	const wire = `{"code":"OK","data":{"state":"ready"}}`
	requests := make(chan common.Request, 1)
	go func() {
		conn, err := listener.AcceptUnix()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		var req common.Request
		if common.ReadJSON(conn, &req) == nil {
			requests <- req
			_, _ = conn.Write([]byte(wire))
		}
	}()
	config := filepath.Join(dir, "defaults.yaml")
	if err := os.WriteFile(config, []byte("socket: "+socket+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("EXCALIDRAW_CLI_SOCKET", "")
	if err := os.Unsetenv("EXCALIDRAW_CLI_SOCKET"); err != nil {
		t.Fatal(err)
	}
	root := newRoot()
	root.SetArgs([]string{"status", "--config", config, "--json"})
	var out, stderr bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&stderr)
	if code := executeCommand(context.Background(), root); code != 0 || out.String() != wire+"\n" || stderr.Len() != 0 {
		t.Fatalf("exit %d stdout %q stderr %q", code, out.String(), stderr.String())
	}
	if req := <-requests; req.Command != "status" || req.Selection != (common.SelectionFlags{}) {
		t.Fatalf("unexpected local request: %+v", req)
	}
}

func matchesOutput(output, want string) bool {
	if want == "" {
		return output == ""
	}
	return strings.Contains(output, want)
}

func TestExportOutputModes(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("EXCALIDRAW_CLI_CONFIG", "")
	drawing := `{"type":"excalidraw","elements":[]}`
	for _, tc := range []struct {
		name, want string
		args       []string
	}{
		{"pipeline JSON", `"preview":true`, []string{"--dry-run"}},
		{"explicit JSON", `"preview":true`, []string{"--json", "--preview"}},
		{"plain", "OK\n", []string{"--plain", "--preview"}},
		{"streamed drawing", drawing, []string{"--stdout"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := newRoot()
			outFile := filepath.Join(t.TempDir(), "output.excalidraw")
			args := append([]string{"export", "--input", "-"}, tc.args...)
			if tc.name != "streamed drawing" {
				args = append(args, "--output", outFile)
			}
			root.SetArgs(args)
			root.SetIn(strings.NewReader(drawing))
			var out, err bytes.Buffer
			root.SetOut(&out)
			root.SetErr(&err)
			if code := executeCommand(context.Background(), root); code != 0 || !strings.Contains(out.String(), tc.want) || err.Len() != 0 {
				t.Fatalf("exit %d stdout %q stderr %q", code, out.String(), err.String())
			}
			if tc.name == "streamed drawing" && out.String() != drawing {
				t.Fatalf("unexpected bytes on stdout: %q", out.String())
			}
			if _, err := os.Stat(outFile); !os.IsNotExist(err) {
				t.Fatalf("dry run created %s: %v", outFile, err)
			}
		})
	}
}
