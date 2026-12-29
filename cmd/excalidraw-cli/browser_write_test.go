package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
	"github.com/alswl/excalidraw-room-go/pkg/config"
	"github.com/alswl/excalidraw-room-go/pkg/server"
)

func TestBrowserWriteCLI(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	dir := t.TempDir()
	bin := filepath.Join(dir, "excalidraw-cli")
	sha := buildTestCLI(t, ctx, bin)
	operator := strings.Repeat("P", 43)
	app := server.New(config.Config{AgentRoomCreateToken: operator, StaticDir: t.TempDir()})
	defer func() { _ = app.Close() }()
	svc := httptest.NewServer(app.Handler)
	defer svc.Close()
	core, err := agentroom.NewClient(svc.URL)
	if err != nil {
		t.Fatal(err)
	}
	invite := core.NewInvite()
	seed, err := agentroom.ReadDocument(fileBytes(t, "testdata/core-render.excalidraw"))
	if err != nil {
		t.Fatal(err)
	}
	const runtimeFile = "runtime-pixel"
	pixel := image.NewRGBA(image.Rect(0, 0, 2, 1))
	pixel.SetRGBA(1, 0, color.RGBA{R: 37, G: 110, B: 203, A: 255})
	var raster bytes.Buffer
	if err := png.Encode(&raster, pixel); err != nil {
		t.Fatal(err)
	}
	var files map[string]json.RawMessage
	if err := json.Unmarshal(seed["files"], &files); err != nil {
		t.Fatal(err)
	}
	files[runtimeFile], err = json.Marshal(map[string]string{"id": runtimeFile, "mimeType": "image/png",
		"dataURL": "data:image/png;base64," + base64.StdEncoding.EncodeToString(raster.Bytes())})
	if err != nil {
		t.Fatal(err)
	}
	seed["files"], err = json.Marshal(files)
	if err != nil {
		t.Fatal(err)
	}
	if err := core.Create(invite, operator, seed); err != nil {
		t.Fatal(err)
	}
	secrets := []string{operator, invite.Token, invite.Key}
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
	invitePath := write("writer.invite", invite)
	cli := func(args ...string) testResult {
		t.Helper()
		output, err := exec.CommandContext(ctx, bin, args...).CombinedOutput()
		for _, secret := range secrets {
			if secret != "" && bytes.Contains(output, []byte(secret)) {
				t.Fatal("CLI exposed a credential")
			}
		}
		t.Logf("excalidraw-cli %s\nerror=%v\n%s", strings.Join(args, " "), err, output)
		var result testResult
		if json.Unmarshal(output, &result) != nil || err != nil {
			t.Fatal("CLI did not return a successful structured response")
		}
		return result
	}
	if cli("version").Commit != sha {
		t.Fatal("CLI version was not stamped")
	}
	cliRoom := func(args ...string) testResult {
		t.Helper()
		return cli(append(args, "--server", svc.URL, "--invite-file", invitePath)...)
	}
	initial := cliRoom("scene", "list")
	x, y := 420.0, 160.0
	batch := agentroom.Batch{Protocol: 1, ID: "shared", Ops: []agentroom.Operation{
		{Op: "image", ID: "image", FileID: runtimeFile, X: &x, Y: &y, Width: 80, Height: 50},
	}}
	agent := cliRoom("scene", "apply", "--confirm", "room", "--input", write("agent.json", batch))
	if agent.Code != "COMMITTED" || agent.Receipt.Revision != 2 {
		t.Fatal("strict CLI did not commit before the browser writes")
	}

	type httpResult struct {
		code int
		data []byte
		err  error
	}
	send := func(method, path, bearer string, value any) httpResult {
		var body io.Reader
		if value != nil {
			data, err := json.Marshal(value)
			if err != nil {
				return httpResult{err: err}
			}
			body = bytes.NewReader(data)
		}
		req, err := http.NewRequestWithContext(ctx, method, svc.URL+path, body)
		if err != nil {
			return httpResult{err: err}
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := svc.Client().Do(req)
		if err != nil {
			return httpResult{err: err}
		}
		defer resp.Body.Close()
		if resp.Header.Get("Cache-Control") != "no-store" {
			return httpResult{err: fmt.Errorf("response missing no-store")}
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, agentroom.MaxBody+1))
		return httpResult{resp.StatusCode, data, err}
	}
	check := func(label string, result httpResult, code int, failure string, output any) {
		t.Helper()
		if result.err != nil || result.code != code {
			t.Fatalf("%s: HTTP %d err=%v, want %d", label, result.code, result.err, code)
		}
		if failure != "" {
			var problem agentroom.Failure
			if json.Unmarshal(result.data, &problem) != nil || problem.Code != failure {
				t.Fatalf("%s: expected %s", label, failure)
			}
		}
		if output != nil && agentroom.Decode(bytes.NewReader(result.data), output) != nil {
			t.Fatalf("%s: response did not match the wire shape", label)
		}
		t.Logf("%s: HTTP %d %s", label, code, failure)
	}
	path := func(room, target string) string { return agentroom.Path + "/" + room + "/browser/" + target }
	issue := func(i agentroom.Invite, target string, writer bool) string {
		t.Helper()
		var grant struct {
			Token     string    `json:"token"`
			Epoch     string    `json:"epoch"`
			ExpiresAt time.Time `json:"expires_at"`
		}
		check("operator admission "+target, send(http.MethodPost, path(i.Room, target), operator, map[string]any{
			"epoch": i.Epoch, "ttl_seconds": 60, "read": true, "attest": true, "write": writer,
		}), 201, "", &grant)
		if grant.Epoch != i.Epoch || len(grant.Token) != 43 || !time.Now().Before(grant.ExpiresAt) {
			t.Fatal("invalid admission")
		}
		secrets = append(secrets, grant.Token)
		return grant.Token
	}
	head := func(target, bearer string) agentroom.BrowserWriteSnapshot {
		t.Helper()
		var result agentroom.BrowserWriteSnapshot
		check("write head "+target, send(http.MethodGet, path(invite.Room, target)+"/writes/head", bearer, nil), 200, "", &result)
		secrets = append(secrets, result.Ticket)
		return result
	}
	targets := []string{"display-a", "display-b"}
	tokens := []string{issue(invite, targets[0], true), issue(invite, targets[1], true)}
	reader := issue(invite, "read-only", false)
	lateObserver := issue(invite, "late-observer", false)
	observer := "read-only"
	observationHead := func(target string) string { return path(invite.Room, target) + "/observations/head" }
	observationPath := func(target, writer string) string {
		return path(invite.Room, target) + "/observations/" + writer + "/requests/" + batch.ID
	}
	agentApplicationPath := path(invite.Room, observer) + "/applications/" + batch.ID
	agentObserved, err := invite.SealBrowserApplication(observer, agent.Receipt,
		agentroom.BrowserResult{Scene: "applied", Assets: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	check("Agent commit has no browser-origin observation head", send(http.MethodGet, observationHead(observer), reader, nil), 404, "UNCONFIRMED", nil)
	check("original Agent application endpoint", send(http.MethodPut, agentApplicationPath, reader, agentObserved), 201, "", nil)
	check("read-only write-head", send(http.MethodGet, path(invite.Room, "read-only")+"/writes/head", reader, nil), 401, "ACCESS_DENIED", nil)
	check("shared bearer write-head", send(http.MethodGet, path(invite.Room, targets[0])+"/writes/head", invite.Token, nil), 401, "ACCESS_DENIED", nil)
	check("write without read scope", send(http.MethodPost, path(invite.Room, "invalid"), operator, map[string]any{
		"epoch": invite.Epoch, "ttl_seconds": 60, "write": true,
	}), 400, "INVALID_INPUT", nil)

	heads := []agentroom.BrowserWriteSnapshot{head(targets[0], tokens[0]), head(targets[1], tokens[1])}
	prepare := func(target string, snapshot agentroom.BrowserWriteSnapshot, batch agentroom.Batch) agentroom.BrowserWriteCandidate {
		t.Helper()
		result, err := invite.PrepareBrowserWrite(target, snapshot, batch)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	candidates := []agentroom.BrowserWriteCandidate{prepare(targets[0], heads[0], batch), prepare(targets[1], heads[1], batch)}
	if candidates[0].BaseRevision != 2 || candidates[1].BaseRevision != 2 ||
		candidates[0].BaseProposal != candidates[1].BaseProposal || candidates[0].Commit.Digest == candidates[1].Commit.Digest {
		t.Fatal("writers did not prepare distinct intents against the same verified head")
	}
	broken := heads[0]
	broken.Root.Sealed = bytes.Clone(broken.Root.Sealed)
	broken.Root.Sealed[len(broken.Root.Sealed)-1] ^= 1
	if _, err := invite.PrepareBrowserWrite(targets[0], broken, batch); err == nil {
		t.Fatal("adapter helper accepted an unauthenticated base snapshot")
	}
	writePath := func(target string) string { return path(invite.Room, target) + "/writes" }
	check("read-only candidate", send(http.MethodPut, writePath("read-only"), reader, candidates[0]), 401, "ACCESS_DENIED", nil)
	check("shared bearer candidate", send(http.MethodPut, writePath(targets[0]), invite.Token, candidates[0]), 401, "ACCESS_DENIED", nil)
	check("wrong target bearer", send(http.MethodPut, writePath(targets[1]), tokens[0], candidates[0]), 401, "ACCESS_DENIED", nil)
	check("other target ticket", send(http.MethodPut, writePath(targets[1]), tokens[1], candidates[0]), 409, "UNSYNCED", nil)
	invalid := candidates[0]
	invalid.Commit.Epoch = strings.Repeat("0", 20)
	check("wrong epoch", send(http.MethodPut, writePath(targets[0]), tokens[0], invalid), 409, "UNSYNCED", nil)
	invalid = candidates[0]
	invalid.BaseProposal = strings.Repeat("0", 64)
	check("wrong base digest", send(http.MethodPut, writePath(targets[0]), tokens[0], invalid), 409, "UNSYNCED", nil)

	other := core.NewInvite()
	secrets = append(secrets, other.Key, other.Token)
	if err := core.Create(other, operator, seed); err != nil {
		t.Fatal(err)
	}
	_ = issue(other, targets[0], true)
	check("wrong room bearer", send(http.MethodPut, path(other.Room, targets[0])+"/writes", tokens[0], candidates[0]), 401, "ACCESS_DENIED", nil)

	start := make(chan struct{})
	var results [2]chan httpResult
	for i := range results {
		results[i] = make(chan httpResult, 1)
		go func() {
			<-start
			results[i] <- send(http.MethodPut, writePath(targets[i]), tokens[i], candidates[i])
		}()
	}
	close(start)
	first, second := <-results[0], <-results[1]
	winner, loser := 0, 1
	if second.code == http.StatusCreated {
		winner, loser = loser, winner
		first, second = second, first
	}
	var accepted agentroom.BrowserWriteReceipt
	check("concurrent winner "+targets[winner], first, 201, "", &accepted)
	check("concurrent loser "+targets[loser], second, 409, "HEAD_MOVED", nil)
	change, err := invite.VerifyBrowserWriteReceipt(targets[winner], candidates[winner], accepted)
	if err != nil || change.IDs["image"] == "" || change.IDs["image"] == agent.Change.IDs["image"] || accepted.Receipt.Revision != 3 {
		t.Fatal("browser commit receipt or target-scoped image ID is invalid")
	}
	written := change.IDs["image"]
	winnerPath := observationPath(observer, targets[winner])
	reportFor := func(writer, observer string, commit agentroom.Receipt, assets string) agentroom.BrowserObservationEvidence {
		t.Helper()
		result, err := invite.SealBrowserObservation(writer, observer, commit, agentroom.BrowserResult{Scene: "applied", Assets: assets})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	firstReport := reportFor(targets[winner], observer, accepted.Receipt, "ready")
	check("observer must read exact head first", send(http.MethodPut, winnerPath, reader, firstReport), 409, "UNSYNCED", nil)
	check("writer cannot observe its own commit", send(http.MethodGet, observationHead(targets[winner]), tokens[winner], nil), 401, "ACCESS_DENIED", nil)
	check("Agent bearer cannot obtain scoped observation head", send(http.MethodGet, observationHead(observer), invite.Token, nil), 401, "ACCESS_DENIED", nil)
	observe := func(token, writer string, expected agentroom.Receipt, imageID string) {
		t.Helper()
		var snapshot agentroom.BrowserObservationSnapshot
		check("observer reads head from "+writer, send(http.MethodGet, observationHead(observer), token, nil), 200, "", &snapshot)
		if snapshot.Writer != writer || snapshot.Commit.ID != expected.ID || snapshot.Commit.Revision != expected.Revision ||
			snapshot.Commit.Proposal != expected.Proposal {
			t.Fatal("observer received the wrong writer or commit")
		}
		canvas, err := invite.OpenBrowserObservationHead(snapshot)
		if err != nil {
			t.Fatal(err)
		}
		originalElements, err := seed.Elements()
		if err != nil {
			t.Fatal(err)
		}
		// Canonical JSON compares the original records regardless of formatting.
		before, _ := json.Marshal(originalElements)
		elements, err := canvas.Elements()
		if err != nil || len(elements) <= len(originalElements) {
			t.Fatal("observer did not find the new drawing state")
		}
		after, _ := json.Marshal(elements[:len(originalElements)])
		if !bytes.Equal(before, after) {
			t.Fatal("observer found changes to the original drawing")
		}
		found := false
		for _, element := range elements[len(originalElements):] {
			if string(element["id"]) == `"`+imageID+`"` && string(element["fileId"]) == `"`+runtimeFile+`"` &&
				string(element["x"]) == "420" && string(element["y"]) == "160" {
				found = true
			}
		}
		asset, err := canvas.Asset(runtimeFile)
		if !found || err != nil || !bytes.Equal(raster.Bytes(), asset) {
			t.Fatal("observer could not verify the placed image and asset bytes")
		}
		original, err := seed.Asset("owned-checker")
		if err != nil {
			t.Fatal(err)
		}
		retained, err := canvas.Asset("owned-checker")
		if err != nil || !bytes.Equal(original, retained) {
			t.Fatal("observer found changes to the original image bytes")
		}
		t.Logf("observer checked original drawing, placed image, and synthetic PNG sha256=%s", agentroom.AssetID(asset))
	}
	observe(reader, targets[winner], accepted.Receipt, written)
	check("wrong observer bearer", send(http.MethodPut, winnerPath, lateObserver, firstReport), 401, "ACCESS_DENIED", nil)
	check("Agent bearer cannot attest browser write", send(http.MethodPut, winnerPath, invite.Token, firstReport), 401, "ACCESS_DENIED", nil)
	check("writer bearer cannot attest for observer", send(http.MethodPut, winnerPath, tokens[winner], firstReport), 401, "ACCESS_DENIED", nil)
	for _, alter := range []func(*agentroom.BrowserObservationEvidence){
		func(e *agentroom.BrowserObservationEvidence) { e.Observer = "late-observer" },
		func(e *agentroom.BrowserObservationEvidence) { e.Writer = targets[loser] },
		func(e *agentroom.BrowserObservationEvidence) { e.Commit.ID = "different" },
		func(e *agentroom.BrowserObservationEvidence) { e.Commit.Epoch = strings.Repeat("0", 20) },
		func(e *agentroom.BrowserObservationEvidence) { e.Commit.Revision++ },
		func(e *agentroom.BrowserObservationEvidence) { e.Commit.Proposal = strings.Repeat("0", 64) },
	} {
		wrong := firstReport
		alter(&wrong)
		check("mismatched application tuple", send(http.MethodPut, winnerPath, reader, wrong), 409, "CONFLICT", nil)
	}
	check("Agent commit with same request cannot be attested as browser-origin",
		send(http.MethodPut, winnerPath, reader, reportFor(targets[winner], observer, agent.Receipt, "ready")), 409, "CONFLICT", nil)
	check("browser-origin report stored", send(http.MethodPut, winnerPath, reader, firstReport), 201, "", nil)
	check("exact report replay", send(http.MethodPut, winnerPath, reader, firstReport), 200, "", nil)
	check("other writer cannot read observer result", send(http.MethodGet, winnerPath, tokens[loser], nil), 401, "ACCESS_DENIED", nil)
	readObservation := func(route, token, writer string, expected agentroom.Receipt, assets string) agentroom.BrowserObservationEvidence {
		t.Helper()
		var evidence agentroom.BrowserObservationEvidence
		check("query application from "+writer, send(http.MethodGet, route, token, nil), 200, "", &evidence)
		result, err := invite.VerifyBrowserObservation(writer, observer, expected, evidence, true)
		if result.Assets != assets || (assets == "ready" && err != nil) || (assets != "ready" && err == nil) {
			t.Fatalf("unexpected verification result for %s: %v", writer, err)
		}
		return evidence
	}
	authenticated := readObservation(winnerPath, tokens[winner], targets[winner], accepted.Receipt, "ready")
	tampered := authenticated
	tampered.Writer = targets[loser]
	if _, err := invite.VerifyBrowserObservation(targets[loser], observer, accepted.Receipt, tampered, true); err == nil {
		t.Fatal("ciphertext verified under the wrong writer")
	}
	tampered = authenticated
	tampered.Observer = "late-observer"
	if _, err := invite.VerifyBrowserObservation(targets[winner], "late-observer", accepted.Receipt, tampered, true); err == nil {
		t.Fatal("ciphertext verified under the wrong observer")
	}
	if _, err := invite.VerifyBrowserApplication(observer, accepted.Receipt, authenticated.BrowserEvidence, true); err == nil {
		t.Fatal("browser-origin ciphertext verified in the Agent evidence namespace")
	}
	mismatch := accepted
	mismatch.Target = targets[loser]
	if _, err := invite.OpenBrowserWriteReceipt(targets[loser], batch.ID, mismatch); err == nil {
		t.Fatal("target mismatch did not invalidate the outcome")
	}
	statusPath := func(i int) string { return writePath(targets[i]) + "/requests/" + batch.ID }
	check("loser status", send(http.MethodGet, statusPath(loser), tokens[loser], nil), 404, "UNCONFIRMED", nil)
	check("target cannot query another outcome", send(http.MethodGet, statusPath(winner), tokens[loser], nil), 401, "ACCESS_DENIED", nil)
	check("room bearer cannot query target outcome", send(http.MethodGet, statusPath(winner), invite.Token, nil), 401, "ACCESS_DENIED", nil)
	var replayed agentroom.BrowserWriteReceipt
	check("identical replay", send(http.MethodPut, writePath(targets[winner]), tokens[winner], candidates[winner]), 200, "", &replayed)
	if !reflect.DeepEqual(accepted, replayed) {
		t.Fatal("replay did not return the first commit and outcome")
	}
	invalid = candidates[winner]
	invalid.Commit.Digest = strings.Repeat("0", 64)
	check("changed intent", send(http.MethodPut, writePath(targets[winner]), tokens[winner], invalid), 409, "REQUEST_ID_REUSED", nil)
	atThree := cliRoom("scene", "list")
	if atThree.Revision != 3 {
		t.Fatalf("CAS contention and replay left revision %d, want 3", atThree.Revision)
	}
	agentStatus := cliRoom("request", "status", "--id", batch.ID)
	if agentStatus.Receipt.Revision != 2 || agentStatus.Receipt.Proposal != agent.Receipt.Proposal {
		t.Fatal("browser write shadowed the Agent request")
	}
	agentEvidence, err := invite.SealBrowserApplication(targets[winner], agent.Receipt,
		agentroom.BrowserResult{Scene: "applied", Assets: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	check("browser head with reused ID cannot acknowledge an old Agent head", send(http.MethodPut,
		path(invite.Room, targets[winner])+"/applications/"+batch.ID, tokens[winner], agentEvidence), 409, "UNCONFIRMED", nil)
	var legacySnapshot agentroom.BrowserSnapshot
	check("existing browser read after browser-origin commit", send(http.MethodGet, path(invite.Room, targets[winner])+"/head", tokens[winner], nil), 200, "", &legacySnapshot)
	if legacySnapshot.Commit != nil || legacySnapshot.Root.Revision != 3 {
		t.Fatal("old application interface mislabeled the browser commit as an Agent commit")
	}
	recovered := prepare(targets[loser], head(targets[loser], tokens[loser]), batch)
	var secondCommit agentroom.BrowserWriteReceipt
	check("loser rereads and submits under its own intent", send(http.MethodPut, writePath(targets[loser]), tokens[loser], recovered), 201, "", &secondCommit)
	change, err = invite.VerifyBrowserWriteReceipt(targets[loser], recovered, secondCommit)
	if err != nil || change.IDs["image"] == "" || change.IDs["image"] == written || secondCommit.Receipt.Revision != 4 {
		t.Fatal("revalidated writer did not use its own request namespace")
	}
	old := reportFor(targets[winner], "late-observer", accepted.Receipt, "ready")
	check("first report for advanced head remains unresolved", send(http.MethodPut,
		observationPath("late-observer", targets[winner]), lateObserver, old), 409, "UNCONFIRMED", nil)
	observe(reader, targets[loser], secondCommit.Receipt, change.IDs["image"])
	secondPath := observationPath(observer, targets[loser])
	secondReport := reportFor(targets[loser], observer, secondCommit.Receipt, "unavailable")
	check("store independent second writer report", send(http.MethodPut, secondPath, reader, secondReport), 201, "", nil)
	swapped := firstReport
	swapped.Writer = targets[loser]
	check("same request ID cannot substitute the other writer's commit", send(http.MethodPut, secondPath, reader, swapped), 409, "CONFLICT", nil)
	readObservation(secondPath, reader, targets[loser], secondCommit.Receipt, "unavailable")
	readObservation(winnerPath, invite.Token, targets[winner], accepted.Receipt, "ready")
	var previousAgent agentroom.BrowserEvidence
	check("Agent ledger remains separate", send(http.MethodGet, agentApplicationPath, invite.Token, nil), 200, "", &previousAgent)
	if _, err := invite.VerifyBrowserApplication(observer, agent.Receipt, previousAgent, true); err != nil {
		t.Fatal("old Agent evidence changed")
	}
	check("operator revokes observer", send(http.MethodDelete, path(invite.Room, observer), operator,
		map[string]string{"epoch": invite.Epoch}), 204, "", nil)
	check("revoked observer cannot read or write evidence", send(http.MethodGet, secondPath, reader, nil), 401, "ACCESS_DENIED", nil)
	check("revoked observer cannot replay evidence", send(http.MethodPut, secondPath, reader, secondReport), 401, "ACCESS_DENIED", nil)
	newObserver := issue(invite, observer, false)
	readObservation(secondPath, newObserver, targets[loser], secondCommit.Receipt, "unavailable")

	next := batch
	next.ID = "rotate"
	staleTicket := prepare(targets[winner], head(targets[winner], tokens[winner]), next)
	renewed := issue(invite, targets[winner], true)
	check("rotated bearer submit", send(http.MethodPut, writePath(targets[winner]), tokens[winner], staleTicket), 401, "ACCESS_DENIED", nil)
	check("rotated bearer status", send(http.MethodGet, statusPath(winner), tokens[winner], nil), 401, "ACCESS_DENIED", nil)
	check("old ticket under new bearer", send(http.MethodPut, writePath(targets[winner]), renewed, staleTicket), 409, "UNSYNCED", nil)
	var recoveredStatus agentroom.BrowserWriteReceipt
	check("renewed writer retrieves its original outcome", send(http.MethodGet, statusPath(winner), renewed, nil), 200, "", &recoveredStatus)
	if !reflect.DeepEqual(recoveredStatus, accepted) {
		t.Fatal("renewed writer did not recover the original receipt")
	}
	fresh := prepare(targets[winner], head(targets[winner], renewed), next)
	check("operator revokes writer", send(http.MethodDelete, path(invite.Room, targets[winner]), operator,
		map[string]string{"epoch": invite.Epoch}), 204, "", nil)
	check("revoked write", send(http.MethodPut, writePath(targets[winner]), renewed, fresh), 401, "ACCESS_DENIED", nil)

	final := cliRoom("scene", "list")
	if final.Revision != 4 {
		t.Fatal("rejected candidates changed the current head")
	}
	initialElements, err := initial.Document.Elements()
	if err != nil {
		t.Fatal(err)
	}
	finalElements, err := final.Document.Elements()
	if err != nil || len(finalElements) != len(initialElements)+3 || !reflect.DeepEqual(finalElements[:len(initialElements)], initialElements) {
		t.Fatal("browser writes changed unrelated original elements")
	}
	original, err := seed.Asset("owned-checker")
	if err != nil {
		t.Fatal(err)
	}
	retained, err := final.Document.Asset("owned-checker")
	if err != nil || !bytes.Equal(original, retained) {
		t.Fatal("browser writes changed the original image bytes")
	}
	t.Logf("CLI reread revision 4: original elements=%d unchanged, PNG sha256=%s", len(initialElements), agentroom.AssetID(retained))
}
