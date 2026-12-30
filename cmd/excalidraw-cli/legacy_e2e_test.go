package main

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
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
	var relayWrites atomic.Int32
	var trackWatchSocket atomic.Bool
	watchSockets := make(chan net.Conn, 4)
	relay := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.RequestURI, encodedKey) || r.Header.Get("Authorization") != "" {
			t.Error("legacy invitation secret reached the relay HTTP request")
		}
		if r.Method != http.MethodGet {
			relayWrites.Add(1)
		}
		app.Handler.ServeHTTP(w, r)
	}))
	relay.Config.ConnState = func(conn net.Conn, state http.ConnState) {
		if state == http.StateHijacked && trackWatchSocket.Load() {
			select {
			case watchSockets <- conn:
			default:
				t.Error("too many unexpected watcher connections")
			}
		}
	}
	relay.Start()
	defer relay.Close()

	opts := socket.DefaultOptions()
	opts.SetAutoConnect(false)
	opts.SetReconnection(false)
	opts.SetTransports(types.NewSet(transports.WebSocket))
	peer := socket.NewManager(relay.URL, opts).Socket("/", opts)
	roomBytes := make([]byte, 10)
	_, _ = rand.Read(roomBytes)
	room := hex.EncodeToString(roomBytes)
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
		Profile            string                      `json:"profile"`
		Source             string                      `json:"source"`
		Scope              string                      `json:"observation_scope"`
		First              bool                        `json:"first_in_room"`
		Updates            int                         `json:"observed_updates"`
		Buffered           int                         `json:"buffered_updates"`
		AssetState         string                      `json:"asset_state"`
		Missing            []string                    `json:"missing_file_ids"`
		MissingRefs        []string                    `json:"images_without_file_id"`
		ID                 string                      `json:"id"`
		Request            string                      `json:"request_id"`
		Peer               string                      `json:"roster_peer"`
		Attempted          bool                        `json:"attempted"`
		Stored             string                      `json:"storage_state"`
		MIME               string                      `json:"mime_type"`
		Digest             string                      `json:"sha256"`
		Bytes              int                         `json:"bytes"`
		ElementMatch       *agentroom.LegacyInspection `json:"match"`
		Roster             *agentroom.LegacyRoster     `json:"roster"`
		RosterState        string                      `json:"roster_state"`
		SceneAuthenticated bool                        `json:"scene_authenticated"`
		ElementDigest      string                      `json:"element_sha256"`
		RecheckedDigest    string                      `json:"rechecked_element_sha256"`
		ArchiveState       string                      `json:"archive_state"`
	}
	run := func(args ...string) (legacyResult, int) {
		t.Helper()
		out, err := exec.CommandContext(ctx, bin, args...).Output()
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

	t.Run("members_and_watch", func(t *testing.T) {
		var sceneWrites atomic.Int32
		_ = peer.On("client-broadcast", func(...any) { sceneWrites.Add(1) })
		defer peer.RemoveAllListeners("client-broadcast")
		beforeWrites := relayWrites.Load()
		legacyRoom := func(command, path, timeout string, extra ...string) []string {
			return append([]string{"room", command, "--legacy", "--server", relay.URL,
				"--invite-file", path, "--timeout", timeout}, extra...)
		}
		base := check(0, "OK", observe(invite, "2s")...)
		members := check(0, "OK", legacyRoom("members", invite, "2s")...)
		if members.Roster == nil || members.Roster.Source != "relay_room_user_change" ||
			members.Roster.Identity != "anonymous_socket" || !members.Roster.IncludesSelf ||
			len(members.Roster.Sockets) != 2 || !slices.Contains(members.Roster.Sockets, peer.Id()) ||
			!members.SceneAuthenticated || members.Source != "scene_init" || members.Document != nil {
			t.Fatal("roster and scene authentication were not kept separate")
		}
		updateOnly := func() { send("SCENE_UPDATE", `[{"id":"partial","type":"ellipse","version":1,"versionNonce":7}]`) }
		scenario.Store(&updateOnly)
		unsynced := check(3, "UNSYNCED", legacyRoom("members", invite, "500ms")...)
		if unsynced.RosterState != "observed" || unsynced.SceneAuthenticated || unsynced.State != "awaiting_initial" {
			t.Fatal("an anonymous roster incorrectly authenticated the scene")
		}
		soloInvite := writeInvite("watch-solo.invite", "#room=aaaaabbbbbcccccddddd,"+encodedKey, 0600)
		solo := check(3, "UNSYNCED", legacyRoom("members", soloInvite, "500ms")...)
		if solo.Roster == nil || !solo.Roster.IncludesSelf || len(solo.Roster.Sockets) != 1 || solo.SceneAuthenticated {
			t.Fatal("first-in-room and a self-only roster did not remain unsynced")
		}
		if unsynced := check(3, "UNSYNCED", legacyRoom("watch", invite, "500ms", "--count", "1")...); unsynced.Document != nil {
			t.Fatal("watch published a document from an UPDATE without INIT")
		}
		scenario.Store(&original)
		wrong := bytes.Clone(key)
		wrong[0] ^= 1
		wrongInvite := writeInvite("watch-wrong.invite", "#room="+room+","+base64.RawURLEncoding.EncodeToString(wrong), 0600)
		check(4, "KEY_REJECTED", legacyRoom("members", wrongInvite, "2s")...)
		check(4, "KEY_REJECTED", legacyRoom("watch", wrongInvite, "2s", "--count", "1")...)

		type watchLine struct {
			agentroom.LegacyWatchEvent
			Protocol int    `json:"protocol"`
			Code     string `json:"code"`
		}
		startWatch := func(args []string) (*exec.Cmd, func(string) watchLine) {
			t.Helper()
			cmd := exec.CommandContext(ctx, bin, args...)
			out, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			cmd.Stderr = os.Stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
			t.Logf("excalidraw-cli %v", args)
			lines := make(chan string, 12)
			go func() {
				defer close(lines)
				scanner := bufio.NewScanner(out)
				scanner.Buffer(make([]byte, 4096), 6<<20)
				for scanner.Scan() {
					select {
					case lines <- scanner.Text():
					case <-ctx.Done():
						return
					}
				}
			}()
			return cmd, func(want string) watchLine {
				t.Helper()
				for {
					select {
					case line, ok := <-lines:
						if !ok {
							err := cmd.Wait()
							t.Fatalf("watch ended early: exit=%d: %v", cmd.ProcessState.ExitCode(), err)
						}
						if strings.Contains(line, encodedKey) {
							t.Fatal("watch exposed the key")
						}
						t.Log(line)
						var event watchLine
						if json.Unmarshal([]byte(line), &event) != nil || event.Protocol != 1 {
							t.Fatal("invalid JSON watch event")
						}
						if event.Event == want {
							return event
						}
						if event.Event != "roster" {
							t.Fatalf("unexpected watch event %q, want %q", event.Event, want)
						}
					case <-time.After(5 * time.Second):
						t.Fatalf("timed out waiting for %s", want)
					}
				}
			}
		}
		initialWithUpdates := func() {
			send("SCENE_UPDATE", `[{"id":"first-connection-only","type":"ellipse","version":1,"versionNonce":10},
				{"id":"retired","type":"rectangle","version":2,"versionNonce":4,"isDeleted":true}]`)
			// Match the existing fixture's separate relay turns for early updates.
			time.Sleep(70 * time.Millisecond)
			send("SCENE_INIT", `[{"id":"shape-original","type":"rectangle","version":1,"versionNonce":42},
				{"id":"retired","type":"rectangle","version":1,"versionNonce":4}]`)
		}
		scenario.Store(&initialWithUpdates)
		joinedBefore := joins.Load()
		trackWatchSocket.Store(true)
		cmd, next := startWatch(legacyRoom("watch", invite, "2s", "--count", "3"))
		snapshot := next("snapshot")
		var firstSocket net.Conn
		select {
		case firstSocket = <-watchSockets:
		case <-ctx.Done():
			t.Fatal("watch socket was not captured")
		}
		initial := byID(t, snapshot.Document)
		if snapshot.Source != "scene_init" || snapshot.Buffered != 1 || snapshot.Updates != 0 ||
			!reflect.DeepEqual(initial["shape-original"], byID(t, base.Document)["shape-original"]) ||
			initial["first-connection-only"] == nil || string(initial["retired"]["isDeleted"]) != "true" {
			t.Error("watch did not merge the authenticated early addition and tombstone into its initial snapshot")
		}
		update := func(version, x int) {
			send("SCENE_UPDATE", fmt.Sprintf(`[{"id":"shape-original","type":"rectangle","version":%d,"versionNonce":42,"x":%d}]`, version, x))
		}
		update(2, 20)
		changes := next("changes")
		if string(byID(t, changes.Document)["shape-original"]["x"]) != "20" || joins.Load() != joinedBefore+1 {
			t.Fatal("watch did not merge the change on its existing socket")
		}
		rejoined := make(chan struct{}, 1)
		rejoinScenario := func() {
			send("SCENE_UPDATE", `[{"id":"reconnected-only","type":"ellipse","version":1,"versionNonce":7},
				{"id":"retired-after-reconnect","type":"rectangle","version":2,"versionNonce":11,"isDeleted":true}]`)
			select {
			case rejoined <- struct{}{}:
			default:
			}
		}
		scenario.Store(&rejoinScenario)
		if err := firstSocket.Close(); err != nil {
			t.Fatal(err)
		}
		gap := next("gap")
		if !gap.Gap || gap.Document != nil || gap.Roster != nil {
			t.Fatal("gap reused stale scene or roster state")
		}
		select {
		case <-rejoined:
		case <-ctx.Done():
			t.Fatal("watch did not reconnect")
		}
		trackWatchSocket.Store(false)
		select {
		case <-watchSockets:
		case <-ctx.Done():
			t.Fatal("reconnected watch socket was not captured")
		}
		time.Sleep(70 * time.Millisecond)
		send("SCENE_INIT", `[{"id":"shape-original","type":"rectangle","version":3,"versionNonce":42,"x":30},
			{"id":"retired-after-reconnect","type":"rectangle","version":1,"versionNonce":11}]`)
		resynced := next("resynced")
		resumed := byID(t, resynced.Document)
		if resynced.Source != "scene_init" || resynced.Buffered != 1 || resynced.Updates != 0 ||
			len(resumed) != 3 || string(resumed["shape-original"]["x"]) != "30" ||
			resumed["reconnected-only"] == nil || string(resumed["retired-after-reconnect"]["isDeleted"]) != "true" ||
			resumed["first-connection-only"] != nil || resumed["retired"] != nil || joins.Load() != joinedBefore+2 {
			t.Error("reconnect did not merge same-connection updates into a fresh authenticated base")
		}
		update(4, 40)
		if string(byID(t, next("changes").Document)["shape-original"]["x"]) != "40" {
			t.Fatal("first change after reconnect was not merged")
		}
		update(5, 50)
		if string(byID(t, next("changes").Document)["shape-original"]["x"]) != "50" {
			t.Fatal("watch did not stay on the recovered socket")
		}
		terminal := next("")
		if terminal.Code != "OK" || terminal.State != "watch_complete" {
			t.Fatal("count did not complete the watch")
		}
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
		t.Log("watch count exit=0")
		scenario.Store(&original)
		for _, sig := range []os.Signal{os.Interrupt, syscall.SIGTERM} {
			cancelled, nextCancelled := startWatch(legacyRoom("watch", invite, "2s"))
			nextCancelled("snapshot")
			if err := cancelled.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			if event := nextCancelled(""); event.Code != "OK" || event.State != "watch_stopped" {
				t.Fatalf("%v did not stop the watch", sig)
			}
			if err := cancelled.Wait(); err != nil {
				t.Fatalf("watch signal=%v exit=%d: %v", sig, cancelled.ProcessState.ExitCode(), err)
			}
			t.Logf("watch signal=%v exit=0", sig)
		}
		for _, sig := range []os.Signal{os.Interrupt, syscall.SIGTERM} {
			t.Run("full_pipe_"+sig.String(), func(t *testing.T) {
				ready := make(chan struct{}, 1)
				onJoin := func() {
					original()
					select {
					case ready <- struct{}{}:
					default:
					}
				}
				scenario.Store(&onJoin)
				defer scenario.Store(&original)
				args := legacyRoom("watch", invite, "2s")
				cancelWatchWithFullPipe(t, exec.CommandContext(ctx, bin, args...), ready, sig)
			})
		}
		after := check(0, "OK", observe(invite, "2s")...)
		if !reflect.DeepEqual(base.Document, after.Document) || !reflect.DeepEqual(base.Tokens, after.Tokens) ||
			sceneWrites.Load() != 0 || relayWrites.Load() != beforeWrites {
			t.Fatal("membership or watch changed the original scene or sent writes")
		}
		t.Logf("application broadcasts=%d, HTTP writes=%d; original scene and tokens preserved", sceneWrites.Load(), relayWrites.Load()-beforeWrites)
	})

	t.Run("get_observed_element", func(t *testing.T) {
		var sceneWrites atomic.Int32
		_ = peer.On("client-broadcast", func(...any) { sceneWrites.Add(1) })
		defer peer.RemoveAllListeners("client-broadcast")
		beforeWrites := relayWrites.Load()
		get := func(path, id, wait string, flags ...string) []string {
			return append([]string{"scene", "get", "--legacy", "--server", relay.URL, "--invite-file", path,
				"--id", id, "--timeout", wait}, flags...)
		}
		steps := func() {
			send("SCENE_INIT", `[
				{"id":"shape-original","type":"rectangle","version":1,"versionNonce":42,"x":8,"width":40,"height":20},
				{"id":"native.future:ID","type":"future-element","version":1,"versionNonce":44,"extra":["keep",null]},
				{"id":"deleted-path","type":"line","version":3,"versionNonce":9,"isDeleted":true,"future":{"exact":9007199254740993}},
				{"id":"native-image","type":"image","version":1,"versionNonce":15,"fileId":"original-image-file","status":"saved"},
				{"id":"no-file","type":"image","version":1,"versionNonce":16}]`)
			// Dispatch the update in a separate relay turn, as in the list fixture.
			time.Sleep(70 * time.Millisecond)
			send("SCENE_UPDATE", `[{"id":"shape-original","type":"rectangle","version":2,"versionNonce":43,
				"x":12,"width":40,"height":20,"extension":{"exact":9007199254740993}}]`)
		}
		scenario.Store(&steps)
		before := check(0, "OK", observe(invite, "2s", "--updates", "1")...)
		got := check(0, "OK", get(invite, "shape-original", "2s", "--updates", "1")...)
		match := got.ElementMatch
		if match == nil || got.Document != nil || got.Profile != "legacy" || got.Scope != "peer_observation" ||
			got.Source != "scene_init" || got.State != "ready" || got.Updates != 1 || got.Revision != 0 ||
			match.Token != before.Tokens["shape-original"] ||
			!reflect.DeepEqual(match.Element, byID(t, before.Document)["shape-original"]) ||
			string(match.Element["extension"]) != `{"exact":9007199254740993}` ||
			match.Bounds == nil || *match.Bounds != [4]float64{12, 0, 52, 20} {
			t.Fatal("lookup did not preserve the authenticated merged record and token")
		}
		unknown := check(0, "OK", get(invite, "native.future:ID", "2s")...)
		if unknown.ElementMatch == nil || string(unknown.ElementMatch.Element["extra"]) != `["keep",null]` {
			t.Fatal("lookup lost the native ID or unknown element fields")
		}
		for _, id := range []string{"deleted-path", "missing-id", "NATIVE.future:ID"} {
			missing := check(3, "RESOURCE_UNAVAILABLE", get(invite, id, "2s")...)
			if missing.ElementMatch != nil || missing.Source != "scene_init" {
				t.Fatal("missing element should only be decided from authenticated state")
			}
		}
		deleted := check(0, "OK", get(invite, "deleted-path", "2s", "--include-deleted")...)
		if deleted.ElementMatch == nil || deleted.ElementMatch.Bounds != nil ||
			string(deleted.ElementMatch.Element["isDeleted"]) != "true" ||
			string(deleted.ElementMatch.Element["future"]) != `{"exact":9007199254740993}` {
			t.Fatal("lookup did not preserve the tombstone without derived geometry")
		}
		image := check(0, "OK", get(invite, "native-image", "2s")...)
		if image.ElementMatch == nil || image.ElementMatch.Asset != "unavailable" || image.AssetState != "unavailable" ||
			string(image.ElementMatch.Element["fileId"]) != `"original-image-file"` ||
			!reflect.DeepEqual(image.Missing, []string{"original-image-file"}) ||
			!reflect.DeepEqual(image.MissingRefs, []string{"no-file"}) {
			t.Fatal("lookup lost image references or missing-byte state")
		}
		wrong := bytes.Clone(key)
		wrong[0] ^= 1
		wrongInvite := writeInvite("get-wrong-key.invite", "#room="+room+","+base64.RawURLEncoding.EncodeToString(wrong), 0600)
		denied := check(4, "KEY_REJECTED", get(wrongInvite, "shape-original", "1s")...)
		if denied.ElementMatch != nil || denied.Source != "" {
			t.Fatal("a wrong key exposed an element or authenticated source")
		}
		invalidInvite := writeInvite("get-invalid.invite", "#room="+room+",bad-key", 0600)
		beforeJoins := joins.Load()
		check(4, "KEY_REJECTED", get(invalidInvite, "shape-original", "1s")...)
		if joins.Load() != beforeJoins {
			t.Fatal("malformed invite reached the relay room")
		}
		updateOnly := func() {
			send("SCENE_UPDATE", `[{"id":"shape-original","type":"rectangle","version":2,"versionNonce":7}]`)
		}
		scenario.Store(&updateOnly)
		unsynced := check(3, "UNSYNCED", get(invite, "shape-original", "500ms")...)
		if unsynced.ElementMatch != nil || unsynced.State != "awaiting_initial" || unsynced.Source != "" {
			t.Fatal("an update without INIT exposed a completed result")
		}
		scenario.Store(&steps)
		after := check(0, "OK", observe(invite, "2s", "--updates", "1")...)
		if !reflect.DeepEqual(before.Document, after.Document) || !reflect.DeepEqual(before.Tokens, after.Tokens) ||
			sceneWrites.Load() != 0 || relayWrites.Load() != beforeWrites {
			t.Fatal("element lookup changed the scene or sent a write")
		}
		t.Logf("original scene and tokens preserved; application broadcasts=%d, HTTP writes=%d",
			sceneWrites.Load(), relayWrites.Load()-beforeWrites)
	})

	t.Run("legacy_draw_observes_bindings_and_labels", func(t *testing.T) {
		const originalScene = `[{"id":"existing-node","type":"rectangle","index":"a0","x":0,"y":20,"width":80,"height":40,
			"version":1,"versionNonce":91,"future":{"exact":9007199254740993}},
			{"id":"untouched","type":"diamond","index":"a1","x":10,"y":110,"width":50,"height":25,"version":2,"versionNonce":92},
			{"id":"deleted","type":"rectangle","index":"a2","isDeleted":true,"version":3,"versionNonce":93},
			{"id":"original-image","type":"image","index":"a3","x":10,"y":250,"width":20,"height":30,
			"version":1,"versionNonce":94,"status":"saved","fileId":"draw-png","future":{"keep":true}}]`
		const png = "iVBORw0KGgoAAAANSUhEUgAAAAIAAAADCAAAAACcgYFdAAAAEUlEQVR4nGNg4GVgF2HgkwYAAQ4AUk1OUloAAAAASUVORK5CYII="
		pngBytes, err := base64.StdEncoding.DecodeString(png)
		if err != nil {
			t.Fatal(err)
		}
		wire := legacyHTTPFile(t, aead, `{"id":"draw-png","mimeType":"image/png","created":1}`, "data:image/png;base64,"+png)
		storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/api/v2/files/draw-png" {
				t.Error("unexpected drawing storage request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write(wire)
		}))
		defer storage.Close()

		var scene []agentroom.Element
		if err := json.Unmarshal([]byte(originalScene), &scene); err != nil {
			t.Fatal(err)
		}
		var sceneMu sync.Mutex
		snapshot := func() string {
			sceneMu.Lock()
			defer sceneMu.Unlock()
			data, _ := json.Marshal(scene)
			return string(data)
		}
		establish := func() { send("SCENE_INIT", snapshot()) }
		scenario.Store(&establish)
		before := check(0, "OK", observe(invite, "3s")...)
		const ops = `[
			{"op":"rectangle","id":"node","x":220,"y":20,"width":80,"height":40},
			{"op":"rectangle","id":"next","x":420,"y":20,"width":80,"height":40},
			{"op":"arrow","id":"edge","start":"existing-node","end":"node"},
			{"op":"arrow","id":"second-edge","start":"node","end":"next"},
			{"op":"arrow","id":"free-edge","x":20,"y":170,"points":[[0,0],[70,10]]},
			{"op":"text","id":"node-label","container":"node","text":"New node"},
			{"op":"text","id":"edge-label","container":"edge","text":"First edge"},
			{"op":"text","id":"free-label","x":20,"y":200,"text":"Standalone"}]`
		batch := func(id string, expect map[string]string, operations string) string {
			t.Helper()
			path := filepath.Join(dir, id+".json")
			tokens, _ := json.Marshal(expect)
			data := `{"protocol":1,"id":"` + id + `","expect":` + string(tokens) + `,"ops":` + operations + `}`
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			return path
		}

		attempts := filepath.Join(dir, "draw-attempts")
		if err := os.Mkdir(attempts, 0700); err != nil {
			t.Fatal(err)
		}
		apply := func(exit int, code, timeout, input string, preview bool) legacyResult {
			t.Helper()
			args := []string{"scene", "apply", "--legacy", "--server", relay.URL, "--invite-file", invite,
				"--storage-origin", storage.URL, "--input", input, "--timeout", timeout}
			if preview {
				args = append(args, "--dry-run")
			} else {
				args = append(args, "--confirm", "peer", "--attempt-dir", attempts)
			}
			return check(exit, code, args...)
		}

		var mode atomic.Value
		mode.Store("apply")
		var frames atomic.Int32
		_ = peer.On("client-broadcast", func(args ...any) {
			frames.Add(1)
			if len(args) != 2 {
				t.Error("expected two wire attachments")
				return
			}
			sealed, sealedOK := args[0].(*types.BytesBuffer)
			iv, ivOK := args[1].(*types.BytesBuffer)
			if !sealedOK || !ivOK || iv.Len() != aead.NonceSize() {
				t.Error("expected the legacy binary envelope")
				return
			}
			plain, err := aead.Open(nil, iv.Bytes(), sealed.Bytes(), nil)
			var frame struct {
				Type    string
				Payload struct{ Elements []agentroom.Element }
			}
			if err != nil || json.Unmarshal(plain, &frame) != nil || frame.Type != "SCENE_UPDATE" ||
				len(frame.Payload.Elements) != 9 {
				t.Error("expected one authenticated update with the complete changed set")
				return
			}
			switch mode.Load().(string) {
			case "ignore":
				return
			case "missing-label":
				frame.Payload.Elements = slices.DeleteFunc(frame.Payload.Elements, func(e agentroom.Element) bool {
					return elementString(e, "text") == "First edge"
				})
			case "missing-reverse":
				for _, element := range frame.Payload.Elements {
					if elementString(element, "id") == "existing-node" {
						delete(element, "boundElements")
					}
				}
			case "wrong-label":
				for _, element := range frame.Payload.Elements {
					if elementString(element, "text") == "First edge" {
						element["containerId"] = json.RawMessage("null")
					}
				}
			case "apply":
				sceneMu.Lock()
				for _, element := range frame.Payload.Elements {
					id := elementString(element, "id")
					switch id {
					case "original-image", "deleted", "untouched":
						t.Error("an unchanged original record was included in the update")
					}
					i := slices.IndexFunc(scene, func(e agentroom.Element) bool { return elementString(e, "id") == id })
					if i < 0 {
						scene = append(scene, element)
					} else {
						scene[i] = element
					}
				}
				sceneMu.Unlock()
				send("SCENE_UPDATE", snapshot())
				return
			}
			data, _ := json.Marshal(frame.Payload.Elements)
			send("SCENE_UPDATE", string(data))
		})
		defer peer.RemoveAllListeners("client-broadcast")

		input := batch("legacy-draw", before.Tokens, ops)
		preview := apply(0, "PREVIEW", "3s", input, true)
		claims, err := os.ReadDir(attempts)
		if err != nil || len(claims) != 0 || frames.Load() != 0 {
			t.Fatal("drawing preview sent or reserved an edit")
		}
		apply(5, "CONFLICT", "3s", batch("draw-missing-token", nil, ops), false)
		apply(2, "INVALID_INPUT", "3s", batch("draw-half-bound", nil, `[{"op":"arrow","id":"half","start":"existing-node"}]`), false)
		apply(2, "INVALID_INPUT", "3s", batch("draw-bent", nil, `[{"op":"arrow","id":"bend","x":0,"y":0,"points":[[0,0],[1,1],[4,0]]}]`), false)
		apply(3, "UNSUPPORTED_PROFILE", "3s", batch("draw-styled", nil, `[{"op":"text","id":"styled","x":0,"y":0,"text":"Label","angle":1}]`), false)
		if frames.Load() != 0 {
			t.Fatal("a rejected batch sent a drawing frame")
		}
		for i, outcome := range []string{"missing-label", "missing-reverse", "wrong-label", "ignore"} {
			mode.Store(outcome)
			request := "draw-" + outcome
			unconfirmed := batch(request, before.Tokens, ops)
			result := apply(6, "UNCONFIRMED", "800ms", unconfirmed, false)
			if !result.Attempted || result.Request != request || frames.Load() != int32(i+1) {
				t.Fatal("partial or missing evidence did not preserve the single attempt")
			}
			retry := apply(6, "UNCONFIRMED", "3s", unconfirmed, false)
			if retry.Attempted || frames.Load() != int32(i+1) {
				t.Fatal("an unconfirmed attempt sent a second drawing frame")
			}
		}
		mode.Store("apply")
		observed := apply(0, "OBSERVED", "3s", input, false)
		if !reflect.DeepEqual(preview.Change, observed.Change) || observed.Scope != "peer_observation" ||
			!observed.Attempted || frames.Load() != 5 || observed.Receipt.ID != "" || observed.Revision != 0 {
			t.Fatal("draw did not produce the planned single-batch observation")
		}

		after := check(0, "OK", observe(invite, "3s")...)
		old, got := byID(t, before.Document), byID(t, after.Document)
		for _, id := range []string{"untouched", "deleted", "original-image"} {
			if !reflect.DeepEqual(got[id], old[id]) || before.Tokens[id] != after.Tokens[id] {
				t.Fatalf("drawing changed unrelated record %s", id)
			}
		}
		ids := observed.Change.IDs
		node, edge, second := ids["node"], ids["edge"], ids["second-edge"]
		var points [][2]float64
		if err := json.Unmarshal(got[edge]["points"], &points); err != nil || len(points) != 2 ||
			points[0] != [2]float64{} || points[1][0] <= 0 || points[1][1] != 0 {
			t.Fatal("draw did not preserve the straight route from left to right")
		}
		if elementString(got["existing-node"], "index") != "a0" || string(got["existing-node"]["version"]) != "2" ||
			!bytes.Equal(got["existing-node"]["future"], old["existing-node"]["future"]) ||
			bindingTarget(got[edge], "startBinding") != "existing-node" || bindingTarget(got[edge], "endBinding") != node ||
			bindingTarget(got[second], "startBinding") != node || bindingTarget(got[second], "endBinding") != ids["next"] ||
			!referenceExists(got["existing-node"], edge, "arrow") || !referenceExists(got[node], edge, "arrow") ||
			!referenceExists(got[node], second, "arrow") || !referenceExists(got[ids["next"]], second, "arrow") {
			t.Fatal("draw lost directed endpoints, reverse bindings, or the original target fields")
		}
		for _, label := range []struct{ handle, container, text string }{
			{"node-label", node, "New node"}, {"edge-label", edge, "First edge"}, {"free-label", "", "Standalone"},
		} {
			id := ids[label.handle]
			if elementString(got[id], "text") != label.text || elementString(got[id], "containerId") != label.container ||
				(label.container != "" && !referenceExists(got[label.container], id, "text")) {
				t.Fatalf("draw lost text or reciprocal container link for %s", label.handle)
			}
		}
		elements, err := after.Document.Elements()
		if err != nil {
			t.Fatal(err)
		}
		order := make([]string, 0, len(elements))
		for _, element := range elements {
			order = append(order, elementString(element, "id"))
		}
		wantOrder := []string{"existing-node", "untouched", "deleted", "original-image", node, ids["next"],
			edge, second, ids["free-edge"], ids["node-label"], ids["edge-label"], ids["free-label"]}
		if !slices.Equal(order, wantOrder) {
			t.Fatalf("unexpected layer order %v", order)
		}
		output := filepath.Join(dir, "draw-original.png")
		asset := check(0, "OK", "asset", "get", "--legacy", "--server", relay.URL, "--invite-file", invite,
			"--storage-origin", storage.URL, "--id", "draw-png", "--output", output)
		if !bytes.Equal(pngBytes, fileBytes(t, output)) || asset.Digest != agentroom.AssetID(pngBytes) {
			t.Fatal("drawing did not preserve original PNG bytes")
		}
		apply(5, "CONFLICT", "3s", batch("draw-stale-token", before.Tokens, ops), false)
		if frames.Load() != 5 {
			t.Fatal("the stale request sent a drawing frame")
		}
	})

	t.Run("legacy_apply_observes_peer_edit", func(t *testing.T) {
		var scene []agentroom.Element
		if err := json.Unmarshal([]byte(`[
			{"id":"left","type":"rectangle","index":"a0","x":10,"y":20,"width":40,"height":40,"angle":0,
			 "version":1,"versionNonce":10,"future":{"preserve":["while moving",42]},"boundElements":[{"id":"edge","type":"arrow"}]},
			{"id":"right","type":"rectangle","index":"a1","x":210,"y":20,"width":40,"height":40,"angle":0,
			 "version":1,"versionNonce":11,"boundElements":[{"id":"edge","type":"arrow"}]},
			{"id":"edge","type":"arrow","index":"a2","x":54,"y":40,"width":152,"height":0,"angle":0,
			 "points":[[0,0],[152,0]],"version":1,"versionNonce":12,
			 "startBinding":{"elementId":"left","gap":4},"endBinding":{"elementId":"right","gap":4},
			 "boundElements":[{"id":"caption","type":"text"}]},
			{"id":"caption","type":"text","index":"a3","x":100,"y":30,"width":60,"height":20,"fontSize":20,
			 "text":"original label","containerId":"edge","version":1,"versionNonce":13},
			{"id":"unrelated","type":"ellipse","index":"a4","x":10,"y":110,"width":50,"height":25,
			 "version":2,"versionNonce":14,"future":{"large":9007199254740993}},
			{"id":"dead","type":"rectangle","index":"a5","isDeleted":true,"version":3,"versionNonce":15}]`), &scene); err != nil {
			t.Fatal(err)
		}
		var sceneMu sync.Mutex
		snapshot := func() string {
			sceneMu.Lock()
			defer sceneMu.Unlock()
			data, _ := json.Marshal(scene)
			return string(data)
		}
		establish := func() { send("SCENE_INIT", snapshot()) }
		scenario.Store(&establish)
		var incoming atomic.Int32
		defer peer.RemoveAllListeners("client-broadcast")
		var mode atomic.Value
		mode.Store("apply")
		_ = peer.On("client-broadcast", func(args ...any) {
			incoming.Add(1)
			if len(args) != 2 {
				t.Error("wire edit did not contain two binary attachments")
				return
			}
			sealed, wireOK := args[0].(*types.BytesBuffer)
			iv, ivOK := args[1].(*types.BytesBuffer)
			if !wireOK || !ivOK || iv.Len() != aead.NonceSize() {
				t.Error("wire edit did not use the expected AES-GCM envelope")
				return
			}
			plain, err := aead.Open(nil, iv.Bytes(), sealed.Bytes(), nil)
			if err != nil {
				t.Error("simulated browser could not authenticate the edit")
				return
			}
			var message map[string]json.RawMessage
			if json.Unmarshal(plain, &message) != nil || string(message["type"]) != `"SCENE_UPDATE"` {
				t.Error("wire edit did not use scene-update framing")
				return
			}
			var payload struct {
				Elements []agentroom.Element `json:"elements"`
			}
			if json.Unmarshal(message["payload"], &payload) != nil || len(payload.Elements) == 0 {
				t.Error("wire edit contained no patch")
				return
			}
			switch mode.Load().(string) {
			case "ignore":
				return
			case "echo":
				_ = peer.Emit("server-broadcast", room, types.NewBytesBuffer(sealed.Bytes()), types.NewBytesBuffer(iv.Bytes()))
				return
			case "old":
				send("SCENE_UPDATE", snapshot())
				return
			case "compete":
				for _, element := range payload.Elements {
					element["version"] = json.RawMessage("100")
					element["x"] = json.RawMessage("11")
				}
				data, _ := json.Marshal(payload.Elements)
				send("SCENE_UPDATE", string(data))
				return
			}

			sceneMu.Lock()
			for _, element := range payload.Elements {
				id := elementString(element, "id")
				if id == "unrelated" || id == "dead" || id == "right" {
					t.Error("wire patch contained an unchanged object")
				}
				i := slices.IndexFunc(scene, func(e agentroom.Element) bool { return elementString(e, "id") == id })
				if i < 0 {
					scene = append(scene, element)
				} else {
					scene[i] = element
				}
			}
			sceneMu.Unlock()
			send("SCENE_UPDATE", snapshot())
		})

		attempts := filepath.Join(dir, "legacy-attempts")
		if err := os.Mkdir(attempts, 0700); err != nil {
			t.Fatal(err)
		}
		batch := func(id string, expect map[string]string, ops string) string {
			t.Helper()
			path := filepath.Join(dir, id+".json")
			tokens, _ := json.Marshal(expect)
			text := `{"protocol":1,"id":"` + id + `","expect":` + string(tokens) + `,"ops":` + ops + `}`
			if err := os.WriteFile(path, []byte(text), 0600); err != nil {
				t.Fatal(err)
			}
			return path
		}
		const handshakeDeadline = "3s"
		const noReadbackDeadline = "650ms"
		applyWithin := func(input string, exit int, code string, preview bool, timeout string) legacyResult {
			t.Helper()
			args := []string{"scene", "apply", "--legacy", "--server", relay.URL, "--invite-file", invite,
				"--input", input, "--timeout", timeout}
			if preview {
				args = append(args, "--dry-run")
			} else {
				args = append(args, "--confirm", "peer", "--attempt-dir", attempts)
			}
			result, got := run(args...)
			if got != exit || result.Code != code {
				t.Fatalf("legacy apply exit=%d code=%s, want %d %s", got, result.Code, exit, code)
			}
			return result
		}
		apply := func(input string, exit int, code string, preview bool) legacyResult {
			t.Helper()
			return applyWithin(input, exit, code, preview, handshakeDeadline)
		}

		before := check(0, "OK", observe(invite, "2s")...)
		patch := batch("legacy-node", before.Tokens, `[
			{"op":"move","id":"left","x":40,"y":20},
			{"op":"rectangle","id":"node","x":100,"y":120,"width":80,"height":40}]`)
		preview := apply(patch, 0, "PREVIEW", true)
		files, err := os.ReadDir(attempts)
		if err != nil || len(files) != 0 || incoming.Load() != 0 {
			t.Fatal("legacy preview reserved or sent an edit")
		}
		observed := apply(patch, 0, "OBSERVED", false)
		newID := preview.Change.IDs["node"]
		if incoming.Load() != 1 || !observed.Attempted || observed.Request != "legacy-node" || observed.Peer == "" ||
			observed.Scope != "peer_observation" || observed.Receipt.ID != "" || observed.Revision != 0 ||
			newID == "" || !reflect.DeepEqual(observed.Change, preview.Change) {
			t.Fatal("observed edit did not match the preview or exceeded the peer-observation scope")
		}
		after := check(0, "OK", observe(invite, "2s")...)
		original, got := byID(t, before.Document), byID(t, after.Document)
		if !bytes.Equal(got[newID]["x"], []byte("100")) || !bytes.Equal(got["left"]["x"], []byte("40")) ||
			!bytes.Equal(original["left"]["future"], got["left"]["future"]) ||
			!referenceExists(got["left"], "edge", "arrow") || !referenceExists(got["edge"], "caption", "text") ||
			bindingTarget(got["edge"], "startBinding") != "left" || bindingTarget(got["edge"], "endBinding") != "right" ||
			bytes.Equal(original["edge"]["points"], got["edge"]["points"]) ||
			bytes.Equal(original["caption"]["x"], got["caption"]["x"]) ||
			!reflect.DeepEqual(original["unrelated"], got["unrelated"]) || !reflect.DeepEqual(original["dead"], got["dead"]) ||
			!reflect.DeepEqual(original["right"], got["right"]) {
			t.Fatal("peer canvas lost an original object, unknown field, label or directed binding")
		}

		stale := batch("legacy-stale", before.Tokens, `[{"op":"move","id":"left","x":45,"y":20}]`)
		deleted := batch("legacy-deleted", after.Tokens, `[{"op":"move","id":"dead","x":45,"y":20}]`)
		apply(stale, 5, "CONFLICT", false)
		missingDependency := make(map[string]string)
		for id, token := range after.Tokens {
			if id != "right" {
				missingDependency[id] = token
			}
		}
		apply(batch("legacy-missing-endpoint", missingDependency, `[{"op":"move","id":"left","x":45,"y":20}]`),
			5, "CONFLICT", false)
		apply(deleted, 5, "TOMBSTONED", false)
		unsupported := batch("legacy-delete", after.Tokens, `[{"op":"delete","id":"left"}]`)
		apply(unsupported, 3, "UNSUPPORTED_PROFILE", false)
		updateOnly := func() { send("SCENE_UPDATE", snapshot()) }
		scenario.Store(&updateOnly)
		apply(batch("legacy-unsynced", after.Tokens, `[{"op":"move","id":"left","x":45,"y":20}]`), 3, "UNSYNCED", false)
		incomplete := func() {
			send("SCENE_INIT", `[{"id":"missing-image","type":"image","index":"a0","fileId":"no-file","version":1,"versionNonce":9}]`)
		}
		scenario.Store(&incomplete)
		apply(batch("legacy-no-resource", nil, `[{"op":"rectangle","id":"safe","x":0,"y":0,"width":30,"height":30}]`),
			3, "RESOURCE_UNAVAILABLE", false)
		unknown := func() {
			send("SCENE_INIT", `[{"id":"future","type":"future-element","index":"a0","version":1,"versionNonce":9}]`)
		}
		scenario.Store(&unknown)
		apply(batch("legacy-unknown", nil, `[{"op":"rectangle","id":"safe","x":0,"y":0,"width":30,"height":30}]`),
			3, "UNSUPPORTED_PROFILE", false)
		badReferences := func() {
			send("SCENE_INIT", `[{"id":"bad","type":"rectangle","index":"a0","version":1,"versionNonce":9,"boundElements":{}}]`)
		}
		scenario.Store(&badReferences)
		apply(batch("legacy-malformed-closure", nil, `[{"op":"rectangle","id":"safe","x":0,"y":0,"width":30,"height":30}]`),
			2, "INVALID_INPUT", false)
		alone := writeInvite("legacy-apply-alone.invite", "#room=11111111222222223333,"+encodedKey, 0600)
		noPeer := batch("legacy-no-peer", nil, `[{"op":"rectangle","id":"safe","x":0,"y":0,"width":30,"height":30}]`)
		check(3, "UNSYNCED", "scene", "apply", "--legacy", "--server", relay.URL, "--invite-file", alone,
			"--input", noPeer, "--confirm", "peer", "--attempt-dir", attempts, "--timeout", handshakeDeadline)
		if incoming.Load() != 1 {
			t.Fatal("a rejected edit sent a frame")
		}
		scenario.Store(&establish)

		for _, outcome := range []string{"ignore", "echo", "old", "compete"} {
			mode.Store(outcome)
			id := "legacy-" + outcome
			input := batch(id, after.Tokens, `[{"op":"move","id":"left","x":50,"y":20}]`)
			previous := incoming.Load()
			exit, code := 6, "UNCONFIRMED"
			deadline := noReadbackDeadline
			if outcome == "compete" {
				exit, code = 5, "CONFLICT"
				deadline = handshakeDeadline
			}
			result := applyWithin(input, exit, code, false, deadline)
			if result.Request != id || !result.Attempted || incoming.Load() != previous+1 || result.Receipt.ID != "" {
				t.Fatal("legacy timeout or conflict did not preserve request identification and send exactly once")
			}
			retry := apply(input, 6, "UNCONFIRMED", false)
			if retry.Attempted || incoming.Load() != previous+1 {
				t.Fatal("a blind retry sent another frame")
			}
		}

		witnessOptions := socket.DefaultOptions()
		witnessOptions.SetAutoConnect(false)
		witnessOptions.SetReconnection(false)
		witnessOptions.SetTransports(types.NewSet(transports.WebSocket))
		witness := socket.NewManager(relay.URL, witnessOptions).Socket("/", witnessOptions)
		witnessReady := make(chan struct{}, 1)
		_ = witness.On("init-room", func(...any) { _ = witness.Emit("join-room", room) })
		_ = witness.On("room-user-change", func(...any) {
			select {
			case witnessReady <- struct{}{}:
			default:
			}
		})
		witness.Connect()
		defer witness.Disconnect()
		select {
		case <-witnessReady:
		case <-ctx.Done():
			t.Fatal("witness did not join")
		}
		sent := incoming.Load()
		apply(batch("legacy-multiple-peers", after.Tokens, `[{"op":"move","id":"left","x":50,"y":20}]`),
			3, "UNSUPPORTED_PROFILE", false)
		if incoming.Load() != sent {
			t.Fatal("legacy apply sent an edit without a single observed peer")
		}
	})

	t.Run("http_storage_asset_upload", func(t *testing.T) {
		var raster bytes.Buffer
		if err := jpeg.Encode(&raster, image.NewGray(image.Rect(0, 0, 2, 3)), nil); err != nil {
			t.Fatal(err)
		}
		jpegData := raster.Bytes()
		var otherRaster bytes.Buffer
		if err := jpeg.Encode(&otherRaster, image.NewGray(image.Rect(0, 0, 1, 1)), nil); err != nil {
			t.Fatal(err)
		}
		otherJPEGURL := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(otherRaster.Bytes())
		var seed struct {
			Files map[string]struct {
				URL string `json:"dataURL"`
			}
		}
		if err := json.Unmarshal(fileBytes(t, "testdata/core-render.excalidraw"), &seed); err != nil {
			t.Fatal(err)
		}
		pngURL := seed.Files["owned-checker"].URL
		pngData, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(pngURL, "data:image/png;base64,"))
		if err != nil || len(pngData) == 0 {
			t.Fatal("fixed PNG seed is invalid")
		}
		wrongKey := append([]byte(nil), key...)
		wrongKey[0] ^= 1
		wrongBlock, _ := aes.NewCipher(wrongKey)
		wrongAEAD, _ := cipher.NewGCM(wrongBlock)
		const originalID = "original-preserved"
		metadata := func(id string) string {
			return `{"id":"` + id + `","mimeType":"image/png","created":12345,"lastRetrieved":12346}`
		}

		var mode atomic.Value
		mode.Store("store")
		var puts, gets, escaped atomic.Int32
		var storageMu sync.Mutex
		originalFile := legacyHTTPFile(t, aead, metadata(originalID), pngURL)
		files := map[string][]byte{originalID: originalFile}
		outside := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			escaped.Add(1)
			w.WriteHeader(http.StatusNotFound)
		}))
		defer outside.Close()
		storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			const prefix = "/api/v2/files/"
			id, valid := strings.CutPrefix(r.URL.Path, prefix)
			if !valid || id == "" || strings.Contains(id, "/") || r.URL.RawQuery != "" ||
				r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" ||
				strings.Contains(r.RequestURI, encodedKey) {
				t.Error("unexpected upload request shape or leaked credential")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			behavior := mode.Load().(string)
			if r.Method == http.MethodGet {
				gets.Add(1)
				switch behavior {
				case "occupied":
					_, _ = w.Write(originalFile)
					return
				case "redirect-get":
					http.Redirect(w, r, outside.URL+"/redirected-get", http.StatusFound)
					return
				}
				storageMu.Lock()
				data := files[id]
				storageMu.Unlock()
				if data == nil {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.Header().Set("Content-Type", "application/octet-stream")
				_, _ = w.Write(data)
				return
			}
			if r.Method != http.MethodPut || id == originalID || r.Header.Get("Content-Type") != "application/octet-stream" {
				t.Error("upload attempted to overwrite the original or used unsupported HTTP framing")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			puts.Add(1)
			if _, err := hex.DecodeString(id); err != nil || len(id) != 40 {
				t.Error("upload did not use a fresh 20-byte identifier")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if behavior == "redirect-put" {
				http.Redirect(w, r, outside.URL+"/redirected-put", http.StatusTemporaryRedirect)
				return
			}
			wire, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
			if err != nil {
				t.Error("unable to read the upload envelope")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			decoded, mime, err := fixtureUploadedImage(aead, id, wire)
			if err != nil || (mime == "image/jpeg" && !bytes.Equal(decoded, jpegData)) ||
				(mime == "image/png" && !bytes.Equal(decoded, pngData)) {
				t.Errorf("upload did not match the pinned wire and fixture bytes: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			switch behavior {
			case "mismatch":
				wire = legacyHTTPFile(t, aead, metadata(id), pngURL)
			case "byte-mismatch":
				wire = legacyHTTPFile(t, aead, strings.Replace(metadata(id), "image/png", "image/jpeg", 1), otherJPEGURL)
			case "wrong-key":
				wire = legacyHTTPFile(t, wrongAEAD, metadata(id), pngURL)
			case "missing-readback":
				wire = nil
			}
			storageMu.Lock()
			if files[id] != nil {
				t.Error("upload reused an occupied file ID")
			}
			files[id] = wire
			storageMu.Unlock()
			if behavior == "disconnect" {
				conn, _, err := w.(http.Hijacker).Hijack()
				if err == nil {
					_ = conn.Close()
				} else {
					t.Errorf("close simulated PUT reply: %v", err)
				}
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"id": id})
		}))
		defer storage.Close()

		var current atomic.Value
		current.Store(`[{"id":"legacy-original","type":"image","fileId":"original-preserved","status":"saved","index":"a0",
			"version":1,"versionNonce":42,"future":{"integer":9007199254740993}}]`)
		establish := func() { send("SCENE_INIT", current.Load().(string)) }
		scenario.Store(&establish)
		inputJPEG := filepath.Join(dir, "upload.jpg")
		inputPNG := filepath.Join(dir, "upload.png")
		if err := os.WriteFile(inputJPEG, jpegData, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(inputPNG, pngData, 0600); err != nil {
			t.Fatal(err)
		}
		attempts := filepath.Join(dir, "upload-attempts")
		if err := os.Mkdir(attempts, 0700); err != nil {
			t.Fatal(err)
		}
		upload := func(request, input, origin string, wantExit int, code string) legacyResult {
			t.Helper()
			got, exit := run("asset", "add", "--legacy", "--server", relay.URL, "--invite-file", invite,
				"--storage-origin", origin, "--id", request, "--input", input,
				"--confirm", "storage", "--attempt-dir", attempts)
			if exit != wantExit || got.Code != code || got.Request != request {
				t.Fatalf("legacy upload exit=%d code=%s request=%s, want %d %s %s", exit, got.Code, got.Request, wantExit, code, request)
			}
			return got
		}

		jpegUpload := upload("upload-file", inputJPEG, storage.URL, 0, "VERIFIED")
		pngUpload := upload("upload-png", inputPNG, storage.URL, 0, "VERIFIED")
		for i, asset := range []legacyResult{jpegUpload, pngUpload} {
			expected := [][]byte{jpegData, pngData}[i]
			expectedMIME := []string{"image/jpeg", "image/png"}[i]
			sum := sha256.Sum256(expected)
			if !asset.Attempted || asset.Stored != "verified" || len(asset.ID) != 40 || asset.MIME != expectedMIME ||
				asset.Bytes != len(expected) || asset.Digest != hex.EncodeToString(sum[:]) || asset.Receipt.ID != "" {
				t.Fatal("verified upload did not report the authenticated original bytes")
			}
		}
		if jpegUpload.ID == pngUpload.ID || puts.Load() != 2 {
			t.Fatal("uploads did not use distinct IDs and one PUT per attempt")
		}
		replayed := upload("upload-file", inputPNG, storage.URL, 6, "UNCONFIRMED")
		if replayed.Attempted || replayed.ID != "" || puts.Load() != 2 {
			t.Fatal("reusing an upload request allowed a new write")
		}

		for _, tc := range []struct {
			mode, code string
			exit       int
			put        bool
		}{
			{"occupied", "CONFLICT", 5, false},
			{"redirect-get", "UNSUPPORTED_PROFILE", 3, false},
			{"redirect-put", "UNSUPPORTED_PROFILE", 3, true},
			{"mismatch", "CONFLICT", 5, true},
			{"byte-mismatch", "CONFLICT", 5, true},
			{"wrong-key", "KEY_REJECTED", 4, true},
			{"missing-readback", "UNCONFIRMED", 6, true},
			{"disconnect", "UNCONFIRMED", 6, true},
		} {
			mode.Store(tc.mode)
			before := puts.Load()
			result := upload(tc.mode, inputJPEG, storage.URL, tc.exit, tc.code)
			want := before
			if tc.put {
				want++
			}
			if result.Attempted != tc.put || result.ID != "" || result.Stored != "" || puts.Load() != want {
				t.Fatalf("%s issued an extra PUT or made an unverified resource available", tc.mode)
			}
			if retry := upload(tc.mode, inputJPEG, storage.URL, 6, "UNCONFIRMED"); retry.Attempted || puts.Load() != want {
				t.Fatalf("%s could be blindly replayed", tc.mode)
			}
		}
		mode.Store("store")
		beforeGets, beforePuts := gets.Load(), puts.Load()
		upload("invalid-origin", inputJPEG, storage.URL+"/api/v2", 2, "INVALID_INPUT")
		oversized := filepath.Join(dir, "oversized-upload.jpg")
		if err := os.WriteFile(oversized, make([]byte, 3<<20), 0600); err != nil {
			t.Fatal(err)
		}
		upload("oversized-input", oversized, storage.URL, 7, "LIMIT_EXCEEDED")
		if gets.Load() != beforeGets || puts.Load() != beforePuts || escaped.Load() != 0 {
			t.Fatal("an invalid target, oversized file or redirect issued an unexpected storage request")
		}
		claims, err := os.ReadDir(attempts)
		if err != nil {
			t.Fatal(err)
		}
		var savedClaim bool
		for _, claim := range claims {
			if strings.HasPrefix(claim.Name(), "legacy-upload-") {
				data := fileBytes(t, filepath.Join(attempts, claim.Name()))
				text := string(data)
				if strings.Contains(text, encodedKey) {
					t.Fatal("upload claim stored the room key")
				}
				if strings.Contains(text, jpegUpload.ID) && strings.Contains(text, jpegUpload.Digest) {
					savedClaim = true
				}
			}
		}
		if !savedClaim {
			t.Fatal("upload marker did not preserve the private resource and digest evidence")
		}

		var sceneFrames atomic.Int32
		var ignoreImage atomic.Bool
		defer peer.RemoveAllListeners("client-broadcast")
		_ = peer.On("client-broadcast", func(args ...any) {
			sceneFrames.Add(1)
			if ignoreImage.Load() {
				return
			}
			var patch struct {
				Type    string
				Payload struct{ Elements []agentroom.Element }
			}
			iv := args[1].(*types.BytesBuffer).Bytes()
			sealed := args[0].(*types.BytesBuffer).Bytes()
			plain, err := aead.Open(nil, iv, sealed, nil)
			if err != nil || json.Unmarshal(plain, &patch) != nil || patch.Type != "SCENE_UPDATE" || len(patch.Payload.Elements) != 1 {
				t.Error("invalid observed image scene update")
				return
			}
			image := patch.Payload.Elements[0]
			if elementString(image, "fileId") != jpegUpload.ID || elementString(image, "status") != "saved" ||
				elementString(image, "type") != "image" {
				t.Error("scene update did not contain the verified image reference")
				return
			}
			var elements []agentroom.Element
			if json.Unmarshal([]byte(current.Load().(string)), &elements) != nil {
				t.Error("could not read simulated peer scene")
				return
			}
			merged, _ := json.Marshal(append(elements, image))
			current.Store(string(merged))
			send("SCENE_UPDATE", string(merged))
		})
		beforeScene := check(0, "OK", observe(invite, "2s")...)
		place := func(request, id string, expectExit int, code string) legacyResult {
			t.Helper()
			batch, err := json.Marshal(map[string]any{
				"protocol": 1, "id": request,
				"ops": []map[string]any{{"op": "image", "id": "picture", "x": 100, "y": 125, "width": 20, "height": 30, "fileId": id}},
			})
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, request+".json")
			if err := os.WriteFile(path, batch, 0600); err != nil {
				t.Fatal(err)
			}
			timeout := "3s"
			if code == "UNCONFIRMED" {
				timeout = "650ms"
			}
			got, exit := run("scene", "apply", "--legacy", "--server", relay.URL, "--invite-file", invite, "--input", path,
				"--storage-origin", storage.URL, "--confirm", "peer", "--attempt-dir", attempts, "--timeout", timeout)
			if exit != expectExit || got.Code != code {
				t.Fatalf("image placement exit=%d code=%s, want %d %s", exit, got.Code, expectExit, code)
			}
			return got
		}
		place("place-missing", "missing-file", 3, "RESOURCE_UNAVAILABLE")
		if sceneFrames.Load() != 0 {
			t.Fatal("an unverified image reference reached the room")
		}
		observed := place("place-jpeg", jpegUpload.ID, 0, "OBSERVED")
		afterScene := check(0, "OK", observe(invite, "2s")...)
		before, after := byID(t, beforeScene.Document), byID(t, afterScene.Document)
		imageID := observed.Change.IDs["picture"]
		if !observed.Attempted || observed.Receipt.ID != "" || observed.Scope != "peer_observation" ||
			sceneFrames.Load() != 1 || imageID == "" || elementString(after[imageID], "fileId") != jpegUpload.ID ||
			!reflect.DeepEqual(before["legacy-original"], after["legacy-original"]) {
			t.Fatal("image placement failed observation or changed the original drawing")
		}
		for fileID, expected := range map[string][]byte{originalID: pngData, jpegUpload.ID: jpegData} {
			output := filepath.Join(dir, fileID+".download")
			check(0, "OK", "asset", "get", "--legacy", "--server", relay.URL, "--invite-file", invite,
				"--storage-origin", storage.URL, "--id", fileID, "--output", output)
			if !bytes.Equal(fileBytes(t, output), expected) {
				t.Fatal("the original or newly placed image changed in storage")
			}
		}
		ignoreImage.Store(true)
		lost := place("place-unobserved", pngUpload.ID, 6, "UNCONFIRMED")
		if !lost.Attempted || lost.Request != "place-unobserved" || sceneFrames.Load() != 2 {
			t.Fatal("verified storage bytes were mistaken for observing a scene reference")
		}
		afterTimeout := check(0, "OK", observe(invite, "2s")...)
		if !reflect.DeepEqual(afterTimeout.Document, afterScene.Document) {
			t.Fatal("unobserved fixture edit unexpectedly changed the peer's canvas")
		}

	})

	t.Run("archive_verified_scene", func(t *testing.T) {
		var applicationWrites atomic.Int32
		_ = peer.On("client-broadcast", func(...any) { applicationWrites.Add(1) })
		defer peer.RemoveAllListeners("client-broadcast")
		beforeRelayWrites := relayWrites.Load()
		const pngBase64 = "iVBORw0KGgoAAAANSUhEUgAAAAIAAAADCAAAAACcgYFdAAAAEUlEQVR4nGNg4GVgF2HgkwYAAQ4AUk1OUloAAAAASUVORK5CYII="
		original, err := base64.StdEncoding.DecodeString(pngBase64)
		if err != nil || len(original) != 74 {
			t.Fatal("invalid synthetic archive image")
		}
		const scene = `[{"id":"native.image","index":"a0","type":"image","version":1,"versionNonce":11,
			"status":"saved","fileId":"archive-png","x":10,"y":20,"width":60,"height":90},
			{"id":"native-node","index":"a1","type":"rectangle","version":2,"versionNonce":12,
			"boundElements":[{"id":"native-label","type":"text","future":true}],"future":{"exact":9007199254740993}},
			{"id":"native-label","index":"a2","type":"text","version":1,"versionNonce":13,"containerId":"native-node","text":"Original label"},
			{"id":"native-deleted","index":"a3","type":"image","version":3,"versionNonce":14,"isDeleted":true,
			"fileId":"historical-missing","future":{"keep":true}},
			{"id":"native-copy","index":"a4","type":"image","version":1,"versionNonce":15,"fileId":"archive-png"},
			{"id":"native-jpeg","index":"a5","type":"image","version":1,"versionNonce":16,"fileId":"archive-jpeg"}]`
		init := func() { send("SCENE_INIT", scene) }
		scenario.Store(&init)
		changed := func() { send("SCENE_INIT", strings.Replace(scene, `"x":10`, `"x":12`, 1)) }
		var jpg bytes.Buffer
		if err := jpeg.Encode(&jpg, image.NewGray(image.Rect(0, 0, 2, 3)), nil); err != nil {
			t.Fatal(err)
		}
		jpegWire := legacyHTTPFile(t, aead, `{"id":"archive-jpeg","mimeType":"image/jpeg","created":54321}`,
			"data:image/jpeg;base64,"+base64.StdEncoding.EncodeToString(jpg.Bytes()))
		wire := legacyHTTPFile(t, aead, `{"id":"archive-png","mimeType":"image/png","created":12345,"lastRetrieved":12346,
			"future":{"exact":9007199254740993},"dataUrl":"https://example.invalid/alias"}`,
			"data:image/png;base64,"+pngBase64)
		unreadable := bytes.Clone(wire)
		unreadable[len(unreadable)-1] ^= 1
		var mode atomic.Value
		mode.Store("stable")
		var gets atomic.Int32
		storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gets.Add(1)
			if r.Method != http.MethodGet ||
				(r.URL.Path != "/api/v2/files/archive-png" && r.URL.Path != "/api/v2/files/archive-jpeg") ||
				r.Header.Get("Authorization") != "" || r.URL.RawQuery != "" {
				t.Error("unexpected archive storage request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if r.URL.Path == "/api/v2/files/archive-jpeg" {
				_, _ = w.Write(jpegWire)
				return
			}
			switch mode.Load().(string) {
			case "missing":
				w.WriteHeader(http.StatusNotFound)
				return
			case "unreadable":
				_, _ = w.Write(unreadable)
				return
			case "over-limit":
				w.WriteHeader(http.StatusRequestEntityTooLarge)
				return
			case "changed":
				scenario.Store(&changed)
			}
			_, _ = w.Write(wire)
		}))
		defer storage.Close()
		first := check(0, "OK", observe(invite, "2s")...)
		second := check(0, "OK", observe(invite, "2s")...)
		if !reflect.DeepEqual(first.Document, second.Document) || !reflect.DeepEqual(first.Tokens, second.Tokens) {
			t.Fatal("archive fixture observations differ")
		}
		asset := filepath.Join(dir, "archive-png")
		got := check(0, "OK", "asset", "get", "--legacy", "--server", relay.URL, "--invite-file", invite,
			"--storage-origin", storage.URL, "--id", "archive-png", "--output", asset)
		if got.Bytes != len(original) || !bytes.Equal(fileBytes(t, asset), original) {
			t.Fatal("archive fixture bytes changed")
		}
		export := func(exit int, code, credential, origin, output string) legacyResult {
			t.Helper()
			args := []string{"scene", "export", "--legacy", "--server", relay.URL, "--invite-file", credential,
				"--output", output, "--timeout", "2s"}
			if origin != "" {
				args = append(args, "--storage-origin", origin)
			}
			return check(exit, code, args...)
		}
		output := filepath.Join(dir, "legacy-archive.excalidraw")
		beforeGets := gets.Load()
		archived := export(0, "OK", invite, storage.URL, output)
		archiveBytes := fileBytes(t, output)
		doc, err := agentroom.ReadDocument(archiveBytes)
		if err != nil || archived.Digest != agentroom.AssetID(archiveBytes) || gets.Load()-beforeGets != 2 ||
			archived.ElementDigest != agentroom.AssetID(first.Document["elements"]) ||
			archived.ElementDigest != archived.RecheckedDigest ||
			!reflect.DeepEqual(first.Document["elements"], doc["elements"]) {
			t.Fatal("archive did not preserve ordered elements or fetch each live file once")
		}
		var files map[string]agentroom.Element
		if err := json.Unmarshal(doc["files"], &files); err != nil || len(files) != 2 ||
			string(files["archive-png"]["created"]) != "12345" || string(files["archive-png"]["lastRetrieved"]) != "12346" ||
			string(files["archive-png"]["future"]) != `{"exact":9007199254740993}` || files["archive-png"]["dataUrl"] != nil {
			t.Fatal("archive lost authenticated file metadata or accepted a data URL alias")
		}
		pngRead, err := doc.Asset("archive-png")
		if err != nil || !bytes.Equal(pngRead, original) {
			t.Fatal("archive changed the PNG bytes")
		}
		jpegRead, err := doc.Asset("archive-jpeg")
		if err != nil || !bytes.Equal(jpegRead, jpg.Bytes()) {
			t.Fatal("archive changed the JPEG bytes")
		}

		operator := writeInvite("archive-operator", strings.Repeat("V", 43), 0600)
		strictApp := server.New(config.Config{AgentRoomCreateToken: strings.Repeat("V", 43), StaticDir: t.TempDir()})
		defer func() { _ = strictApp.Close() }()
		strict := httptest.NewServer(strictApp.Handler)
		defer strict.Close()
		strictInvite := filepath.Join(dir, "archive-strict.invite")
		check(0, "OK", "room", "create", "--server", strict.URL, "--create-token-file", operator,
			"--invite-out", strictInvite, "--seed", output)
		readBack := check(0, "OK", "scene", "list", "--server", strict.URL, "--invite-file", strictInvite)
		if readBack.Revision != 1 || !reflect.DeepEqual(readBack.Document, doc) {
			t.Fatal("strict seed did not preserve the complete archive")
		}
		strictPNG := filepath.Join(dir, "strict-archive-png")
		check(0, "OK", "asset", "get", "--server", strict.URL, "--invite-file", strictInvite,
			"--id", "archive-png", "--output", strictPNG)
		if !bytes.Equal(fileBytes(t, strictPNG), original) {
			t.Fatal("strict room did not retain the original PNG")
		}

		assertAbsent := func(path string) {
			t.Helper()
			matches, err := filepath.Glob(filepath.Join(dir, ".agent-export-*"))
			if err != nil || len(matches) != 0 {
				t.Fatal("archive left a partial artifact")
			}
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("failed archive published an output")
			}
		}
		for _, failure := range []struct {
			mode, code string
			exit       int
		}{
			{"missing", "RESOURCE_UNAVAILABLE", 3},
			{"unreadable", "KEY_REJECTED", 4},
			{"over-limit", "LIMIT_EXCEEDED", 7},
			{"changed", "CONFLICT", 5},
		} {
			scenario.Store(&init)
			mode.Store(failure.mode)
			path := filepath.Join(dir, "archive-"+failure.mode+".excalidraw")
			got := export(failure.exit, failure.code, invite, storage.URL, path)
			if failure.mode == "changed" && (got.ArchiveState != "scene_changed" ||
				got.ElementDigest != archived.ElementDigest || got.RecheckedDigest == "" || got.ElementDigest == got.RecheckedDigest) {
				t.Fatal("archive did not identify the mismatching scene fingerprints")
			}
			assertAbsent(path)
		}
		scenario.Store(&init)
		mode.Store("stable")
		noOrigin := filepath.Join(dir, "archive-no-origin.excalidraw")
		export(3, "UNSUPPORTED_PROFILE", invite, "", noOrigin)
		assertAbsent(noOrigin)
		noFileID := func() { send("SCENE_INIT", `[{"id":"no-file","type":"image","version":1,"versionNonce":16}]`) }
		scenario.Store(&noFileID)
		beforeGets = gets.Load()
		missingID := filepath.Join(dir, "archive-no-file-id.excalidraw")
		export(3, "RESOURCE_UNAVAILABLE", invite, storage.URL, missingID)
		assertAbsent(missingID)
		if gets.Load() != beforeGets {
			t.Fatal("an absent image reference reached storage")
		}
		large := func() {
			send("SCENE_INIT", `[{"id":"large-native","type":"rectangle","version":1,"versionNonce":17,"future":"`+
				strings.Repeat("x", agentroom.MaxBody)+`"}]`)
		}
		scenario.Store(&large)
		oversized := filepath.Join(dir, "archive-too-big-for-seed.excalidraw")
		export(7, "LIMIT_EXCEEDED", invite, "", oversized)
		assertAbsent(oversized)
		scenario.Store(&init)
		wrong := bytes.Clone(key)
		wrong[0] ^= 1
		wrongInvite := writeInvite("archive-wrong-key.invite", "#room="+room+","+base64.RawURLEncoding.EncodeToString(wrong), 0600)
		badKey := filepath.Join(dir, "archive-wrong-key.excalidraw")
		export(4, "KEY_REJECTED", wrongInvite, storage.URL, badKey)
		assertAbsent(badKey)
		beforeGets = gets.Load()
		export(5, "CONFLICT", invite, storage.URL, output)
		if gets.Load() != beforeGets || !bytes.Equal(fileBytes(t, output), archiveBytes) {
			t.Fatal("existing output did not block archive overwrite")
		}
		after := check(0, "OK", observe(invite, "2s")...)
		if !reflect.DeepEqual(first.Document, after.Document) || !reflect.DeepEqual(first.Tokens, after.Tokens) ||
			applicationWrites.Load() != 0 || relayWrites.Load() != beforeRelayWrites {
			t.Fatal("archive changed the original room or used a write")
		}
		t.Logf("archive and strict seed retained native elements, PNG %d bytes, JPEG %d bytes; legacy application writes=%d",
			len(pngRead), len(jpegRead), applicationWrites.Load())
	})

	t.Run("http_storage_asset_readback", func(t *testing.T) {
		var escaped atomic.Int32
		outside := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			escaped.Add(1)
			w.WriteHeader(http.StatusNotFound)
		}))
		defer outside.Close()
		scene := func() {
			send("SCENE_INIT", `[{"id":"native-image","type":"image","version":1,"versionNonce":18,
				"fileId":"owned-checker","status":"saved","future":{"preserve":9007199254740993},
				"link":"`+outside.URL+`/from-drawing"},
				{"id":"jpeg","type":"image","version":1,"versionNonce":19,"fileId":"jpeg-file"},
				{"id":"missing","type":"image","version":1,"versionNonce":20,"fileId":"missing-file"},
				{"id":"locked","type":"image","version":1,"versionNonce":21,"fileId":"wrong-key-file"},
				{"id":"malformed","type":"image","version":1,"versionNonce":22,"fileId":"malformed-envelope"},
				{"id":"metadata-mismatch","type":"image","version":1,"versionNonce":23,"fileId":"metadata-mismatch"},
				{"id":"mime-mismatch","type":"image","version":1,"versionNonce":24,"fileId":"mime-mismatch"},
				{"id":"body-limit","type":"image","version":1,"versionNonce":25,"fileId":"body-limit"},
				{"id":"inflate-limit","type":"image","version":1,"versionNonce":26,"fileId":"inflate-limit"},
				{"id":"redirect","type":"image","version":1,"versionNonce":27,"fileId":"redirect"},
				{"id":"unsafe-path","type":"image","version":1,"versionNonce":28,"fileId":"../escape"},
				{"id":"tombstone","type":"image","version":2,"versionNonce":29,"fileId":"tombstone-file","isDeleted":true}]`)
		}
		scenario.Store(&scene)
		var seed struct {
			Files map[string]struct {
				URL string `json:"dataURL"`
			}
		}
		if err := json.Unmarshal(fileBytes(t, "testdata/core-render.excalidraw"), &seed); err != nil {
			t.Fatal(err)
		}
		dataURL := seed.Files["owned-checker"].URL
		original, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(dataURL, "data:image/png;base64,"))
		if err != nil || len(original) == 0 {
			t.Fatal("fixed PNG seed is invalid")
		}
		var baselineJPEG bytes.Buffer
		if err := jpeg.Encode(&baselineJPEG, image.NewGray(image.Rect(0, 0, 2, 3)), nil); err != nil {
			t.Fatal(err)
		}
		jpegURL := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(baselineJPEG.Bytes())
		metadata := func(id, mime string) string {
			return `{"id":"` + id + `","mimeType":"` + mime + `","created":12345,"lastRetrieved":12346}`
		}
		wrongKey := append([]byte(nil), key...)
		wrongKey[0] ^= 1
		wrongBlock, err := aes.NewCipher(wrongKey)
		if err != nil {
			t.Fatal(err)
		}
		wrongAEAD, err := cipher.NewGCM(wrongBlock)
		if err != nil {
			t.Fatal(err)
		}
		files := map[string][]byte{
			"owned-checker":      legacyHTTPFile(t, aead, metadata("owned-checker", "image/png"), dataURL),
			"jpeg-file":          legacyHTTPFile(t, aead, metadata("jpeg-file", "image/jpeg"), jpegURL),
			"wrong-key-file":     legacyHTTPFile(t, wrongAEAD, metadata("wrong-key-file", "image/png"), dataURL),
			"malformed-envelope": {0, 0, 0, 1, 255, 255, 255, 255},
			"metadata-mismatch":  legacyHTTPFile(t, aead, `{"id":"other-id","ID":"metadata-mismatch","mimeType":"image/png"}`, dataURL),
			"mime-mismatch": legacyHTTPFile(t, aead, metadata("mime-mismatch", "image/jpeg"),
				"data:image/jpeg;base64,"+base64.StdEncoding.EncodeToString(original)),
			"inflate-limit": legacyHTTPFile(t, aead, metadata("inflate-limit", "image/png"),
				"data:image/png;base64,"+strings.Repeat("A", 4<<20)),
		}
		var gets atomic.Int32
		storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gets.Add(1)
			id, hasPrefix := strings.CutPrefix(r.URL.Path, "/api/v2/files/")
			if r.Method != http.MethodGet || !hasPrefix || r.URL.RawQuery != "" ||
				r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Referer") != "" ||
				strings.Contains(r.RequestURI, encodedKey) {
				t.Error("unexpected storage request shape")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			switch id {
			case "missing-file":
				w.WriteHeader(http.StatusNotFound)
			case "redirect":
				http.Redirect(w, r, outside.URL+"/from-redirect", http.StatusFound)
			case "body-limit":
				w.WriteHeader(http.StatusOK)
				w.(http.Flusher).Flush()
				_, _ = io.WriteString(w, strings.Repeat("x", (4<<20)+1))
			default:
				data, ok := files[id]
				if !ok {
					t.Error("unreferenced or unsafe storage ID reached HTTP")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				_, _ = w.Write(data)
			}
		}))
		defer storage.Close()
		listed := check(0, "OK", observe(invite, "2s")...)
		byID := byID(t, listed.Document)
		if !slices.Contains(listed.Missing, "owned-checker") || listed.AssetState != "unavailable" ||
			string(listed.Document["files"]) != "{}" || string(byID["native-image"]["future"]) != `{"preserve":9007199254740993}` ||
			string(byID["tombstone"]["isDeleted"]) != "true" || gets.Load() != 0 {
			t.Fatal("unconfigured legacy observation changed the image or claimed its bytes")
		}
		getAsset := func(want int, code, origin, id, output string) legacyResult {
			t.Helper()
			args := []string{"asset", "get", "--legacy", "--server", relay.URL, "--invite-file", invite,
				"--id", id, "--output", output}
			if origin != "" {
				args = append(args, "--storage-origin", origin)
			}
			result, exit := run(args...)
			if exit != want || result.Code != code {
				t.Fatalf("legacy HTTP asset exit=%d code=%s, want %d %s", exit, result.Code, want, code)
			}
			return result
		}
		for _, file := range []struct {
			id, mime string
			data     []byte
		}{
			{"owned-checker", "image/png", original},
			{"jpeg-file", "image/jpeg", baselineJPEG.Bytes()},
		} {
			output := filepath.Join(dir, file.id+".asset")
			got := getAsset(0, "OK", storage.URL, file.id, output)
			sum := sha256.Sum256(file.data)
			if got.ID != file.id || got.MIME != file.mime || got.Digest != hex.EncodeToString(sum[:]) ||
				got.Bytes != len(file.data) || !bytes.Equal(fileBytes(t, output), file.data) {
				t.Fatal("legacy HTTP storage did not return the original file bytes and metadata")
			}
		}
		for _, tc := range []struct {
			name, id, origin, code string
			exit                   int
			get                    bool
		}{
			{"without-opt-in", "owned-checker", "", "UNSUPPORTED_PROFILE", 3, false},
			{"unreferenced", "unreferenced-file", storage.URL, "RESOURCE_UNAVAILABLE", 3, false},
			{"tombstone", "tombstone-file", storage.URL, "RESOURCE_UNAVAILABLE", 3, false},
			{"unsafe-id", "../escape", storage.URL, "INVALID_INPUT", 2, false},
			{"non-origin", "owned-checker", storage.URL + "/wrong-path", "INVALID_INPUT", 2, false},
			{"missing", "missing-file", storage.URL, "RESOURCE_UNAVAILABLE", 3, true},
			{"wrong-key", "wrong-key-file", storage.URL, "KEY_REJECTED", 4, true},
			{"malformed", "malformed-envelope", storage.URL, "INVALID_INPUT", 2, true},
			{"wrong-metadata-id", "metadata-mismatch", storage.URL, "CONFLICT", 5, true},
			{"wrong-mime", "mime-mismatch", storage.URL, "INVALID_INPUT", 2, true},
			{"overlarge-http", "body-limit", storage.URL, "LIMIT_EXCEEDED", 7, true},
			{"overlarge-inflated", "inflate-limit", storage.URL, "LIMIT_EXCEEDED", 7, true},
			{"redirect", "redirect", storage.URL, "UNSUPPORTED_PROFILE", 3, true},
		} {
			before := gets.Load()
			output := filepath.Join(dir, tc.name+".asset")
			getAsset(tc.exit, tc.code, tc.origin, tc.id, output)
			wantGets := before
			if tc.get {
				wantGets++
			}
			if _, err := os.Stat(output); !errors.Is(err, os.ErrNotExist) || gets.Load() != wantGets {
				t.Fatalf("%s did not fail without publishing an output or making unexpected requests", tc.name)
			}
		}
		after := check(0, "OK", observe(invite, "2s")...)
		if !reflect.DeepEqual(after.Document, listed.Document) || escaped.Load() != 0 {
			t.Fatal("asset read changed the scene or followed an untrusted URL")
		}
	})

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

