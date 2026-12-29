package server

import (
	"encoding/json"
	"io"
	"strings"
	"sync"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
	"github.com/zishang520/engine.io/v2/transports"
	"github.com/zishang520/engine.io/v2/types"
	socketio "github.com/zishang520/socket.io/v2/socket"
)

const followRoomPrefix = "follow@"

// roomMu serializes the room-mutating handlers. The original server processes
// every socket event on a single-threaded event loop, so concurrent joins
// cannot interleave; the Go adapter dispatches each socket's events on its own
// goroutine, which lets two simultaneous join-room events interleave and drop
// membership updates. Serializing them reproduces the original's ordering.
var roomMu sync.Mutex

// setupSocketIO builds the socket.io server with behavior identical to the
// original excalidraw-room Node server:
//
//   - transports: websocket + polling (websocket preferred, upgrades allowed)
//   - allowEIO3: true
//   - cors: { origin: CORS_ORIGIN || "*", allowedHeaders: ["Content-Type", "Authorization"], credentials: true }
//
// The returned server is an http.Handler served at /socket.io/.
func setupSocketIO(corsOrigin string, maxHTTPBufferSize int, coordinator *agentroom.Coordinator) *socketio.Server {
	opts := socketio.DefaultServerOptions()
	opts.SetPath("/socket.io")
	opts.SetServeClient(false)
	opts.SetTransports(types.NewSet(transports.WEBSOCKET, transports.POLLING))
	opts.SetAllowUpgrades(true)
	opts.SetAllowEIO3(true)
	// With this adapter and recovery disabled, implicit socket rooms use
	// 24-character generated IDs. Only explicit joins can claim a strict ID.
	// socket.io defaults maxHttpBufferSize to 1MB; a full-scene broadcast on a
	// busy canvas exceeds that and the server drops the sender's connection
	// (excalidraw-collaboration#73). Raise it so large scenes are relayed.
	opts.SetMaxHttpBufferSize(int64(maxHTTPBufferSize))
	opts.SetCors(&types.Cors{
		Origin:         corsOrigin,
		AllowedHeaders: []string{"Content-Type", "Authorization"},
		Credentials:    true,
	})

	io := socketio.NewServer(nil, opts)

	io.On("connection", func(clients ...any) {
		s, ok := clients[0].(*socketio.Socket)
		if !ok {
			return
		}
		handleSocketConnection(io, s, coordinator)
	})

	return io
}

