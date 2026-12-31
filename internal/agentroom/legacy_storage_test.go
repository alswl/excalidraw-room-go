package agentroom

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
)

func TestStorageReadbackRequiresOriginalBytes(t *testing.T) {
	invite, err := ParseInvite(NewInvite())
	if err != nil {
		t.Fatal(err)
	}
	const id = "native-png"
	makeFile := func(path string) storedFile {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		record := Element{}
		record.set("id", id)
		record.set("mimeType", "image/png")
		record.set("dataURL", "data:image/png;base64,"+base64.StdEncoding.EncodeToString(data))
		file, err := parseImageFile(record, id)
		if err != nil {
			t.Fatal(err)
		}
		return file
	}
	original := makeFile("../../public/test64.png")
	other := makeFile("../../public/test128.png")
	wire, err := encodeStorageFile(invite.aead, other)
	if err != nil {
		t.Fatal(err)
	}
	var puts atomic.Int64
	var gets atomic.Int64
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/storage/api/v2/files/"+id {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodPut {
			puts.Add(1)
			w.WriteHeader(http.StatusCreated)
			return
		}
		if gets.Add(1) == 1 {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(wire)
	}))
	defer backend.Close()
	storage, err := NewHTTPStorage(backend.URL + "/storage/api/v2/")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := storage.putVerified(context.Background(), invite.aead, original); Code(err) != "STORAGE_CONTENT_MISMATCH" {
		t.Fatalf("different authenticated PNG bytes: %v", err)
	}
	if gets.Load() != 2 || puts.Load() != 1 {
		t.Fatalf("unexpected requests: GET=%d PUT=%d", gets.Load(), puts.Load())
	}
}
