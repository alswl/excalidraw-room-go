package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
	"github.com/alswl/excalidraw-room-go/pkg/config"
)

func TestAgentRoomTrailingBodyLimit(t *testing.T) {
	token := strings.Repeat("P", 43)
	app := New(config.Config{AgentRoomCreateToken: token, StaticDir: t.TempDir()})
	defer func() { _ = app.Close() }()
	svc := httptest.NewServer(app.Handler)
	defer svc.Close()
	client, err := agentroom.NewClient(svc.URL)
	if err != nil {
		t.Fatal(err)
	}
	invite := client.NewInvite()
	root, err := invite.Seal(1, []byte(`{"type":"excalidraw","elements":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	marshal := func(value any) []byte {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	call := func(method, path, auth string, data []byte, chunked bool, wantStatus int, code string) {
		t.Helper()
		var body io.Reader = bytes.NewReader(data)
		if chunked {
			body = struct{ io.Reader }{body}
		}
		req, err := http.NewRequest(method, svc.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+auth)
		req.Header.Set("Content-Type", "application/json")
		res, err := svc.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		output, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s %s chunked=%t bytes=%d HTTP %d %s", method, path, chunked, len(data), res.StatusCode, output)
		if res.StatusCode != wantStatus {
			t.Fatalf("HTTP %d want %d", res.StatusCode, wantStatus)
		}
		if code != "" {
			var failure agentroom.Failure
			if json.Unmarshal(output, &failure) != nil || failure.Code != code {
				t.Fatalf("error=%s want %s", output, code)
			}
		}
	}
	create := marshal(agentroom.Create{Room: invite.Room, Token: invite.Token, Root: root})
	padded := func(data []byte, size int) []byte {
		return append(bytes.Clone(data), bytes.Repeat([]byte{' '}, size-len(data))...)
	}
	call(http.MethodPost, agentroom.Path, token, padded(create, agentroom.MaxBody+1), false, http.StatusRequestEntityTooLarge, "LIMIT_EXCEEDED")
	// A second JSON value fits in the first read, so inspecting only the
	// decoder's second value would miss the oversized trailing padding.
	extra := append(bytes.Clone(create), []byte(" {}")...)
	call(http.MethodPost, agentroom.Path, token, padded(extra, agentroom.MaxBody+1), true, http.StatusRequestEntityTooLarge, "LIMIT_EXCEEDED")
	call(http.MethodPost, agentroom.Path, token, extra, false, http.StatusBadRequest, "INVALID_INPUT")
	call(http.MethodPost, agentroom.Path, token, padded(create, agentroom.MaxBody), true, http.StatusCreated, "")
	next, err := invite.Seal(2, []byte(`{"type":"excalidraw","elements":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	put := marshal(agentroom.Commit{ID: "tail", Digest: strings.Repeat("0", 64), Root: next})
	path := agentroom.Path + "/" + invite.Room
	call(http.MethodPut, path, invite.Token, padded(put, agentroom.MaxBody+1), true, http.StatusRequestEntityTooLarge, "LIMIT_EXCEEDED")
	call(http.MethodGet, path+"/requests/tail", invite.Token, nil, false, http.StatusNotFound, "UNCONFIRMED")
	call(http.MethodPut, path, invite.Token, put, false, http.StatusCreated, "")
}

func TestAgentRoomCoordinatorDisabledByDefault(t *testing.T) {
	app := New(config.Config{StaticDir: t.TempDir()})
	defer func() { _ = app.Close() }()
	svc := httptest.NewServer(app.Handler)
	defer svc.Close()
	path := agentroom.Path + "/0123456789abcdef0123/members"
	res, err := svc.Client().Get(svc.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("GET %s HTTP %d %s", path, res.StatusCode, raw)
	if res.StatusCode != http.StatusNotFound {
		t.Fatal("agent coordinator route is registered with default configuration")
	}
}
