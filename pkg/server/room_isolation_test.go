package server

import (
	"errors"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
	"github.com/alswl/excalidraw-room-go/pkg/config"
	client "github.com/zishang520/socket.io-client-go/socket"
	"github.com/zishang520/socket.io-go-parser/v2/parser"
	socketio "github.com/zishang520/socket.io/v2/socket"
)

func TestStrictRoomRelayIsolation(t *testing.T) {
	token := strings.Repeat("P", 43)
	app := New(config.Config{CORSOrigin: "*", AgentRoomCreateToken: token})
	inviteID := "abcd0123456789abcdef"
	var strictBroadcasts, ordinaryBroadcasts atomic.Int32
	app.io.SetAdapter(relayAudit{room: inviteID, strict: &strictBroadcasts, ordinary: &ordinaryBroadcasts})
	svc := httptest.NewServer(app.Handler)
	t.Cleanup(func() {
		_ = app.Close()
		svc.Close()
	})
	strict, err := agentroom.NewClient(svc.URL)
	if err != nil {
		t.Fatal(err)
	}
	socket := newTestSocket(t, svc.URL, &clientRecorder{})
	t.Cleanup(func() { socket.Disconnect() })
	members := func(id string) int {
		group, _ := app.io.Sockets().Adapter().Rooms().Load(socketio.Room(id))
		if group == nil {
			return 0
		}
		return group.Len()
	}
	create := func(invite agentroom.Invite) error {
		return strict.Create(invite, token, agentroom.EmptyDocument())
	}
	invite := strict.NewInvite()
	invite.Room = inviteID
	if err := create(invite); err != nil {
		t.Fatal(err)
	}
	t.Log("strict creation: OK")
	sendRoomEvent(t, app, socket, "join-room", invite.Room)
	count := members(invite.Room)
	t.Logf("legacy membership after strict creation: %d", count)
	if count != 0 {
		t.Fatalf("legacy join registered %d member in a strict room", count)
	}
	reconnected := newTestSocket(t, svc.URL, &clientRecorder{})
	t.Cleanup(func() { reconnected.Disconnect() })
	sendRoomEvent(t, app, reconnected, "join-room", invite.Room)
	if members(invite.Room) != 0 {
		t.Fatal("legacy reconnect joined a strict room")
	}
	// IDs are exact Socket.IO room names. Case variants are distinct.
	other := strings.ToUpper(invite.Room)
	sendRoomEvent(t, app, socket, "join-room", other)
	if members(other) != 1 {
		t.Fatal("legacy room with a different exact ID was blocked")
	}
	for _, event := range []string{"server-broadcast", "server-volatile-broadcast"} {
		// Use a socket with no room membership for these ordinary event packets.
		before := ordinaryBroadcasts.Load()
		sendRoomEvent(t, app, reconnected, event, invite.Room, []byte{1}, []byte{2})
		sendRoomEvent(t, app, reconnected, event, other, []byte{1}, []byte{2})
		t.Logf("%s: strict adapter broadcasts=%d, ordinary adapter broadcasts=%d", event, strictBroadcasts.Load(), ordinaryBroadcasts.Load()-before)
		if strictBroadcasts.Load() != 0 || ordinaryBroadcasts.Load() != before+1 {
			t.Fatalf("%s did not isolate the strict target and preserve ordinary forwarding", event)
		}
	}
	sendRoomEvent(t, app, reconnected, "user-follow", userFollowPayload{
		UserToFollow: userToFollow{SocketID: invite.Room}, Action: "FOLLOW",
	})
	if members(followRoomPrefix+invite.Room) != 0 {
		t.Fatal("follow accepted a strict room ID as its target")
	}
	checkConflict := func(err error) {
		t.Helper()
		var failure *agentroom.Failure
		if !errors.As(err, &failure) || failure.Code != "CONFLICT" {
			t.Fatalf("strict creation: %v, want CONFLICT", err)
		}
	}
	checkConflict(create(invite))
	if root, _, err := strict.Read(invite); err != nil || root.Revision != 1 {
		t.Fatalf("strict root after legacy events: revision=%d, error=%v", root.Revision, err)
	}

	ordinary := strict.NewInvite()
	sendRoomEvent(t, app, socket, "join-room", ordinary.Room)
	sendRoomEvent(t, app, socket, "join-room", ordinary.Room)
	sendRoomEvent(t, app, reconnected, "join-room", ordinary.Room)
	checkConflict(create(ordinary))
	if members(ordinary.Room) != 2 {
		t.Fatal("strict registration affected the existing legacy members")
	}
	disconnectRoomSocket(t, app, reconnected)
	checkConflict(create(ordinary))
	if members(ordinary.Room) != 1 {
		t.Fatal("a remaining legacy member was removed")
	}
	disconnectRoomSocket(t, app, socket)
	if err := create(ordinary); err != nil {
		t.Fatalf("strict creation after the last legacy disconnect: %v", err)
	}
	t.Log("occupied room rejected strict creation until both legacy sockets disconnected")

	t.Run("pending_first_join", func(t *testing.T) {
		pending := strict.NewInvite()
		socket := newTestSocket(t, svc.URL, &clientRecorder{})
		t.Cleanup(func() { socket.Disconnect() })
		entered, resume := make(chan struct{}), make(chan struct{})
		released := false
		defer func() {
			if !released {
				close(resume)
			}
		}()
		// Pause the adapter between allocating the room and adding its first member.
		if err := app.io.Sockets().Adapter().On("create-room", func(args ...any) {
			if args[0] == socketio.Room(pending.Room) {
				close(entered)
				<-resume
			}
		}); err != nil {
			t.Fatal(err)
		}
		joined := afterRoomEvent(t, app, socket, "join-room")
		if err := socket.Emit("join-room", pending.Room); err != nil {
			t.Fatal(err)
		}
		awaitRoomEvent(t, entered, "pending join")
		if members(pending.Room) != 0 {
			t.Fatal("adapter already added the pending member")
		}
		checkConflict(create(pending))
		close(resume)
		released = true
		awaitRoomEvent(t, joined, "join-room")
		if members(pending.Room) != 1 {
			t.Fatal("pending legacy join did not complete")
		}
		t.Log("strict creation returned CONFLICT while first legacy join was pending")
	})

	t.Run("concurrent_first_use", func(t *testing.T) {
		racer := newTestSocket(t, svc.URL, &clientRecorder{})
		t.Cleanup(func() { racer.Disconnect() })
		for range 12 {
			target := strict.NewInvite()
			start := make(chan struct{})
			created := make(chan error, 1)
			go func() {
				<-start
				created <- create(target)
			}()
			close(start)
			sendRoomEvent(t, app, racer, "join-room", target.Room)
			err := <-created
			count := members(target.Room)
			t.Logf("first use: strict created=%t, legacy members=%d", err == nil, count)
			switch count {
			case 0:
				if err != nil {
					t.Fatalf("neither profile admitted: %v", err)
				}
			case 1:
				var failure *agentroom.Failure
				if !errors.As(err, &failure) || failure.Code != "CONFLICT" {
					t.Fatalf("strict creation: %v, want CONFLICT for admitted legacy room", err)
				}
			default:
				t.Fatalf("unexpected membership count %d", count)
			}
		}
	})

	t.Run("concurrent_registration", func(t *testing.T) {
		target := strict.NewInvite()
		candidate := strict.NewInvite()
		candidate.Room = target.Room
		start := make(chan struct{})
		results := make(chan error, 2)
		for _, request := range []agentroom.Invite{target, candidate} {
			go func() {
				<-start
				results <- create(request)
			}()
		}
		close(start)
		first, second := <-results, <-results
		if first == nil {
			first, second = second, first
		}
		checkConflict(first)
		if second != nil {
			t.Fatalf("no successful strict registration: %v", second)
		}
		t.Log("concurrent strict registration: one created, one CONFLICT")
	})
}