// handleSocketConnection wires up all the per-socket event handlers, matching
// the original server's connection handler.
func handleSocketConnection(io *socketio.Server, s *socketio.Socket, coordinator *agentroom.Coordinator) {
	// Membership claims outlive disconnecting, while the adapter still holds
	// the socket. roomMu protects the per-socket membership and closing state.
	var joined map[string]struct{}
	closing := false
	// io.to(`${socket.id}`).emit("init-room")
	s.Emit("init-room")

	s.On("join-room", func(args ...any) {
		if len(args) == 0 {
			return
		}
		roomID, ok := args[0].(string)
		if !ok || !coordinator.BeginLegacyUse(roomID) {
			return
		}
		retained := false
		defer func() {
			if !retained {
				coordinator.EndLegacyUse(roomID)
			}
		}()
		roomMu.Lock()
		defer roomMu.Unlock()
		if closing {
			return
		}
		if coordinator != nil {
			if joined == nil {
				joined = make(map[string]struct{})
			}
			if _, present := joined[roomID]; !present {
				joined[roomID] = struct{}{}
				retained = true
			}
		}

		s.Join(socketio.Room(roomID))

		io.In(socketio.Room(roomID)).FetchSockets()(func(sockets []*socketio.RemoteSocket, _ error) {
			ids := socketIDs(sockets)
			if len(ids) <= 1 {
				s.Emit("first-in-room")
			} else {
				// socket.broadcast.to(roomID).emit("new-user", socket.id)
				// Emit to each member by id rather than broadcasting to the room:
				// the adapter can drop a room-targeted broadcast during a
				// concurrent join, and the membership snapshot is authoritative.
				for _, sock := range sockets {
					if sock.Id() != s.Id() {
						sock.Emit("new-user", s.Id())
					}
				}
			}
			// io.in(roomID).emit("room-user-change", ids)
			io.In(socketio.Room(roomID)).Emit("room-user-change", ids)
		})
	})

	broadcast := func(volatile bool) func(...any) {
		return func(args ...any) {
			roomID, data, iv, ok := parseBroadcastArgs(args)
			if !ok || !coordinator.BeginLegacyUse(roomID) {
				return
			}
			defer coordinator.EndLegacyUse(roomID)
			if volatile {
				s.Volatile().Broadcast().To(socketio.Room(roomID)).Emit("client-broadcast", data, iv)
			} else {
				s.Broadcast().To(socketio.Room(roomID)).Emit("client-broadcast", data, iv)
			}
		}
	}
	s.On("server-broadcast", broadcast(false))
	s.On("server-volatile-broadcast", broadcast(true))

	s.On("user-follow", func(args ...any) {
		payload, ok := parseFollowPayload(args)
		if !ok || !coordinator.BeginLegacyUse(payload.UserToFollow.SocketID) {
			return
		}
		defer coordinator.EndLegacyUse(payload.UserToFollow.SocketID)
		roomMu.Lock()
		defer roomMu.Unlock()

		roomID := socketio.Room(followRoomPrefix + payload.UserToFollow.SocketID)
		switch payload.Action {
		case "FOLLOW":
			s.Join(roomID)
		case "UNFOLLOW":
			s.Leave(roomID)
		default:
			return
		}

		io.In(roomID).FetchSockets()(func(sockets []*socketio.RemoteSocket, _ error) {
			followedBy := socketIDs(sockets)
			// io.to(payload.userToFollow.socketId).emit("user-follow-room-change", followedBy)
			io.To(socketio.Room(payload.UserToFollow.SocketID)).Emit("user-follow-room-change", followedBy)
		})
	})

	s.On("disconnecting", func(_ ...any) {
		var unfollow []string
		roomMu.Lock()
		closing = true

		for _, room := range s.Rooms().Keys() {
			roomName := string(room)
			io.In(room).FetchSockets()(func(sockets []*socketio.RemoteSocket, _ error) {
				others := make([]*socketio.RemoteSocket, 0, len(sockets))
				for _, sock := range sockets {
					if sock.Id() != s.Id() {
						others = append(others, sock)
					}
				}
				otherIDs := socketIDs(others)
				isFollowRoom := strings.HasPrefix(roomName, followRoomPrefix)

				if !isFollowRoom && len(others) > 0 {
					// socket.broadcast.to(roomID).emit("room-user-change", otherClients.map(s => s.id))
					s.Broadcast().To(room).Emit("room-user-change", otherIDs)
				}

				if isFollowRoom && len(others) == 0 {
					unfollow = append(unfollow, strings.TrimPrefix(roomName, followRoomPrefix))
				}
			})
		}
		roomMu.Unlock()
		for _, id := range unfollow {
			if coordinator.BeginLegacyUse(id) {
				io.To(socketio.Room(id)).Emit("broadcast-unfollow")
				coordinator.EndLegacyUse(id)
			}
		}
	})

	s.On("disconnect", func(_ ...any) {
		roomMu.Lock()
		memberships := joined
		joined = nil
		roomMu.Unlock()
		for id := range memberships {
			coordinator.EndLegacyUse(id)
		}
	})
}

// socketIDs extracts the ordered socket ids from fetched remote sockets.
func socketIDs(sockets []*socketio.RemoteSocket) []socketio.SocketId {
	ids := make([]socketio.SocketId, 0, len(sockets))
	for _, s := range sockets {
		ids = append(ids, s.Id())
	}
	return ids
}

// parseBroadcastArgs extracts (roomID, encryptedData, iv) from a
// server-broadcast / server-volatile-broadcast packet.
func parseBroadcastArgs(args []any) (string, []byte, []byte, bool) {
	if len(args) < 3 {
		return "", nil, nil, false
	}
	roomID, ok := args[0].(string)
	if !ok {
		return "", nil, nil, false
	}
	return roomID, bufferToBytes(args[1]), bufferToBytes(args[2]), true
}

// bufferToBytes extracts raw bytes from a decoded binary attachment. The
// socket.io parser reconstructs ArrayBuffer / Uint8Array values as buffers
// that expose Bytes() (or, as a fallback, an io.Reader).
func bufferToBytes(v any) []byte {
	if b, ok := v.(interface{ Bytes() []byte }); ok {
		return b.Bytes()
	}
	if r, ok := v.(io.Reader); ok {
		data, _ := io.ReadAll(r)
		return data
	}
	return nil
}

type userToFollow struct {
	SocketID string `json:"socketId"`
}

type userFollowPayload struct {
	UserToFollow userToFollow `json:"userToFollow"`
	Action       string       `json:"action"`
}

// parseFollowPayload decodes the user-follow payload from a packet argument.
// A missing target socket id is treated as invalid, since a follow room for an
// unknown id would never be observable by any client.
func parseFollowPayload(args []any) (userFollowPayload, bool) {
	if len(args) < 1 {
		return userFollowPayload{}, false
	}
	data, err := json.Marshal(args[0])
	if err != nil {
		return userFollowPayload{}, false
	}
	var payload userFollowPayload
	if err := json.Unmarshal(data, &payload); err != nil {
		return userFollowPayload{}, false
	}
	if payload.UserToFollow.SocketID == "" {
		return userFollowPayload{}, false
	}
	return payload, true
}
