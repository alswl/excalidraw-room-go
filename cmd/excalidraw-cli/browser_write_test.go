package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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
		{Op: "image", ID: "image", FileID: "owned-checker", X: &x, Y: &y, Width: 80, Height: 50},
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
