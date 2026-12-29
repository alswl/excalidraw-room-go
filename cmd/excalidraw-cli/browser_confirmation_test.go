package main

import (
	"bytes"
	"context"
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

func TestBrowserConfirmationCLI(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	dir := t.TempDir()
	bin := filepath.Join(dir, "excalidraw-cli")
	sha := buildTestCLI(t, ctx, bin)
	operator := strings.Repeat("P", 43)
	app := server.New(config.Config{AgentRoomCreateToken: operator, StaticDir: t.TempDir()})
	defer func() { _ = app.Close() }()
	var commits atomic.Int32
	waitStarted := make(chan struct{}, 1)
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && strings.Count(r.URL.Path, "/") == 4 {
			commits.Add(1)
		}
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/display/applications/observed") {
			select {
			case waitStarted <- struct{}{}:
			default:
			}
		}
		app.Handler.ServeHTTP(w, r)
	}))
	defer svc.Close()
	core, err := agentroom.NewClient(svc.URL)
	if err != nil {
		t.Fatal(err)
	}
	var secrets = []string{operator}
	type cliResult struct {
		testResult
		Version      string                    `json:"version"`
		Request      string                    `json:"request_id"`
		Confirmation string                    `json:"confirmation"`
		Browser      browserConfirmationResult `json:"browser_confirmation"`
	}
	checkCLI := func(wantExit int, code string, args []string, output []byte, err error) cliResult {
		t.Helper()
		exit := 0
		if err != nil {
			var process *exec.ExitError
			if !errors.As(err, &process) {
				t.Fatalf("run CLI: %v", err)
			}
			exit = process.ExitCode()
		}
		for _, secret := range secrets {
			if bytes.Contains(output, []byte(secret)) {
				t.Fatal("CLI emitted a credential")
			}
		}
		t.Logf("excalidraw-cli %s\nexit=%d\n%s", strings.Join(args, " "), exit, output)
		var result cliResult
		if err := json.Unmarshal(output, &result); err != nil || exit != wantExit || result.Code != code {
			t.Fatalf("want exit %d %s, got exit %d %s", wantExit, code, exit, result.Code)
		}
		return result
	}
	run := func(exit int, code string, args ...string) cliResult {
		t.Helper()
		output, err := exec.CommandContext(ctx, bin, args...).CombinedOutput()
		return checkCLI(exit, code, args, output, err)
	}
	if version := run(0, "OK", "version"); version.Commit != sha || version.Version == "" {
		t.Fatal("CLI version not stamped")
	}
	write := func(name string, value any) string {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	room := func(name string, seed agentroom.Document) (agentroom.Invite, string) {
		t.Helper()
		invite := core.NewInvite()
		secrets = append(secrets, invite.Key, invite.Token)
		if err := core.Create(invite, operator, seed); err != nil {
			t.Fatal(err)
		}
		return invite, write(name+".invite", invite)
	}
	call := func(method, path, bearer string, body any, want int, result any) {
		t.Helper()
		var payload io.Reader
		if body != nil {
			data, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			payload = bytes.NewReader(data)
		}
		req, err := http.NewRequestWithContext(ctx, method, svc.URL+path, payload)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+bearer)
		req.Header.Set("Content-Type", "application/json")
		resp, err := svc.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		t.Logf("synthetic target HTTP %s %s => %d", method, path, resp.StatusCode)
		if resp.StatusCode != want {
			t.Fatalf("synthetic target expected HTTP %d", want)
		}
		if result != nil && agentroom.Decode(io.LimitReader(resp.Body, agentroom.MaxBody+1), result) != nil {
			t.Fatal("decode synthetic target response")
		}
	}
	pathFor := func(invite agentroom.Invite, target string) string {
		return agentroom.Path + "/" + invite.Room + "/browser/" + target
	}
	admit := func(invite agentroom.Invite, target string) string {
		t.Helper()
		var credential struct {
			Token   string    `json:"token"`
			Epoch   string    `json:"epoch"`
			Expires time.Time `json:"expires_at"`
		}
		call(http.MethodPost, pathFor(invite, target), operator, map[string]any{
			"epoch": invite.Epoch, "ttl_seconds": 60, "read": true, "attest": true,
		}, 201, &credential)
		secrets = append(secrets, credential.Token)
		return credential.Token
	}
	attest := func(invite agentroom.Invite, target, token, request, assets string, want int) {
		t.Helper()
		path := pathFor(invite, target)
		var snapshot agentroom.BrowserSnapshot
		call(http.MethodGet, path+"/head", token, nil, 200, &snapshot)
		commit := snapshot.Commit
		if commit == nil || commit.ID != request || commit.Proposal != agentroom.AssetID(snapshot.Root.Sealed) {
			t.Fatal("synthetic target did not read the intended head")
		}
		plain, err := invite.Open(snapshot.Root)
		if err != nil {
			t.Fatal(err)
		}
		canvas, err := agentroom.ReadDocument(plain)
		if err != nil {
			t.Fatal(err)
		}
		if elements, err := canvas.Elements(); err != nil || len(elements) == 0 {
			t.Fatal("synthetic projection is empty")
		}
		if assets == "ready" {
			image, err := canvas.Asset("owned-checker")
			if err != nil || agentroom.AssetID(image) != "0e2d70e1af260c51f7d59f18b9e5e2b3261cdff49c0a7fc53821028b0bf0221f" {
				t.Fatal("synthetic target could not verify the fixed PNG bytes")
			}
		}
		report, err := invite.SealBrowserApplication(target, *commit, agentroom.BrowserResult{Scene: "applied", Assets: assets})
		if err != nil {
			t.Fatal(err)
		}
		call(http.MethodPut, path+"/applications/"+request, token, report, want, nil)
	}
	batch := func(id, file string) string {
		x, y := 400.0, 200.0
		op := agentroom.Operation{Op: "rectangle", ID: "new-node", X: &x, Y: &y, Width: 80, Height: 50}
		if file != "" {
			op.Op, op.FileID = "image", file
		}
		return write(id+".json", agentroom.Batch{Protocol: 1, ID: id, Ops: []agentroom.Operation{op}})
	}
	applyArgs := func(invitePath, input string) []string {
		return []string{"scene", "apply", "--server", svc.URL, "--invite-file", invitePath, "--input", input}
	}
	statusArgs := func(invitePath, request, target string) []string {
		return []string{"request", "status", "--server", svc.URL, "--invite-file", invitePath,
			"--id", request, "--browser-target", target, "--timeout", "250ms"}
	}
	expectBrowser := func(got cliResult, request, scope, target, state, assets string, required bool) {
		t.Helper()
		if got.Request != request || got.Receipt.ID != request || got.Receipt.Proposal == "" ||
			got.Confirmation != scope || got.Browser.Target != target || got.Browser.State != state ||
			got.Browser.Assets != assets || got.Browser.AssetsRequired != required {
			t.Fatalf("unexpected named confirmation for request %s at revision %d", request, got.Receipt.Revision)
		}
	}

	invite, invitePath := room("plain", agentroom.EmptyDocument())
	display := admit(invite, "display")
	other := admit(invite, "other")
	args := applyArgs(invitePath, batch("observed", ""))
	for _, invalid := range [][]string{
		{"--confirm", "browser"},
		{"--confirm", "browser", "--browser-target", ""},
		{"--confirm", "browser", "--browser-target", "bad/target"},
		{"--confirm", "browser", "--browser-target", "display", "--timeout", "31s"},
		{"--confirm", "room", "--browser-target", "display"},
		{"--dry-run", "--browser-target", "display"},
	} {
		run(2, "INVALID_INPUT", append(args, invalid...)...)
	}
	run(0, "PREVIEW", append(args, "--dry-run")...)
	if commits.Load() != 0 {
		t.Fatal("validation or preview submitted a write")
	}
	finished := make(chan struct{})
	var output []byte
	var runErr error
	args = append(args, "--confirm", "browser", "--browser-target", "display", "--timeout", "4s",
		"--history", filepath.Join(dir, "undo.json"))
	go func() {
		defer close(finished)
		output, runErr = exec.CommandContext(ctx, bin, args...).CombinedOutput()
	}()
	select {
	case <-waitStarted:
	case <-finished:
		t.Fatal("CLI exited before waiting for browser application")
	case <-time.After(6 * time.Second):
		t.Fatal("CLI did not reach the browser application lookup")
	}
	attest(invite, "display", display, "observed", "none", 201)
	<-finished
	first := checkCLI(0, "COMMITTED", args, output, runErr)
	expectBrowser(first, "observed", "browser", "display", "confirmed", "none", false)
	if commits.Load() != 1 {
		t.Fatal("browser confirmation repeated the commit")
	}
	late := run(6, "UNCONFIRMED", append(applyArgs(invitePath, batch("late", "")), "--confirm", "browser",
		"--browser-target", "display", "--timeout", "250ms")...)
	expectBrowser(late, "late", "room", "display", "unconfirmed", "", false)
	attest(invite, "other", other, "late", "none", 201)
	wrong := run(6, "UNCONFIRMED", statusArgs(invitePath, "late", "display")...)
	expectBrowser(wrong, "late", "room", "display", "unconfirmed", "", false)
	attest(invite, "display", display, "late", "none", 201)
	found := run(0, "COMMITTED", statusArgs(invitePath, "late", "display")...)
	expectBrowser(found, "late", "browser", "display", "confirmed", "none", false)
	if commits.Load() != 2 || found.Receipt.Proposal != late.Receipt.Proposal {
		t.Fatal("status lookup changed the original commit")
	}

	seed, err := agentroom.ReadDocument(fileBytes(t, "testdata/core-render.excalidraw"))
	if err != nil {
		t.Fatal(err)
	}
	images, imageInvite := room("images", seed)
	primary := admit(images, "display")
	assetsMissing := admit(images, "assets-missing")
	afterHead := admit(images, "after-head")
	image := run(6, "UNCONFIRMED", append(applyArgs(imageInvite, batch("image", "owned-checker")), "--confirm", "browser",
		"--browser-target", "display", "--timeout", "250ms")...)
	expectBrowser(image, "image", "room", "display", "unconfirmed", "", true)
	attest(images, "assets-missing", assetsMissing, "image", "none", 201)
	missing := run(6, "UNCONFIRMED", statusArgs(imageInvite, "image", "assets-missing")...)
	expectBrowser(missing, "image", "room", "assets-missing", "unconfirmed", "none", true)
	attest(images, "display", primary, "image", "ready", 201)
	ready := run(0, "COMMITTED", statusArgs(imageInvite, "image", "display")...)
	expectBrowser(ready, "image", "browser", "display", "confirmed", "ready", true)
	run(0, "COMMITTED", append(applyArgs(imageInvite, batch("advanced", "")), "--confirm", "room")...)
	oldReport, err := images.SealBrowserApplication("after-head", image.Receipt, agentroom.BrowserResult{Scene: "applied", Assets: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	call(http.MethodPut, pathFor(images, "after-head")+"/applications/image", afterHead, oldReport, 409, nil)
	historical := run(0, "COMMITTED", statusArgs(imageInvite, "image", "display")...)
	expectBrowser(historical, "image", "browser", "display", "confirmed", "ready", true)
	unknown := run(6, "UNCONFIRMED", statusArgs(imageInvite, "image", "after-head")...)
	expectBrowser(unknown, "image", "room", "after-head", "unconfirmed", "", true)
	if commits.Load() != 4 || historical.Receipt.Proposal != image.Receipt.Proposal {
		t.Fatal("status polling submitted a write or changed its commit binding")
	}
	t.Logf("room PUT count=%d after previews, failures, and status recovery", commits.Load())
}
