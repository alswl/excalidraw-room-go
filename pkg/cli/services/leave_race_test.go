package services

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
	"github.com/alswl/excalidraw-room-go/pkg/cli/common"
	"github.com/alswl/excalidraw-room-go/pkg/cli/dal"
	"github.com/alswl/excalidraw-room-go/pkg/config"
	"github.com/alswl/excalidraw-room-go/pkg/server"
)

func TestNativeLeavePendingDisconnect(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires Unix domain sockets")
	}
	dir, err := os.MkdirTemp("/tmp", "n396-leave-race-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	binary := filepath.Join(dir, "cli")
	build := exec.CommandContext(ctx, "go", "build", "-o", binary, "./cmd/excalidraw-cli")
	build.Dir = "../../.."
	if log, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build CLI: %v %s", err, log)
	}
	relay := server.New(config.Config{CORSOrigin: "*", StaticDir: "../../../public"})
	web := httptest.NewServer(relay.Handler)
	t.Cleanup(func() { _ = relay.Close(); web.Close() })

	raw, err := os.ReadFile("../../../cmd/excalidraw-cli/testdata/native-loop.excalidraw")
	if err != nil {
		t.Fatal(err)
	}
	seed := decode[agentroom.SeedDrawing](t, raw)
	invite, err := agentroom.ParseInvite(agentroom.NewInvite())
	if err != nil {
		t.Fatal(err)
	}
	a := startLeaveRaceService(t, ctx, web.URL, dir, "a", invite, true, seed.Elements[:1])
	waitLeaveRaceView(t, ctx, a.session, 1, nil)
	b := startLeaveRaceService(t, ctx, web.URL, dir, "b", invite, false, nil)
	waitLeaveRaceView(t, ctx, b.session, 2, nil)
	from := waitLeaveRaceView(t, ctx, a.session, 2, nil)
	plan, err := a.session.Preview(ctx, agentroom.Draft{Operation: "whole-update", Depends: from.Tokens(), Edits: []agentroom.Edit{
		{ID: "original-text", Set: agentroom.Element{"text": json.RawMessage(`"Fresh full update"`)}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	sent, err := a.session.Commit(ctx, plan, func(agentroom.Outcome) error { return nil })
	if err != nil || sent.Frames != 1 {
		t.Fatalf("commit did not send a full native UPDATE: %+v, %v", sent, err)
	}
	fresh := waitLeaveRaceView(t, ctx, a.session, 2, nil)
	waitLeaveRaceView(t, ctx, b.session, 2, fresh.Tokens())

	cli := func(name string, want int, input any) common.Response {
		t.Helper()
		body, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		command := exec.CommandContext(ctx, binary, name, "--socket", a.socket)
		command.Stdin = bytes.NewReader(body)
		out, err := command.Output()
		var exit *exec.ExitError
		if err != nil && !errors.As(err, &exit) {
			t.Fatal(err)
		}
		code := 0
		if exit != nil {
			code = exit.ExitCode()
		}
		if code != want {
			t.Fatalf("%s exit %d want %d: %s", name, code, want, out)
		}
		return decode[common.Response](t, out)
	}
	cli("preview", 0, agentroom.Draft{Operation: "queued-after-leave", Depends: fresh.Tokens(), Edits: []agentroom.Edit{
		{ID: "original-text", Set: agentroom.Element{"text": json.RawMessage(`"Must not be sent"`)}},
	}})

	leave := func(path string) string {
		t.Helper()
		raw, err := dal.ExchangeLocal(ctx, path, common.Request{Command: "leave"})
		if err != nil {
			t.Fatal(err)
		}
		return decode[common.Response](t, raw).Code
	}
	if code := leave(a.socket); code != "OK" {
		t.Fatalf("first ordinary leave exit %d: %s", common.ExitCode(code), code)
	}
	// Hold the departing service open after replying, before its native
	// disconnect. The remaining peer still sees both live connections.
	if result := cli("commit", 1, map[string]string{"operation_id": "queued-after-leave"}); result.Code != "LEAVE_IN_PROGRESS" {
		t.Fatalf("queued commit returned %s", result.Code)
	}
	after := waitLeaveRaceView(t, ctx, a.session, 2, fresh.Tokens())
	if after.WriteFrames != fresh.WriteFrames {
		t.Fatal("queued commit sent another frame")
	}
	waitLeaveRaceView(t, ctx, b.session, 2, fresh.Tokens())
	code := leave(b.socket)
	t.Logf("first ordinary leave exit 0; concurrent leave while first remains connected exit %d: %s", common.ExitCode(code), code)
	if code != "LAST_COMPLETE_COPY" {
		t.Fatal("both complete copies were allowed to depart")
	}
}

func startLeaveRaceService(t *testing.T, ctx context.Context, relay, dir, name string, invite agentroom.Invite, create bool, seed []agentroom.Element) *service {
	t.Helper()
	session, err := agentroom.StartSession(ctx, relay, invite, create, seed)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.Close)
	path := filepath.Join(dir, name+".sock")
	socket, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = socket.Close() })
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	journal := path + ".operations"
	if err := os.Mkdir(journal, 0700); err != nil {
		t.Fatal(err)
	}
	service := &service{session: session, socket: path, journal: journal, plans: make(map[string]agentroom.Plan)}
	go func() {
		for {
			conn, err := socket.AcceptUnix()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				_ = conn.SetDeadline(time.Now().Add(time.Second))
				var req common.Request
				if common.ReadJSON(conn, &req) == nil {
					common.WriteResponse(conn, service.handle(ctx, req))
				}
			}()
		}
	}()
	return service
}

func waitLeaveRaceView(t *testing.T, ctx context.Context, session *agentroom.Session, members int, tokens map[string]string) agentroom.Snapshot {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		view, err := session.Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if view.State == "ready" && len(view.Members) == members && (tokens == nil || view.Tokens()["original-text"] == tokens["original-text"]) {
			return view
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("complete scene or expected roster not observed")
	return agentroom.Snapshot{}
}
