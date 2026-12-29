package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alswl/excalidraw-room-go/pkg/config"
	"github.com/alswl/excalidraw-room-go/pkg/server"
	"github.com/zishang520/engine.io-client-go/transports"
	"github.com/zishang520/engine.io/v2/types"
	socket "github.com/zishang520/socket.io-client-go/socket"
)

func TestLegacyRoomCLI(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	bin := filepath.Join(dir, "excalidraw-cli")
	commit := buildTestCLI(t, ctx, bin)
	key := make([]byte, 16)
	_, _ = rand.Read(key)
	encodedKey := base64.RawURLEncoding.EncodeToString(key)
	app := server.New(config.Config{StaticDir: dir, MaxHTTPBufferSize: 6 << 20})
	defer func() { _ = app.Close() }()
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.RequestURI, encodedKey) || r.Header.Get("Authorization") != "" {
			t.Error("legacy invitation secret reached the relay HTTP request")
		}
		app.Handler.ServeHTTP(w, r)
	}))
	defer relay.Close()

	opts := socket.DefaultOptions()
	opts.SetAutoConnect(false)
	opts.SetReconnection(false)
	opts.SetTransports(types.NewSet(transports.WebSocket))
	peer := socket.NewManager(relay.URL, opts).Socket("/", opts)
	const room = "1234567890abcdef1234"
	block, _ := aes.NewCipher(key)
	aead, _ := cipher.NewGCM(block)
	send := func(kind, elements string) {
		iv := make([]byte, aead.NonceSize())
		_, _ = rand.Read(iv)
		payload := []byte(`{"type":"` + kind + `","payload":{"elements":` + elements + `}}`)
		ciphertext := aead.Seal(nil, iv, payload, nil)
		_ = peer.Emit("server-broadcast", room, types.NewBytesBuffer(ciphertext), types.NewBytesBuffer(iv))
	}
	var joins atomic.Int32
	var scenario atomic.Pointer[func()]
	original := func() {
		send("SCENE_INIT", `[{"id":"shape-original","type":"rectangle","version":1,"versionNonce":42}]`)
	}
	scenario.Store(&original)
	ready := make(chan struct{}, 1)
	_ = peer.On("init-room", func(...any) { _ = peer.Emit("join-room", room) })
	_ = peer.On("first-in-room", func(...any) { ready <- struct{}{} })
	_ = peer.On("new-user", func(...any) {
		joins.Add(1)
		(*scenario.Load())()
	})
	peer.Connect()
	defer peer.Disconnect()
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal("simulated browser did not join the old relay")
	}

	writeInvite := func(name, content string, mode os.FileMode) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	invite := writeInvite("legacy.invite", "#room="+room+","+encodedKey, 0600)
	type legacyResult struct {
		testResult
		Profile     string   `json:"profile"`
		Source      string   `json:"source"`
		Scope       string   `json:"observation_scope"`
		First       bool     `json:"first_in_room"`
		Updates     int      `json:"observed_updates"`
		Buffered    int      `json:"buffered_updates"`
		AssetState  string   `json:"asset_state"`
		Missing     []string `json:"missing_file_ids"`
		MissingRefs []string `json:"images_without_file_id"`
	}
	run := func(args ...string) (legacyResult, int) {
		t.Helper()
		out, err := exec.CommandContext(ctx, bin, args...).CombinedOutput()
		exit := 0
		if err != nil {
			if e, ok := err.(*exec.ExitError); ok {
				exit = e.ExitCode()
			} else {
				t.Fatal(err)
			}
		}
		t.Logf("excalidraw-cli %v\nexit=%d\n%s", args, exit, out)
		if strings.Contains(string(out), encodedKey) {
			t.Fatal("legacy room key leaked into CLI output")
		}
		var result legacyResult
		if err := json.Unmarshal(out, &result); err != nil {
			t.Fatal(err)
		}
		return result, exit
	}
	if version, exit := run("version"); exit != 0 || version.Commit != commit {
		t.Fatal("unexpected CLI candidate")
	}
	strict, exit := run("room", "join", "--server", relay.URL, "--invite-file", invite)
	if exit != 2 || strict.Code != "INVALID_INPUT" || joins.Load() != 0 {
		t.Fatal("ordinary strict join must not silently use the legacy room")
	}
	joined, exit := run("room", "join", "--legacy", "--server", relay.URL, "--invite-file", invite)
	if exit != 0 || joined.Code != "OK" || byID(t, joined.Document)["shape-original"] == nil || joins.Load() != 1 {
		t.Fatalf("CLI did not join and read the legacy room: exit=%d code=%s peer_join_events=%d", exit, joined.Code, joins.Load())
	}
	check := func(want int, code string, args ...string) legacyResult {
		t.Helper()
		result, exit := run(args...)
		if exit != want || result.Code != code {
			t.Fatalf("legacy CLI exit=%d code=%s, want %d %s", exit, result.Code, want, code)
		}
		return result
	}
	observe := func(path, wait string, updates ...string) []string {
		return append([]string{"scene", "list", "--legacy", "--server", relay.URL, "--invite-file", path, "--timeout", wait}, updates...)
	}

	t.Run("init_and_updates_preserve_raw_scene", func(t *testing.T) {
		steps := func() {
			// The relay dispatches each send asynchronously. Pace these self-owned
			// fixture frames so a pre-INIT observation and post-INIT observations
			// cross separate relay turns.
			pace := func(kind, elements string) {
				send(kind, elements)
				time.Sleep(70 * time.Millisecond)
			}
			pace("SCENE_UPDATE", `[{"id":"shape-original","type":"rectangle","version":2,"versionNonce":43,"index":"a1","x":12,"extension":{"exact":9007199254740993}}]`)
			pace("SCENE_INIT", `[
				{"id":"shape-original","type":"rectangle","version":1,"versionNonce":42,"index":"a1","x":8},
				{"id":"foreign-native-ID","type":"future-element","version":1,"versionNonce":42,"index":"a0","extra":["keep",null]},
				{"id":"dead-ID","type":"ellipse","version":3,"versionNonce":9,"index":"a2","isDeleted":true},
				{"id":"native-image","type":"image","version":1,"versionNonce":15,"index":"a3","fileId":"original-image-file","status":"saved"},
				{"id":"unresolved-image","type":"image","version":1,"versionNonce":16,"index":"a4"}]`)
			pace("SCENE_UPDATE", `[
				{"id":"shape-original","type":"rectangle","version":1,"versionNonce":1,"x":3},
				{"id":"dead-ID","type":"ellipse","version":99,"versionNonce":4,"index":"a2","isDeleted":false},
				{"id":"new-path","type":"line","version":2,"versionNonce":90,"index":"a5","points":[[0,0],[6,4]]}]`)
			pace("SCENE_INIT", `[{"id":"late-init","type":"text","version":1,"versionNonce":42}]`)
			pace("SCENE_UPDATE", `[{"id":"new-path","type":"line","version":2,"versionNonce":25,"index":"a5","points":[[0,0],[9,4]]}]`)
			send("SCENE_UPDATE", `[{"id":"new-path","type":"line","version":2,"versionNonce":70,"index":"a5","points":[[0,0],[2,4]]}]`)
		}
		scenario.Store(&steps)
		fullInvite := writeInvite("full-url.invite", "https://example.invalid/editor/#room="+room+","+encodedKey, 0600)
		got := check(0, "OK", observe(fullInvite, "3s", "--updates", "3")...)
		elements, err := got.Document.Elements()
		if err != nil {
			t.Fatal(err)
		}
		var order []string
		for _, element := range elements {
			order = append(order, elementString(element, "id"))
		}
		byID := byID(t, got.Document)
		if got.Profile != "legacy" || got.Scope != "peer_observation" || got.Source != "scene_init" ||
			got.State != "ready" || got.Buffered != 1 || got.Updates != 3 || got.Receipt.ID != "" || got.Revision != 0 ||
			!reflect.DeepEqual(order, []string{"foreign-native-ID", "shape-original", "dead-ID", "native-image", "unresolved-image", "new-path"}) ||
			string(byID["shape-original"]["x"]) != "12" ||
			string(byID["shape-original"]["extension"]) != `{"exact":9007199254740993}` ||
			string(byID["foreign-native-ID"]["extra"]) != `["keep",null]` ||
			string(byID["dead-ID"]["isDeleted"]) != "true" ||
			string(byID["new-path"]["points"]) != `[[0,0],[9,4]]` ||
			string(byID["native-image"]["fileId"]) != `"original-image-file"` ||
			got.AssetState != "unavailable" ||
			!reflect.DeepEqual(got.Missing, []string{"original-image-file"}) ||
			!reflect.DeepEqual(got.MissingRefs, []string{"unresolved-image"}) {
			t.Fatal("legacy observation lost raw scene fields, tombstones, bindings to files, or ordering")
		}
	})

	t.Run("incomplete_join_and_explicit_empty_init", func(t *testing.T) {
		updateOnly := func() {
			send("SCENE_UPDATE", `[{"id":"partial","type":"ellipse","version":1,"versionNonce":7}]`)
		}
		scenario.Store(&updateOnly)
		got := check(3, "UNSYNCED", observe(invite, "450ms")...)
		if got.State != "awaiting_initial" || got.First || got.Document != nil {
			t.Fatal("a partial update established a scene")
		}
		alone := writeInvite("silent-room.invite", "#room=aaaaaaaaaabbbbbbbbbb,"+encodedKey, 0600)
		got = check(3, "UNSYNCED", observe(alone, "450ms")...)
		if got.State != "awaiting_initial" || !got.First || got.Document != nil {
			t.Fatal("first-in-room established an empty scene")
		}
		empty := func() { send("SCENE_INIT", `[]`) }
		scenario.Store(&empty)
		got = check(0, "OK", observe(invite, "1s")...)
		if got.State != "ready_empty" || got.Source != "scene_init" || string(got.Document["elements"]) != "[]" {
			t.Fatal("authenticated empty INIT was not distinguishable from silence")
		}
		got = check(6, "UNCONFIRMED", observe(invite, "450ms", "--updates", "1")...)
		if got.Source != "scene_init" || got.Document != nil {
			t.Fatal("a missing requested observation exposed a completed result")
		}
	})

	t.Run("bad_key_private_input_and_read_only", func(t *testing.T) {
		scenario.Store(&original)
		wrong := append([]byte(nil), key...)
		wrong[0] ^= 1
		wrongInvite := writeInvite("wrong-key.invite", "#room="+room+","+base64.RawURLEncoding.EncodeToString(wrong), 0600)
		got := check(4, "KEY_REJECTED", observe(wrongInvite, "1s")...)
		if got.Document != nil || got.State != "awaiting_initial" {
			t.Fatal("failed authentication exposed a scene")
		}
		previous := joins.Load()
		malformed := writeInvite("malformed-key.invite", "#room="+room+",bad-key", 0600)
		check(4, "KEY_REJECTED", observe(malformed, "1s")...)
		broad := writeInvite("broad-permissions.invite", "#room="+room+","+encodedKey, 0600)
		if err := os.Chmod(broad, 0644); err != nil {
			t.Fatal(err)
		}
		check(4, "ACCESS_DENIED", observe(broad, "1s")...)
		check(3, "UNSUPPORTED_PROFILE", "scene", "apply", "--legacy", "--server", relay.URL,
			"--invite-file", invite, "--confirm", "room")
		if joins.Load() != previous {
			t.Fatal("rejected inputs or an unsupported mutation joined the relay")
		}
	})

	t.Run("oversized_frame_is_rejected", func(t *testing.T) {
		large := func() {
			send("SCENE_INIT", `[{"id":"large","type":"text","version":1,"versionNonce":10,"text":"`+
				strings.Repeat("x", 5<<20)+`"}]`)
		}
		scenario.Store(&large)
		got := check(7, "LIMIT_EXCEEDED", observe(invite, "3s")...)
		if got.Document != nil {
			t.Fatal("oversized frame exposed a scene")
		}
	})
}
