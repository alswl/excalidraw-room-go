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
	"syscall"
	"testing"
	"time"
)

func TestNativeExportCancelsWithBlockedStdout(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	binary := buildNativeTestCLI(t, ctx, t.TempDir())
	source := filepath.Join(t.TempDir(), "large.excalidraw")
	drawing := `{"elements":[],"padding":"` + strings.Repeat("x", 2<<20) + `"}`
	if err := os.WriteFile(source, []byte(drawing), 0600); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name         string
		signal       os.Signal
		stderrInPipe bool
		online       bool
	}{
		{"Ctrl-C", os.Interrupt, false, false},
		{"SIGTERM", syscall.SIGTERM, false, false},
		{"SIGTERM with merged stderr", syscall.SIGTERM, true, false},
		{"online SIGTERM", syscall.SIGTERM, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader, writer, size := fullStdoutPipe(t)
			defer func() { _ = reader.Close() }()
			defer func() { _ = writer.Close() }()
			args := []string{"export", "--config=", "--output", "-"}
			if tc.online {
				args = append(args, "--socket", serveExportFixture(t, json.RawMessage(drawing)))
			} else {
				args = append(args, "--input", source)
			}
			cmd := exec.CommandContext(ctx, binary, args...)
			cmd.Stdout = writer
			var stderr bytes.Buffer
			if tc.stderrInPipe {
				cmd.Stderr = writer
			} else {
				cmd.Stderr = &stderr
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			_ = writer.Close()
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			select {
			case err := <-done:
				t.Fatalf("export exited before the signal: %v", err)
			case <-time.After(150 * time.Millisecond):
			}
			if err := cmd.Process.Signal(tc.signal); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				var exit *exec.ExitError
				t.Logf("unread pipe with %d buffered bytes, signal=%s exit=%v stderr=%q", size, tc.signal, err, stderr.String())
				if !errors.As(err, &exit) || exit.ExitCode() != 1 ||
					(!tc.stderrInPipe && !strings.Contains(stderr.String(), "Drawing export was cancelled.")) {
					t.Fatalf("unexpected result on cancellation: %v stderr=%q", err, stderr.String())
				}
			case <-time.After(time.Second):
				_ = cmd.Process.Kill()
				err := <-done
				t.Fatalf("signal %s left the export blocked on its unread pipe; forced exit: %v", tc.signal, err)
			}
		})
	}
}

func fullStdoutPipe(t *testing.T) (reader, writer *os.File, size int) {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = reader.Close()
		_ = writer.Close()
	})
	fd := int(writer.Fd())
	if err := syscall.SetNonblock(fd, true); err != nil {
		t.Fatal(err)
	}
	padding := make([]byte, 4096)
	for {
		n, err := syscall.Write(fd, padding)
		if errors.Is(err, syscall.EAGAIN) {
			break
		}
		if err != nil || n <= 0 {
			t.Fatalf("filling stdout pipe: wrote %d bytes: %v", n, err)
		}
		size += n
	}
	if size == 0 {
		t.Fatal("stdout pipe had no capacity")
	}
	if err := syscall.SetNonblock(fd, false); err != nil {
		t.Fatal(err)
	}
	return reader, writer, size
}
