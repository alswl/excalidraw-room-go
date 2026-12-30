package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/alswl/excalidraw-room-go/pkg/config"
	"github.com/alswl/excalidraw-room-go/pkg/server"
)

func TestStrictWatchSignalsCLI(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	bin := filepath.Join(dir, "excalidraw-cli")
	buildTestCLI(t, ctx, bin)
	if out, err := exec.CommandContext(ctx, bin, "version").Output(); err != nil {
		t.Fatal(err)
	} else {
		t.Logf("version exit=0\n%s", out)
	}
	token := strings.Repeat("T", 43)
	tokenPath := filepath.Join(dir, "operator")
	if err := os.WriteFile(tokenPath, []byte(token), 0600); err != nil {
		t.Fatal(err)
	}
	app := server.New(config.Config{AgentRoomCreateToken: token, StaticDir: dir})
	defer func() { _ = app.Close() }()
	for _, tc := range []struct {
		name, group, command, phase string
		signal                      os.Signal
	}{
		{"pipe_SIGINT", "room", "watch", "pipe", os.Interrupt},
		{"pipe_SIGTERM", "session", "serve", "pipe", syscall.SIGTERM},
		{"initial_SIGINT", "room", "watch", "initial", os.Interrupt},
		{"poll_SIGTERM", "room", "watch", "poll", syscall.SIGTERM},
		{"reconnect_read_SIGINT", "session", "serve", "reconnect_read", os.Interrupt},
		{"reconnect_join_SIGTERM", "session", "serve", "reconnect_join", syscall.SIGTERM},
	} {
		t.Run(tc.name, func(t *testing.T) {
			held, requestDone, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
			watching, disconnected := make(chan struct{}), make(chan struct{})
			svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				select {
				case <-watching:
				default:
					app.Handler.ServeHTTP(w, r)
					return
				}
				poll := strings.HasSuffix(r.URL.Path, "/events")
				read := r.Method == http.MethodGet && !poll
				if strings.HasPrefix(tc.phase, "reconnect_") && poll {
					close(disconnected)
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				reconnecting := false
				select {
				case <-disconnected:
					reconnecting = true
				default:
				}
				if (tc.phase == "initial" && read) || (tc.phase == "poll" && poll) ||
					(reconnecting && tc.phase == "reconnect_read" && read) ||
					(reconnecting && tc.phase == "reconnect_join" && r.Method == http.MethodPost) {
					close(held)
					select {
					case <-r.Context().Done():
						close(requestDone)
					case <-release:
					}
					return
				}
				app.Handler.ServeHTTP(w, r)
				if tc.phase == "pipe" && r.Method == http.MethodPost {
					close(held)
				}
			}))
			defer svc.Close()
			defer close(release)
			invite, session := filepath.Join(dir, tc.name+".invite"), filepath.Join(dir, tc.name+".session")
			run := func(args ...string) {
				t.Helper()
				args = append(args, "--server", svc.URL)
				out, err := exec.CommandContext(ctx, bin, args...).Output()
				t.Logf("%v: %v\n%s", args, err, out)
				if err != nil {
					t.Fatal(err)
				}
			}
			run("room", "create", "--create-token-file", tokenPath, "--invite-out", invite)
			run("room", "join", "--invite-file", invite, "--session-out", session)
			close(watching)

			args := []string{tc.group, tc.command, "--server", svc.URL, "--invite-file", invite, "--session-file", session}
			cmd := exec.CommandContext(ctx, bin, args...)
			if tc.phase == "pipe" {
				cancelWatchWithFullPipe(t, cmd, held, tc.signal)
				return
			}
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Logf("excalidraw-cli %v", args)
			result := make(chan error, 1)
			go func() { result <- cmd.Wait() }()
			select {
			case <-held:
			case <-time.After(4 * time.Second):
				_ = cmd.Process.Kill()
				t.Fatalf("watch did not reach %s HTTP request: %v", tc.phase, <-result)
			}
			if err := cmd.Process.Signal(tc.signal); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-result:
				t.Logf("signal=%v exit=%d\n%s%s", tc.signal, cmd.ProcessState.ExitCode(), &stdout, &stderr)
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(2 * time.Second):
				_ = cmd.Process.Kill()
				<-result
				t.Fatalf("signal=%v did not cancel held %s HTTP request; killed process (exit=%d)\n%s%s",
					tc.signal, tc.phase, cmd.ProcessState.ExitCode(), &stdout, &stderr)
			}
			select {
			case <-requestDone:
			case <-time.After(time.Second):
				t.Fatal("HTTP server did not observe cancellation")
			}
			lines := bytes.Split(bytes.TrimSpace(stdout.Bytes()), []byte("\n"))
			var stopped struct {
				Code, State string
				Protocol    int
			}
			if err := json.Unmarshal(lines[len(lines)-1], &stopped); err != nil ||
				stopped.Code != "OK" || stopped.State != "watch_stopped" || stopped.Protocol != 1 {
				t.Fatal("missing normal terminal JSON")
			}
		})
	}
}

// Keep the read end open without consuming anything. Fill the pipe before
// starting the CLI so its first record or shutdown record cannot fit.
func cancelWatchWithFullPipe(t *testing.T, cmd *exec.Cmd, ready <-chan struct{}, sig os.Signal) {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = reader.Close()
		_ = writer.Close()
	}()
	if err := writer.SetWriteDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if n, err := writer.Write(make([]byte, 1<<20)); n == 0 || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("fill stdout pipe: wrote %d bytes: %v", n, err)
	}
	if err := writer.SetWriteDeadline(time.Time{}); err != nil {
		t.Fatal(err)
	}
	cmd.Stdout = writer
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("watch exited before reaching the fixture: %v", err)
	case <-time.After(4 * time.Second):
		_ = cmd.Process.Kill()
		<-done
		t.Fatal("watch did not reach the fixture")
	}
	t.Logf("%v; stdout pipe full; signal=%v", cmd.Args, sig)
	if err := cmd.Process.Signal(sig); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		t.Logf("exit=%d", cmd.ProcessState.ExitCode())
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		_ = cmd.Process.Kill()
		<-done
		t.Fatalf("watch blocked on stdout after signal; killed (exit=%d)", cmd.ProcessState.ExitCode())
	}
}
