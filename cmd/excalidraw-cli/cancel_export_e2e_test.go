package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/alswl/excalidraw-room-go/pkg/cli/common"
)

func TestNativeExportRenderingCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	binary := buildNativeTestCLI(t, ctx, t.TempDir())
	png := json.RawMessage(`{"type":"excalidraw","elements":[{"type":"rectangle","x":10,"y":20,"width":1940,"height":1940,"backgroundColor":"#f2e65a","strokeColor":"#182235","strokeWidth":2}]}`)
	rows := make([]string, 40)
	for i := range rows {
		rows[i] = strings.Repeat("L", 60)
	}
	svg, err := json.Marshal(map[string]any{"elements": []any{
		map[string]any{"type": "text", "x": 10, "y": 20, "width": 370, "height": 500, "fontSize": 10, "text": strings.Join(rows, "\n")},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, format string
		doc          json.RawMessage
		signal       os.Signal
		online       bool
	}{
		{"local PNG Ctrl-C", "png", png, os.Interrupt, false},
		{"local SVG SIGTERM", "svg", svg, syscall.SIGTERM, false},
		{"online PNG SIGTERM", "png", png, syscall.SIGTERM, true},
		{"online SVG Ctrl-C", "svg", svg, os.Interrupt, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			args := []string{"export", "--config=", "--verbose", "--format", tc.format, "--output", filepath.Join(dir, "export."+tc.format)}
			if tc.online {
				args = append(args, "--socket", serveExportFixture(t, tc.doc))
			} else {
				args = append(args, "--input", "-")
			}
			cmd := exec.CommandContext(ctx, binary, args...)
			cmd.Stdin = bytes.NewReader(tc.doc)
			var stdout bytes.Buffer
			cmd.Stdout = &stdout
			diagnostics, err := cmd.StderrPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			var stderr strings.Builder
			var sent bool
			var signalErr error
			scan := bufio.NewScanner(diagnostics)
			for scan.Scan() {
				line := scan.Text()
				stderr.WriteString(line + "\n")
				if !sent && strings.Contains(line, "Rendering the drawing.") {
					sent = true
					signalErr = cmd.Process.Signal(tc.signal)
				}
			}
			err = cmd.Wait()
			var exit *exec.ExitError
			entries, dirErr := os.ReadDir(dir)
			t.Logf("signal=%s sent_at_render=%t exit=%v stdout=%d bytes files=%v stderr=%s",
				tc.signal, sent, err, stdout.Len(), entries, stderr.String())
			if !sent || signalErr != nil || !errors.As(err, &exit) || exit.ExitCode() != 1 ||
				dirErr != nil || len(entries) != 0 || stdout.Len() != 0 ||
				!strings.Contains(stderr.String(), "Drawing export was cancelled.") {
				t.Fatalf("cancelled render was not discarded: signal error=%v wait=%v directory error=%v", signalErr, err, dirErr)
			}
		})
	}
}

func serveExportFixture(t *testing.T, drawing json.RawMessage) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "n396-export-cancel-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "export.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	if err := os.Chmod(socket, 0600); err != nil {
		t.Fatal(err)
	}
	go func() {
		conn, err := listener.AcceptUnix()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		var req common.Request
		if common.ReadJSON(conn, &req) == nil && req.Command == "export" {
			common.WriteResponse(conn, common.Response{Code: "OK", Data: drawing})
		}
	}()
	return socket
}
