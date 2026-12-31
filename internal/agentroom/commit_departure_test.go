package agentroom

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alswl/excalidraw-room-go/pkg/config"
	"github.com/alswl/excalidraw-room-go/pkg/server"
)

func TestNativeCommitCountsOnlyQueuedUpdate(t *testing.T) {
	t.Run("before emit", func(t *testing.T) { testNativeCommitCountsOnlyQueuedUpdate(t, false) })
	t.Run("inside emit", func(t *testing.T) { testNativeCommitCountsOnlyQueuedUpdate(t, true) })
}

func testNativeCommitCountsOnlyQueuedUpdate(t *testing.T, closeOnEmit bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	relay := server.New(config.Config{CORSOrigin: "*", StaticDir: "../../public"})
	web := httptest.NewServer(relay.Handler)
	t.Cleanup(func() { _ = relay.Close(); web.Close() })
	invite, err := ParseInvite(NewInvite())
	if err != nil {
		t.Fatal(err)
	}
	shape := newDrawingElement("shape", "rectangle")
	setBounds(shape, 10, 20, 100, 70)
	shape.set("index", "a0")
	shape.set("version", 1)
	shape.set("versionNonce", 2)
	a, err := StartSession(ctx, web.URL, invite, true, []Element{shape})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	wait := func(s *Session, members int) Snapshot {
		t.Helper()
		for {
			snapshot, err := s.Snapshot(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if snapshot.State == "ready" && len(snapshot.Members) == members {
				return snapshot
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	wait(a, 1)
	b, err := StartSession(ctx, web.URL, invite, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	before := wait(a, 2)
	wait(b, 2)
	p, err := a.Preview(ctx, Draft{Operation: "disconnect-before-emit", Depends: before.Tokens(), Edits: []Edit{
		{ID: "shape", Set: Element{"x": json.RawMessage("30")}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	var connection *legacyConnection
	if err := a.call(ctx, func(r *replica) error {
		connection = r.native
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	interrupted := false
	if closeOnEmit {
		connection.socket.Load().OnAnyOutgoing(func(...any) {
			interrupted = true
			connection.close()
		})
	}
	var reserved Outcome
	result, err := a.Commit(ctx, p, func(outcome Outcome) error {
		reserved = outcome
		if !closeOnEmit {
			connection.close()
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	local, err := a.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("emit started=%t reserved=%d returned=%d session=%d code=%s", interrupted, reserved.Frames, result.Frames, local.WriteFrames, result.Code)
	if interrupted != closeOnEmit || reserved.Frames != 0 || result.Frames != 0 || local.WriteFrames != 0 || result.Code != "UNCONFIRMED" ||
		local.Tokens()["shape"] != before.Tokens()["shape"] {
		t.Fatal("write count advanced without a queued scene update")
	}
}
