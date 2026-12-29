package main

import (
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
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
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
		ID          string   `json:"id"`
		MIME        string   `json:"mime_type"`
		Digest      string   `json:"sha256"`
		Bytes       int      `json:"bytes"`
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
