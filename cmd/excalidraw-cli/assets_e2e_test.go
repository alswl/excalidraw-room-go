package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
)

const nativePNGDigest = "c26e483d464cc792f55a661d5379cd72ef534e9666b0115dd9e5d9277076841d"

func TestNativeImageRoom(t *testing.T) {
	testNativeDrawingLoop(t, true)
}

func makeImageSeed(t *testing.T, dir string) string {
	t.Helper()
	content, err := os.ReadFile(filepath.Join("testdata", "native-loop.excalidraw"))
	if err != nil {
		t.Fatal(err)
	}
	seed := decode[agentroom.SeedDrawing](t, content)
	image := decode[agentroom.Element](t, []byte(`{
	  "id":"original-png","type":"image","index":"a2","x":340,"y":12,"width":64,"height":64,"angle":0,
	  "version":3,"versionNonce":103,"updated":1,"isDeleted":false,"status":"pending","fileId":"fixture-png",
	  "groupIds":[],"boundElements":[],"scale":[1,1],"crop":null,"extension":{"preserve":"original PNG"}
	}`))
	seed.Elements = append(seed.Elements, image)
	png := fixturePNG(t)
	file, err := json.Marshal(map[string]any{
		"id": "fixture-png", "mimeType": "image/png", "created": 1,
		"dataURL": "data:image/png;base64," + base64.StdEncoding.EncodeToString(png),
	})
	if err != nil {
		t.Fatal(err)
	}
	seed.Files = map[string]agentroom.Element{"fixture-png": decode[agentroom.Element](t, file)}
	drawing, err := json.Marshal(seed)
	if err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(dir, "original-image.excalidraw")
	if err := os.WriteFile(output, drawing, 0600); err != nil {
		t.Fatal(err)
	}
	return output
}

func fixturePNG(t *testing.T) []byte {
	t.Helper()
	png, err := os.ReadFile("../../public/test64.png")
	if err != nil {
		t.Fatal(err)
	}
	if digest := fmt.Sprintf("%x", sha256.Sum256(png)); digest != nativePNGDigest {
		t.Fatalf("fixture PNG digest changed: %s", digest)
	}
	return png
}

func checkNativeImageBytes(t *testing.T, peer participant, fileID string) {
	t.Helper()
	query := map[string]string{"file_id": fileID}
	result := decode[agentroom.AssetEvidence](t, peer.command("asset", 0, query).Data)
	if result.ID != fileID || result.MIME != "image/png" || result.Size != len(fixturePNG(t)) ||
		result.Digest != nativePNGDigest || len(result.ImageIDs) != 1 || result.ImageIDs[0] != "original-png" {
		t.Fatalf("native PNG reference or bytes changed: %+v", result)
	}
	assertField(t, peer.inspect(), "original-png", "status", "saved")
	assertField(t, peer.inspect(), "original-png", "extension", map[string]string{"preserve": "original PNG"})
	t.Logf("cold storage GET verified image=%s file=%s bytes=%d sha256=%s", result.ImageIDs[0], result.ID, result.Size, result.Digest)
}

func checkNativeImageExport(t *testing.T, peer participant, fileID string) {
	t.Helper()
	draw := decode[agentroom.SeedDrawing](t, peer.command("export", 0, nil).Data)
	var url string
	if json.Unmarshal(draw.Files[fileID]["dataURL"], &url) != nil {
		t.Fatal("native PNG is missing from export")
	}
	encoded, ok := strings.CutPrefix(url, "data:image/png;base64,")
	data, err := base64.StdEncoding.DecodeString(encoded)
	if !ok || err != nil || !bytes.Equal(data, fixturePNG(t)) {
		t.Fatal("export changed original PNG bytes")
	}
	t.Log("cli export exit 0: embedded PNG is byte-for-byte equal to the original")
}

type fileAPIFixture struct {
	server *httptest.Server
	puts   atomic.Int64
	gets   atomic.Int64
}

// Implements the pinned opaque GET and PUT contract for integration tests.
func startFileAPIFixture(t *testing.T, mode string) *fileAPIFixture {
	t.Helper()
	fixture := &fileAPIFixture{}
	var mu sync.Mutex
	files := make(map[string][]byte)
	idPattern := regexp.MustCompile(`^/api/v2/files/[0-9a-f]{40}$`)
	fixture.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !idPattern.MatchString(r.URL.Path) {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			fixture.gets.Add(1)
			content := files[r.URL.Path]
			if content == nil || mode == "readback-missing" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(content)
		case http.MethodPut:
			fixture.puts.Add(1)
			data, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
			if err != nil || len(data) < 12 || r.Header.Get("Content-Type") != "application/octet-stream" ||
				bytes.Contains(data, []byte("data:image/png")) || files[r.URL.Path] != nil {
				http.Error(w, "invalid storage write", http.StatusBadRequest)
				return
			}
			if mode == "readback-corrupt" {
				data[len(data)-1] ^= 1
			}
			files[r.URL.Path] = data
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"id":%q}`, filepath.Base(r.URL.Path))
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(fixture.server.Close)
	return fixture
}

func TestNativeImageSeedBlocksFailedReadback(t *testing.T) {
	temp, err := os.MkdirTemp("/tmp", "native396-image-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(temp) })
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	t.Cleanup(cancel)
	binary := buildNativeTestCLI(t, ctx, temp)
	seed := makeImageSeed(t, temp)
	var relayRequests atomic.Int64
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		relayRequests.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(relay.Close)
	for _, test := range []struct {
		mode, code string
		exit       int
	}{
		{"readback-missing", "UNCONFIRMED", 6},
		{"readback-corrupt", "STORAGE_KEY_REJECTED", 1},
	} {
		t.Run(test.mode, func(t *testing.T) {
			fixture := startFileAPIFixture(t, test.mode)
			invite := filepath.Join(temp, test.mode+".invite")
			socket := filepath.Join(temp, "seed.sock")
			cmd := exec.CommandContext(ctx, binary, "serve", "--create", "--socket", socket,
				"--relay", relay.URL, "--seed", seed, "--invite-out", invite, "--storage-url", fixture.server.URL+"/api/v2")
			output, err := cmd.Output()
			status, ok := err.(*exec.ExitError)
			if !ok || status.ExitCode() != test.exit || decode[commandResult](t, output).Code != test.code {
				t.Fatalf("bad storage readback: %v %s", err, output)
			}
			if fixture.puts.Load() != 1 || fixture.gets.Load() != 2 || relayRequests.Load() != 0 {
				t.Fatalf("expected GET/PUT/GET before any relay connection, got GET=%d PUT=%d relay=%d", fixture.gets.Load(), fixture.puts.Load(), relayRequests.Load())
			}
			if _, err := os.Lstat(invite); !os.IsNotExist(err) {
				t.Fatal("invitation exposed before storage was verified")
			}
			t.Logf("serve exit %d: %s, no relay join or retry", test.exit, test.code)
		})
	}
}
