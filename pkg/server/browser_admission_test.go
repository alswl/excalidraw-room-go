package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
	"github.com/alswl/excalidraw-room-go/pkg/config"
)

func TestStrictBrowserAdmission(t *testing.T) {
	operator := strings.Repeat("P", 43)
	app := New(config.Config{AgentRoomCreateToken: operator, StaticDir: t.TempDir()})
	svc := httptest.NewServer(app.Handler)
	t.Cleanup(func() {
		_ = app.Close()
		svc.Close()
	})
	writer, err := agentroom.NewClient(svc.URL)
	if err != nil {
		t.Fatal(err)
	}
	invite := writer.NewInvite()
	raw, err := os.ReadFile("../../cmd/excalidraw-cli/testdata/core-render.excalidraw")
	if err != nil {
		t.Fatal(err)
	}
	seed, err := agentroom.ReadDocument(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.Create(invite, operator, seed); err != nil {
		t.Fatal(err)
	}
	x, y := 20.0, 30.0
	commit, change, _, err := writer.Apply(invite, agentroom.Batch{Protocol: 1, ID: "browser-case",
		Ops: []agentroom.Operation{{Op: "image", ID: "picture", FileID: "owned-checker", X: &x, Y: &y, Width: 80, Height: 50}}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if receipt, err := writer.Status(invite, commit.ID); err != nil || receipt.Proposal != commit.Proposal {
		t.Fatalf("room commit unavailable: %v", err)
	}
	t.Logf("room commit: request=%s revision=%d", commit.ID, commit.Revision)

	roomPath := agentroom.Path + "/" + invite.Room
	browser := roomPath + "/browser/display"
	application := browser + "/applications/" + commit.ID
	call := func(method, path, token string, input any) (int, []byte) {
		t.Helper()
		var body io.Reader
		if input != nil {
			data, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			body = bytes.NewReader(data)
		}
		req, err := http.NewRequest(method, svc.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := svc.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.Header.Get("Cache-Control") != "no-store" {
			t.Error("browser response missing no-store")
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s %s: HTTP %d", method, path, resp.StatusCode)
		return resp.StatusCode, data
	}
	issue := map[string]any{"epoch": invite.Epoch, "ttl_seconds": 60, "read": true, "attest": true}
	status, credentials := call(http.MethodPost, browser, operator, issue)
	evidence, _ := call(http.MethodGet, application, invite.Token, nil)
	t.Logf("operator admission: HTTP %d, application lookup after commit: HTTP %d", status, evidence)
	if status != http.StatusCreated {
		t.Fatalf("operator could not issue independent browser admission: HTTP %d", status)
	}
	check := func(method, path, token string, input any, expected int, code string) []byte {
		t.Helper()
		status, body := call(method, path, token, input)
		if status != expected {
			t.Fatalf("%s %s: HTTP %d, want %d", method, path, status, expected)
		}
		if code != "" {
			var failure agentroom.Failure
			if err := json.Unmarshal(body, &failure); err != nil || failure.Code != code {
				t.Fatalf("%s %s: expected %s", method, path, code)
			}
		}
		return body
	}
	admittedToken := func(data []byte) string {
		t.Helper()
		var credential struct {
			Epoch   string    `json:"epoch"`
			Token   string    `json:"token"`
			Expires time.Time `json:"expires_at"`
		}
		if err := json.Unmarshal(data, &credential); err != nil || len(credential.Token) != 43 ||
			credential.Token == invite.Token || credential.Epoch != invite.Epoch || !time.Now().Before(credential.Expires) {
			t.Fatal("invalid target admission response")
		}
		return credential.Token
	}
	token := admittedToken(credentials)
	check(http.MethodGet, application, invite.Token, nil, 404, "UNCONFIRMED")
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()
	expectUnconfirmed := func(err error) {
		t.Helper()
		var failure *agentroom.Failure
		if !errors.As(err, &failure) || failure.Code != "UNCONFIRMED" {
			t.Fatalf("expected unresolved application, got %v", err)
		}
	}
	_, err = writer.WaitBrowserApplication(ctx, invite, "display", commit, true)
	expectUnconfirmed(err)
	t.Log("bounded application wait: UNCONFIRMED; room commit retained")
	check(http.MethodPost, browser, invite.Token, issue, 401, "ACCESS_DENIED")
	check(http.MethodDelete, browser, token, map[string]string{"epoch": invite.Epoch}, 401, "ACCESS_DENIED")
	check(http.MethodPost, browser, operator, map[string]any{"epoch": strings.Repeat("0", 20), "ttl_seconds": 10, "read": true}, 409, "UNSYNCED")
	check(http.MethodGet, browser+"/head", invite.Token, nil, 401, "ACCESS_DENIED")
	check(http.MethodGet, browser+"/head", "", nil, 401, "ACCESS_DENIED")
	check(http.MethodGet, roomPath, token, nil, 401, "ACCESS_DENIED")
	check(http.MethodPut, roomPath, token, nil, 401, "ACCESS_DENIED")
	check(http.MethodGet, roomPath+"/browser/other/head", token, nil, 401, "ACCESS_DENIED")

	var head agentroom.BrowserSnapshot
	data := check(http.MethodGet, browser+"/head", token, nil, 200, "")
	if err := json.Unmarshal(data, &head); err != nil || head.Commit == nil || head.Commit.Proposal != commit.Proposal ||
		head.Commit.ID != commit.ID || head.Root.Revision != commit.Revision || agentroom.AssetID(head.Root.Sealed) != commit.Proposal {
		t.Fatal("admitted target did not obtain the exact encrypted commit")
	}
	// The synthetic target decrypts the root, applies the projection to its own
	// document, and verifies the geometry and original image bytes in readback.
	plaintext, err := invite.Open(head.Root)
	if err != nil {
		t.Fatal(err)
	}
	canvas, err := agentroom.ReadDocument(plaintext)
	if err != nil {
		t.Fatal(err)
	}
	elements, err := canvas.Elements()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, element := range elements {
		if string(element["id"]) == `"`+change.IDs["picture"]+`"` {
			found = string(element["fileId"]) == `"owned-checker"` && string(element["x"]) == "20" && string(element["y"]) == "30"
		}
	}
	original, err := seed.Asset("owned-checker")
	if err != nil {
		t.Fatal(err)
	}
	recovered, err := canvas.Asset("owned-checker")
	if !found || err != nil || !bytes.Equal(original, recovered) {
		t.Fatal("synthetic target did not read back the image and exact bytes")
	}
	t.Logf("synthetic application readback: file bytes=%d, sha256=%s", len(recovered), agentroom.AssetID(recovered))
	seal := func(target, assets string, receipt agentroom.Receipt) agentroom.BrowserEvidence {
		t.Helper()
		report, err := invite.SealBrowserApplication(target, receipt, agentroom.BrowserResult{Scene: "applied", Assets: assets})
		if err != nil {
			t.Fatal(err)
		}
		return report
	}
	report := seal("display", "ready", *head.Commit)
	check(http.MethodPut, application, invite.Token, report, 401, "ACCESS_DENIED")
	check(http.MethodPut, application, operator, report, 401, "ACCESS_DENIED")
	check(http.MethodPut, roomPath+"/browser/other/applications/"+commit.ID, token, report, 401, "ACCESS_DENIED")
	readOnly := roomPath + "/browser/read-only"
	reader := admittedToken(check(http.MethodPost, readOnly, operator,
		map[string]any{"epoch": invite.Epoch, "ttl_seconds": 60, "read": true}, 201, ""))
	check(http.MethodGet, readOnly+"/head", reader, nil, 200, "")
	check(http.MethodPut, readOnly+"/applications/"+commit.ID, reader, report, 401, "ACCESS_DENIED")
	for _, invalid := range []func(*agentroom.Receipt){
		func(r *agentroom.Receipt) { r.ID = "other-request" },
		func(r *agentroom.Receipt) { r.Epoch = strings.Repeat("0", 20) },
		func(r *agentroom.Receipt) { r.Revision++ },
		func(r *agentroom.Receipt) { r.Proposal = strings.Repeat("0", 64) },
		func(r *agentroom.Receipt) { r.Digest = strings.Repeat("0", 64) },
	} {
		wrong := report
		invalid(&wrong.Commit)
		check(http.MethodPut, application, token, wrong, 409, "CONFLICT")
	}
	check(http.MethodPut, application, token, agentroom.BrowserEvidence{Commit: commit}, 400, "INVALID_INPUT")
	check(http.MethodPut, application, token, report, 201, "")
	check(http.MethodPut, application, token, report, 200, "")
	check(http.MethodPut, application, token, seal("display", "none", commit), 409, "CONFLICT")
	result, err := writer.WaitBrowserApplication(context.Background(), invite, "display", commit, true)
	if err != nil || result.Assets != "ready" {
		t.Fatalf("target application verification: %v", err)
	}
	t.Log("named browser evidence verified: scene=applied assets=ready")
	_, err = invite.VerifyBrowserApplication("other", commit, report, true)
	expectUnconfirmed(err)
	tampered := report
	tampered.Sealed = bytes.Clone(tampered.Sealed)
	tampered.Sealed[len(tampered.Sealed)-1] ^= 1
	_, err = invite.VerifyBrowserApplication("display", commit, tampered, true)
	expectUnconfirmed(err)

	assetTarget := roomPath + "/browser/missing-assets"
	assetToken := admittedToken(check(http.MethodPost, assetTarget, operator,
		map[string]any{"epoch": invite.Epoch, "ttl_seconds": 60, "attest": true}, 201, ""))
	check(http.MethodGet, assetTarget+"/head", assetToken, nil, 401, "ACCESS_DENIED")
	check(http.MethodPut, assetTarget+"/applications/"+commit.ID, assetToken, seal("missing-assets", "unavailable", commit), 201, "")
	result, err = writer.WaitBrowserApplication(context.Background(), invite, "missing-assets", commit, true)
	expectUnconfirmed(err)
	if result.Assets != "unavailable" {
		t.Fatal("missing asset status was not authenticated")
	}
	next, _, _, err := writer.Apply(invite, agentroom.Batch{Protocol: 1, ID: "new-head",
		Ops: []agentroom.Operation{{Op: "rectangle", ID: "node", X: &x, Y: &y, Width: 80, Height: 50}}}, false)
	if err != nil || next.Revision != commit.Revision+1 {
		t.Fatalf("strict CAS did not advance: %v", err)
	}
	check(http.MethodPut, application, token, report, 200, "")
	lateTarget := roomPath + "/browser/late"
	late := admittedToken(check(http.MethodPost, lateTarget, operator, issue, 201, ""))
	check(http.MethodPut, lateTarget+"/applications/"+commit.ID, late, seal("late", "ready", commit), 409, "UNCONFIRMED")
	check(http.MethodGet, application, token, nil, 200, "")
	renewed := admittedToken(check(http.MethodPost, browser, operator, issue, 201, ""))
	check(http.MethodGet, application, token, nil, 401, "ACCESS_DENIED")
	check(http.MethodGet, application, renewed, nil, 200, "")
	another := writer.NewInvite()
	if err := writer.Create(another, operator, seed); err != nil {
		t.Fatal(err)
	}
	anotherTarget := agentroom.Path + "/" + another.Room + "/browser/display"
	check(http.MethodPost, anotherTarget, operator,
		map[string]any{"epoch": another.Epoch, "ttl_seconds": 60, "read": true}, 201, "")
	check(http.MethodGet, anotherTarget+"/head", renewed, nil, 401, "ACCESS_DENIED")
	check(http.MethodDelete, browser, operator, map[string]string{"epoch": invite.Epoch}, 204, "")
	check(http.MethodGet, browser+"/head", renewed, nil, 401, "ACCESS_DENIED")
	check(http.MethodPut, application, renewed, report, 401, "ACCESS_DENIED")
	check(http.MethodGet, application, invite.Token, nil, 200, "")
}