func legacyHTTPFile(t *testing.T, aead cipher.AEAD, metadata, dataURL string) []byte {
	t.Helper()
	pack := func(chunks ...[]byte) []byte {
		frame := binary.BigEndian.AppendUint32(nil, 1)
		for _, chunk := range chunks {
			frame = binary.BigEndian.AppendUint32(frame, uint32(len(chunk)))
			frame = append(frame, chunk...)
		}
		return frame
	}
	var compressed bytes.Buffer
	w := zlib.NewWriter(&compressed)
	if _, err := w.Write(pack([]byte(metadata), []byte(dataURL))); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	iv := make([]byte, aead.NonceSize())
	_, _ = rand.Read(iv)
	return pack([]byte(`{"version":2,"compression":"pako@1","encryption":"AES-GCM"}`), iv,
		aead.Seal(nil, iv, compressed.Bytes(), nil))
}

// fixtureUploadedImage decodes the fixed public framing independently of the
// production upload and download helpers.
func fixtureUploadedImage(aead cipher.AEAD, id string, wire []byte) ([]byte, string, error) {
	split := func(data []byte, n int) ([][]byte, error) {
		source := bytes.NewReader(data)
		var version uint32
		if binary.Read(source, binary.BigEndian, &version) != nil || version != 1 {
			return nil, fmt.Errorf("invalid frame version")
		}
		chunks := make([][]byte, n)
		for i := range chunks {
			var length uint32
			if binary.Read(source, binary.BigEndian, &length) != nil || int64(length) > int64(source.Len()) {
				return nil, fmt.Errorf("invalid frame length")
			}
			chunks[i] = make([]byte, length)
			if _, err := io.ReadFull(source, chunks[i]); err != nil {
				return nil, err
			}
		}
		if source.Len() != 0 {
			return nil, fmt.Errorf("extra frame content")
		}
		return chunks, nil
	}
	outer, err := split(wire, 3)
	if err != nil {
		return nil, "", err
	}
	if string(outer[0]) != `{"version":2,"compression":"pako@1","encryption":"AES-GCM"}` ||
		len(outer[1]) != aead.NonceSize() {
		return nil, "", fmt.Errorf("unexpected file encoding")
	}
	compressed, err := aead.Open(nil, outer[1], outer[2], nil)
	if err != nil {
		return nil, "", err
	}
	reader, err := zlib.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = reader.Close() }()
	plain, err := io.ReadAll(io.LimitReader(reader, 4<<20))
	if err != nil {
		return nil, "", err
	}
	inner, err := split(plain, 2)
	if err != nil {
		return nil, "", err
	}
	var metadata struct {
		ID            string `json:"id"`
		MIME          string `json:"mimeType"`
		Created       int64  `json:"created"`
		LastRetrieved int64  `json:"lastRetrieved"`
	}
	if err := json.Unmarshal(inner[0], &metadata); err != nil {
		return nil, "", err
	}
	if metadata.ID != id || (metadata.MIME != "image/jpeg" && metadata.MIME != "image/png") ||
		metadata.Created <= 0 || metadata.LastRetrieved != metadata.Created {
		return nil, "", fmt.Errorf("invalid browser file metadata")
	}
	encoded, ok := strings.CutPrefix(string(inner[1]), "data:"+metadata.MIME+";base64,")
	if !ok {
		return nil, "", fmt.Errorf("invalid browser data URL")
	}
	data, err := base64.StdEncoding.Strict().DecodeString(encoded)
	return data, metadata.MIME, err
}
