package services

import (
	"encoding/json"
	"testing"
)

func decode[T any](t *testing.T, input []byte) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(input, &value); err != nil {
		t.Fatalf("decode %q: %v", input, err)
	}
	return value
}