// The real adapter is still used. Count entry into its broadcast path even
// when the protected target has no recipients.
type relayAudit struct {
	socketio.Adapter
	room             string
	strict, ordinary *atomic.Int32
}

func (a relayAudit) New(namespace socketio.Namespace) socketio.Adapter {
	a.Adapter = socketio.NewAdapter(namespace)
	return &a
}

func (a *relayAudit) Broadcast(packet *parser.Packet, opts *socketio.BroadcastOptions) {
	args, _ := packet.Data.([]any)
	if len(args) > 0 && args[0] == "client-broadcast" {
		switch {
		case opts.Rooms.Has(socketio.Room(a.room)):
			a.strict.Add(1)
		case opts.Rooms.Has(socketio.Room(strings.ToUpper(a.room))):
			a.ordinary.Add(1)
		}
	}
	a.Adapter.Broadcast(packet, opts)
}

func afterRoomEvent(t *testing.T, app *Server, socket *client.Socket, event string) <-chan struct{} {
	t.Helper()
	// The appended listener runs after the production handler for this packet.
	peer, ok := app.io.Sockets().Sockets().Load(socketio.SocketId(socket.Id()))
	if !ok {
		t.Fatal("test socket missing on server")
	}
	done := make(chan struct{})
	if err := peer.Once(event, func(...any) { close(done) }); err != nil {
		t.Fatal(err)
	}
	return done
}

func sendRoomEvent(t *testing.T, app *Server, socket *client.Socket, event string, args ...any) {
	t.Helper()
	done := afterRoomEvent(t, app, socket, event)
	if err := socket.Emit(event, args...); err != nil {
		t.Fatal(err)
	}
	awaitRoomEvent(t, done, event)
}

func disconnectRoomSocket(t *testing.T, app *Server, socket *client.Socket) {
	t.Helper()
	done := afterRoomEvent(t, app, socket, "disconnect")
	socket.Disconnect()
	awaitRoomEvent(t, done, "disconnect")
}

func awaitRoomEvent(t *testing.T, done <-chan struct{}, event string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s handler did not finish", event)
	}
}
