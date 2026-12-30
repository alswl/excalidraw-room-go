package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/alswl/excalidraw-room-go/pkg/config"
	"github.com/alswl/excalidraw-room-go/pkg/server"
)

func TestCoreReviewCLI(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	bin := filepath.Join(dir, "excalidraw-cli")
	commit := buildTestCLI(t, ctx, bin)
	token := strings.Repeat("T", 43)
	tokenPath := filepath.Join(dir, "create.token")
	if err := os.WriteFile(tokenPath, []byte(token), 0600); err != nil {
		t.Fatal(err)
	}
	app := server.New(config.Config{AgentRoomCreateToken: token, StaticDir: dir})
	defer func() { _ = app.Close() }()
	relay := httptest.NewServer(app.Handler)
	defer relay.Close()

	for _, feature := range []string{"groups", "text"} {
		t.Run(feature, func(t *testing.T) {
			invite := filepath.Join(t.TempDir(), "room.invite")
			run := func(want int, code string, args ...string) testResult {
				t.Helper()
				if args[0] != "version" {
					args = append(args, "--server", relay.URL)
				}
				out, err := exec.CommandContext(ctx, bin, args...).CombinedOutput()
				if strings.Contains(string(out), token) {
					t.Fatal("CLI output contained a credential")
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
				var result testResult
				if err := json.Unmarshal(out, &result); err != nil || exit != want || result.Code != code {
					t.Fatalf("exit=%d, want %d; code=%q, want %q; decode=%v", exit, want, result.Code, code, err)
				}
				return result
			}
			if result := run(0, "OK", "version"); result.Commit != commit {
				t.Fatal("unexpected CLI revision")
			}
			apply := func(want int, code, name string, tokens map[string]string, ops ...map[string]any) testResult {
				t.Helper()
				input := filepath.Join(filepath.Dir(invite), name+".json")
				data, err := json.Marshal(map[string]any{"protocol": 1, "id": name, "expect": tokens, "ops": ops})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(input, data, 0600); err != nil {
					t.Fatal(err)
				}
				return run(want, code, "scene", "apply", "--invite-file", invite, "--input", input, "--confirm", "room")
			}
			read := func() testResult { return run(0, "OK", "scene", "list", "--invite-file", invite) }
			run(0, "OK", "room", "create", "--create-token-file", tokenPath, "--invite-out", invite)
			rect := func(id string, x int) map[string]any {
				return map[string]any{"op": "rectangle", "id": id, "x": x, "y": 20, "width": 40, "height": 30}
			}
			group := func(id string, members ...string) map[string]any {
				return map[string]any{"op": "group", "id": id, "members": members}
			}
			seed := apply(0, "COMMITTED", "seed", nil,
				rect("node-a", 10), rect("node-b", 90), rect("node-c", 210), rect("original", 310),
				group("inner", "node-a", "node-b"))
			ids := seed.Change.IDs
			a, b, c := ids["node-a"], ids["node-b"], ids["node-c"]
			original := read()
			if feature == "groups" {
				apply(5, "CONFLICT", "cross-group", original.Tokens,
					map[string]any{"op": "move", "id": c, "x": 100, "y": 100},
					group("cross", a, c))
				if got := read(); got.Revision != original.Revision || !reflect.DeepEqual(got.Document, original.Document) || !reflect.DeepEqual(got.Tokens, original.Tokens) {
					t.Fatal("incomplete grouping changed the scene, tokens, or revision")
				}
				nested := apply(0, "COMMITTED", "nest", original.Tokens, group("outer", a, b, c))
				afterNest := read()
				for _, id := range []string{a, b} {
					want, _ := json.Marshal([]string{ids["inner"], nested.Change.IDs["outer"]})
					if string(byID(t, afterNest.Document)[id]["groupIds"]) != string(want) {
						t.Fatal("complete grouping did not preserve nesting")
					}
				}
				apply(0, "COMMITTED", "layer-existing", afterNest.Tokens, map[string]any{
					"op": "group-layer", "id": ids["inner"], "members": []string{a, b}, "direction": "front",
				})
				if read().Tokens[ids["original"]] != original.Tokens[ids["original"]] {
					t.Fatal("layering the nested group changed the unrelated element")
				}
			} else {
				for _, tc := range []struct {
					id     string
					coords map[string]any
				}{
					{"both", map[string]any{"x": 5, "y": 6}},
					{"only-x", map[string]any{"x": 0}},
					{"only-y", map[string]any{"y": 0}},
				} {
					op := tc.coords
					op["op"], op["id"], op["container"], op["text"] = "text", tc.id, a, "Label"
					apply(2, "INVALID_INPUT", tc.id, original.Tokens, op)
					if got := read(); got.Revision != original.Revision || !reflect.DeepEqual(got.Document, original.Document) || !reflect.DeepEqual(got.Tokens, original.Tokens) {
						t.Fatal("invalid text placement changed the scene, tokens, or revision")
					}
				}
				apply(0, "COMMITTED", "clean-text", original.Tokens,
					map[string]any{"op": "text", "id": "label", "container": a, "text": "Label"},
					map[string]any{"op": "text", "id": "free", "x": 5, "y": 6, "text": "Free"})
			}
		})
	}
}
