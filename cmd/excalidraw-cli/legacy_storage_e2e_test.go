package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
	"github.com/alswl/excalidraw-room-go/pkg/config"
	"github.com/alswl/excalidraw-room-go/pkg/server"
)

func TestLegacyStoredSceneCLI(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 55*time.Second)
	defer cancel()
	bin := filepath.Join(dir, "excalidraw-cli")
	commit := buildTestCLI(t, ctx, bin)
	app := server.New(config.Config{StaticDir: dir})
	defer func() { _ = app.Close() }()
	var relayRequests atomic.Int32
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		relayRequests.Add(1)
		app.Handler.ServeHTTP(w, r)
	}))
	defer relay.Close()

	const room = "abcdef0123456789abcd"
	const operator = "SSSSSSSSSSSSSSSSSSSSSSSSSSSSSSSSSSSSSSSSSSS"
	key := make([]byte, 16)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	keyText := base64.RawURLEncoding.EncodeToString(key)
	writeInvite := func(name, keyText string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("#room="+room+","+keyText), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	invite := writeInvite("stored.invite", keyText)
	wrongKey := bytes.Clone(key)
	wrongKey[0] ^= 1
	wrongText := base64.RawURLEncoding.EncodeToString(wrongKey)
	wrongInvite := writeInvite("wrong.invite", wrongText)
	// The browser stores a big-endian uint32, the GCM nonce and sealed raw
	// element-array JSON. The clear scene counter is separate from the JSON.
	frame := func(version uint32, elements string) []byte {
		t.Helper()
		header := make([]byte, 4+aead.NonceSize())
		binary.BigEndian.PutUint32(header, version)
		if _, err := rand.Read(header[4:]); err != nil {
			t.Fatal(err)
		}
		return aead.Seal(header, header[4:], []byte(elements), nil)
	}
	const scene = `[{"id":"kept","index":"a1","type":"image","version":1,"versionNonce":11,"fileId":"stored-png","status":"saved","future":{"exact":9007199254740993}},
		{"id":"gone","index":"a0","type":"image","version":2,"versionNonce":12,"isDeleted":true,"fileId":"old-missing"}]`
	stored := frame(3, scene)
	empty := frame(0, "[]")
	null := frame(0, "null")
	duplicate := frame(3, strings.Replace(scene, `"id":"gone"`, `"id":"kept"`, 1))
	changed := frame(4, strings.Replace(scene, `"version":1`, `"version":2`, 1))
	const pngBase64 = "iVBORw0KGgoAAAANSUhEUgAAAAIAAAADCAAAAACcgYFdAAAAEUlEQVR4nGNg4GVgF2HgkwYAAQ4AUk1OUloAAAAASUVORK5CYII="
	png, err := base64.StdEncoding.DecodeString(pngBase64)
	if err != nil {
		t.Fatal(err)
	}
	fileWire := legacyHTTPFile(t, aead, `{"id":"stored-png","mimeType":"image/png","created":54}`, "data:image/png;base64,"+pngBase64)
	const metadata = `{"id":"stored-png","mimeType":"image/png","created":54}`
	emptyURLWire := legacyHTTPFile(t, aead, metadata, "")
	emptyRasterWire := legacyHTTPFile(t, aead, metadata, "data:image/png;base64,")

	var mode atomic.Value
	mode.Store("stored")
	var sceneGETs, fileGETs atomic.Int32
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "" || r.URL.RawQuery != "" ||
			r.Header.Get("Accept-Encoding") != "identity" || strings.Contains(r.RequestURI, keyText) || strings.Contains(r.RequestURI, wrongText) {
			t.Error("unexpected storage method or credentials")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch mode.Load().(string) {
		case "slow-scene", "slow-file":
			if (mode.Load() == "slow-scene" && strings.HasPrefix(r.URL.Path, "/api/v2/rooms/")) ||
				(mode.Load() == "slow-file" && strings.HasPrefix(r.URL.Path, "/api/v2/files/")) {
				select {
				case <-time.After(5250 * time.Millisecond):
				case <-r.Context().Done():
					return
				}
			}
		case "slow-total":
			select {
			case <-time.After(250 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
		}
		switch r.URL.Path {
		case "/api/v2/rooms/" + room:
			sceneGETs.Add(1)
			switch mode.Load().(string) {
			case "missing":
				w.WriteHeader(http.StatusNotFound)
			case "bodyless":
				w.WriteHeader(http.StatusOK)
			case "empty":
				_, _ = w.Write(empty)
			case "null":
				_, _ = w.Write(null)
			case "duplicate":
				_, _ = w.Write(duplicate)
			case "redirect":
				http.Redirect(w, r, "/unexpected", http.StatusFound)
			case "oversize":
				w.Header().Set("Content-Length", "5242881")
				w.WriteHeader(http.StatusOK)
			case "oversize-stream":
				w.(http.Flusher).Flush()
				_, _ = io.WriteString(w, strings.Repeat("x", (5<<20)+1))
			case "changed-after-file":
				_, _ = w.Write(changed)
			default:
				_, _ = w.Write(stored)
			}
		case "/api/v2/files/stored-png":
			fileGETs.Add(1)
			switch mode.Load().(string) {
			case "missing-file":
				w.WriteHeader(http.StatusNotFound)
				return
			case "gone-file":
				w.WriteHeader(http.StatusGone)
				return
			case "empty-data-url":
				_, _ = w.Write(emptyURLWire)
				return
			case "empty-raster":
				_, _ = w.Write(emptyRasterWire)
				return
			case "invalid-file":
				_, _ = w.Write([]byte{0, 0})
				return
			case "change-on-file":
				mode.Store("changed-after-file")
			}
			_, _ = w.Write(fileWire)
		default:
			t.Errorf("unexpected storage path %q", r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer storage.Close()

	type result struct {
		agentroom.LegacyObservation
		Code               string                      `json:"code"`
		Commit             string                      `json:"commit"`
		Revision           uint64                      `json:"revision"`
		Match              *agentroom.LegacyInspection `json:"match"`
		SHA                string                      `json:"sha256"`
		ArchiveState       string                      `json:"archive_state"`
		SceneAuthenticated *bool                       `json:"scene_authenticated"`
	}
	runCLI := func(t *testing.T, want int, code string, args ...string) result {
		t.Helper()
		out, err := exec.CommandContext(ctx, bin, args...).Output()
		if strings.Contains(string(out), keyText) || strings.Contains(string(out), wrongText) ||
			strings.Contains(string(out), operator) {
			t.Fatal("CLI exposed room keys")
		}
		exit := 0
		if err != nil {
			var process *exec.ExitError
			if !errors.As(err, &process) {
				t.Fatal(err)
			}
			exit = process.ExitCode()
		}
		t.Logf("excalidraw-cli %v\nexit=%d\n%s", args, exit, out)
		var got result
		if err := json.Unmarshal(out, &got); err != nil || exit != want || got.Code != code {
			t.Fatalf("exit=%d, want %d; code=%q, want %q; decode=%v", exit, want, got.Code, code, err)
		}
		return got
	}
	run := func(want int, code string, args ...string) result {
		t.Helper()
		return runCLI(t, want, code, args...)
	}

	args := func(kind, action, credential string, extra ...string) []string {
		return append([]string{kind, action, "--legacy", "--server", relay.URL, "--invite-file", credential}, extra...)
	}
	fromStorage := func(kind, action, credential string, extra ...string) []string {
		return args(kind, action, credential, append([]string{"--source", "storage", "--storage-origin", storage.URL}, extra...)...)
	}
	if got := run(0, "OK", "version"); got.Commit != commit {
		t.Fatal("CLI commit stamp changed")
	}
	// There is deliberately no Socket.IO peer in this room.
	run(3, "UNSYNCED", args("scene", "export", invite, "--storage-origin", storage.URL,
		"--timeout", "350ms", "--output", filepath.Join(dir, "default.excalidraw"))...)
	if sceneGETs.Load() != 0 || fileGETs.Load() != 0 || relayRequests.Load() == 0 {
		t.Fatal("the default must require peer INIT even with HTTP storage configured")
	}
	beforeRelay := relayRequests.Load()
	listed := run(0, "OK", fromStorage("scene", "list", invite)...)
	doc := listed.Document
	elements, err := doc.Elements()
	if err != nil || len(elements) != 2 || elementString(elements[0], "id") != "kept" ||
		string(elements[0]["future"]) != `{"exact":9007199254740993}` || string(elements[1]["isDeleted"]) != "true" ||
		listed.Source != "http_storage" || listed.Scope != "storage_snapshot" || listed.Revision != 0 ||
		listed.AssetState != "unavailable" || !strings.Contains(strings.Join(listed.Missing, ","), "stored-png") || fileGETs.Load() != 0 {
		t.Fatal("storage listing lost records or misreported its provenance or assets")
	}
	matched := run(0, "OK", fromStorage("scene", "get", invite, "--id", "gone", "--include-deleted")...)
	if matched.Match == nil || !bytes.Equal(matched.Match.Element["isDeleted"], elements[1]["isDeleted"]) {
		t.Fatal("storage lookup lost the tombstone")
	}
	filtered := fileGETs.Load()
	run(3, "RESOURCE_UNAVAILABLE", fromStorage("asset", "get", invite, "--id", "old-missing", "--output", filepath.Join(dir, "old-missing"))...)
	if fileGETs.Load() != filtered {
		t.Fatal("a tombstone selected an asset fetch")
	}
	imagePath := filepath.Join(dir, "original.png")
	got := run(0, "OK", fromStorage("asset", "get", invite, "--id", "stored-png", "--output", imagePath)...)
	if !bytes.Equal(fileBytes(t, imagePath), png) || got.SHA != agentroom.AssetID(png) || got.Source != "http_storage" {
		t.Fatal("image read changed bytes or lost storage provenance")
	}
	archivePath := filepath.Join(dir, "stored.excalidraw")
	archive := run(0, "OK", fromStorage("scene", "export", invite, "--output", archivePath)...)
	archived, err := agentroom.ReadDocument(fileBytes(t, archivePath))
	if err != nil || archive.Source != "http_storage" || !bytes.Equal(archived["elements"], doc["elements"]) {
		t.Fatal("archive changed the persistent scene")
	}
	asset, err := archived.Asset("stored-png")
	if err != nil || !bytes.Equal(asset, png) {
		t.Fatal("archive did not retain original PNG bytes")
	}
	operatorPath := filepath.Join(dir, "create.token")
	if err := os.WriteFile(operatorPath, []byte(operator), 0600); err != nil {
		t.Fatal(err)
	}
	strictApp := server.New(config.Config{AgentRoomCreateToken: operator, StaticDir: dir})
	defer func() { _ = strictApp.Close() }()
	strict := httptest.NewServer(strictApp.Handler)
	defer strict.Close()
	seedInvite := filepath.Join(dir, "seed.invite")
	run(0, "OK", "room", "create", "--server", strict.URL, "--create-token-file", operatorPath,
		"--invite-out", seedInvite, "--seed", archivePath)
	seeded := run(0, "OK", "scene", "list", "--server", strict.URL, "--invite-file", seedInvite)
	seedAsset, err := seeded.Document.Asset("stored-png")
	if err != nil || !bytes.Equal(seedAsset, png) || !bytes.Equal(seeded.Document["elements"], archived["elements"]) {
		t.Fatal("strict seed did not preserve the stored archive")
	}

	run(4, "KEY_REJECTED", fromStorage("scene", "list", wrongInvite)...)
	for _, tc := range []struct {
		mode, code, state string
		exit              int
	}{
		{"missing", "UNSYNCED", "storage_missing", 3},
		{"bodyless", "UNSYNCED", "storage_missing", 3},
		{"empty", "OK", "ready_empty", 0},
		{"null", "INVALID_INPUT", "", 2},
		{"duplicate", "INVALID_INPUT", "", 2},
		{"redirect", "UNSUPPORTED_PROFILE", "", 3},
		{"oversize", "LIMIT_EXCEEDED", "", 7},
		{"oversize-stream", "LIMIT_EXCEEDED", "", 7},
	} {
		mode.Store(tc.mode)
		result := run(tc.exit, tc.code, fromStorage("scene", "list", invite)...)
		if tc.state != "" && result.State != tc.state {
			t.Fatalf("%s: unexpected scene state", tc.mode)
		}
		if tc.mode != "empty" && result.Document != nil {
			t.Fatalf("%s: failure published a scene", tc.mode)
		}
	}
	for _, tc := range []struct {
		mode, code string
		exit       int
	}{
		{"missing-file", "RESOURCE_UNAVAILABLE", 3},
		{"change-on-file", "CONFLICT", 5},
	} {
		mode.Store(tc.mode)
		output := filepath.Join(dir, tc.mode+".excalidraw")
		failed := run(tc.exit, tc.code, fromStorage("scene", "export", invite, "--output", output)...)
		if tc.mode == "change-on-file" && failed.ArchiveState != "scene_changed" {
			t.Fatal("archive did not report the rechecked scene changed")
		}
		if _, err := os.Lstat(output); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("failed archive published a file")
		}
	}
	mode.Store("stored")
	run(2, "INVALID_INPUT", fromStorage("scene", "list", invite, "--updates", "1")...)
	if relayRequests.Load() != beforeRelay {
		t.Fatal("explicit storage reads contacted the relay")
	}

	input := filepath.Join(dir, "draw.json")
	if err := os.WriteFile(input, []byte(`{"protocol":1,"id":"draw","ops":[
		{"op":"rectangle","id":"new","x":1,"y":2,"width":20,"height":30}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Run("asset_failure_states", func(t *testing.T) {
		for _, tc := range []struct {
			name, mode, credential, id, code, state, assetState string
			exit                                                int
		}{
			{"missing_scene", "missing", invite, "stored-png", "UNSYNCED", "storage_missing", "", 3},
			{"wrong_key", "stored", wrongInvite, "stored-png", "KEY_REJECTED", "awaiting_snapshot", "", 4},
			{"missing_file", "missing-file", invite, "stored-png", "RESOURCE_UNAVAILABLE", "ready", "storage_missing", 3},
			{"invalid_file", "invalid-file", invite, "stored-png", "INVALID_INPUT", "ready", "unverified", 2},
			{"unreferenced_file", "stored", invite, "old-missing", "RESOURCE_UNAVAILABLE", "ready", "not_referenced", 3},
		} {
			mode.Store(tc.mode)
			output := filepath.Join(dir, tc.name+".png")
			got := runCLI(t, tc.exit, tc.code, fromStorage("asset", "get", tc.credential, "--id", tc.id, "--output", output)...)
			if got.Source != "http_storage" || got.State != tc.state || got.AssetState != tc.assetState ||
				got.SceneAuthenticated == nil || *got.SceneAuthenticated != (tc.state == "ready") {
				t.Errorf("%s: source=%q state=%q asset_state=%q", tc.name, got.Source, got.State, got.AssetState)
			}
			if _, err := os.Stat(output); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s: failing read published an output", tc.name)
			}
		}
		mode.Store("stored")
	})

	t.Run("empty_authenticated_file", func(t *testing.T) {
		defer mode.Store("stored")
		for _, tc := range []struct {
			mode, code, state string
			exit              int
		}{
			{"empty-data-url", "INVALID_INPUT", "unverified", 2},
			{"empty-raster", "INVALID_INPUT", "unverified", 2},
			{"gone-file", "RESOURCE_UNAVAILABLE", "storage_missing", 3},
		} {
			t.Run(tc.mode, func(t *testing.T) {
				mode.Store(tc.mode)
				output := filepath.Join(dir, tc.mode+".png")
				got := runCLI(t, tc.exit, tc.code, fromStorage("asset", "get", invite,
					"--id", "stored-png", "--output", output)...)
				if got.Source != "http_storage" || got.State != "ready" || got.AssetState != tc.state ||
					got.SceneAuthenticated == nil || !*got.SceneAuthenticated {
					t.Fatal("storage result lost the authenticated scene or file outcome")
				}
				if _, err := os.Stat(output); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("failed asset read published an output")
				}
			})
		}
	})

	t.Run("storage_budget", func(t *testing.T) {
		defer mode.Store("stored")
		mode.Store("slow-scene")
		for _, args := range [][]string{
			fromStorage("scene", "list", invite, "--timeout", "15s"),
			fromStorage("scene", "get", invite, "--id", "kept", "--timeout", "15s"),
			fromStorage("scene", "export", invite, "--output", filepath.Join(dir, "slow.excalidraw"), "--timeout", "15s"),
		} {
			t.Run(args[1], func(t *testing.T) { runCLI(t, 0, "OK", args...) })
		}
		mode.Store("slow-file")
		t.Run("asset", func(t *testing.T) {
			image := filepath.Join(dir, "slow.png")
			runCLI(t, 0, "OK", fromStorage("asset", "get", invite, "--id", "stored-png", "--output", image, "--timeout", "15s")...)
			if !bytes.Equal(fileBytes(t, image), png) {
				t.Fatal("slow asset read changed PNG bytes")
			}
		})
		mode.Store("slow-total")
		for _, tc := range []struct {
			group, command, name, timeout string
			extra                         []string
		}{
			{"scene", "export", "over-budget.excalidraw", "650ms", nil},
			{"asset", "get", "over-budget.png", "420ms", []string{"--id", "stored-png"}},
		} {
			output := filepath.Join(dir, tc.name)
			t.Run(tc.group+"_total", func(t *testing.T) {
				runCLI(t, 3, "DISCONNECTED", fromStorage(tc.group, tc.command, invite,
					append(tc.extra, "--output", output, "--timeout", tc.timeout)...)...)
			})
			if _, err := os.Stat(output); !errors.Is(err, os.ErrNotExist) {
				t.Error("over-budget read published an output")
			}
		}
	})

	storedBeforeWrite := sceneGETs.Load()
	filesBeforeWrite := fileGETs.Load()
	run(2, "INVALID_INPUT", fromStorage("scene", "apply", invite, "--dry-run", "--input", input)...)
	attempts := filepath.Join(dir, "attempts")
	if err := os.Mkdir(attempts, 0700); err != nil {
		t.Fatal(err)
	}
	run(3, "UNSYNCED", args("scene", "apply", invite, "--storage-origin", storage.URL,
		"--input", input, "--confirm", "peer", "--attempt-dir", attempts, "--timeout", "350ms")...)
	if sceneGETs.Load() != storedBeforeWrite || fileGETs.Load() != filesBeforeWrite {
		t.Fatal("legacy apply consulted HTTP storage without a peer")
	}
	if entries, err := os.ReadDir(attempts); err != nil || len(entries) != 0 {
		t.Fatal("unsynced apply reserved a write attempt")
	}
}
