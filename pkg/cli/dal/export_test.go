package dal

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

type publishContext struct {
	context.Context
	checks  int
	onCheck func(int)
}

func (c *publishContext) Err() error {
	c.checks++
	c.onCheck(c.checks)
	return c.Context.Err()
}

func TestPublishExportCancellation(t *testing.T) {
	for _, tc := range []struct {
		name            string
		cancelAt, bytes int
	}{
		{"between chunks", 3, 128 << 10},
		{"before publish", 4, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			c := &publishContext{Context: ctx, onCheck: func(check int) {
				if check == tc.cancelAt {
					cancel()
				}
			}}
			err := PublishExport(c, filepath.Join(dir, "export.png"), make([]byte, tc.bytes))
			entries, readErr := os.ReadDir(dir)
			if !errors.Is(err, context.Canceled) || readErr != nil || len(entries) != 0 {
				t.Fatalf("export error=%v entries=%v read error=%v", err, entries, readErr)
			}
		})
	}
}

func TestPublishExportPreservesConcurrentDestination(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "export.svg")
	c := &publishContext{Context: t.Context(), onCheck: func(check int) {
		if check == 4 {
			if err := os.WriteFile(path, []byte("other writer"), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}}
	err := PublishExport(c, path, []byte("new export"))
	data, readErr := os.ReadFile(path)
	entries, dirErr := os.ReadDir(dir)
	if !errors.Is(err, os.ErrExist) || string(data) != "other writer" || readErr != nil || dirErr != nil || len(entries) != 1 {
		t.Fatalf("export error=%v destination=%q entries=%v read error=%v directory error=%v", err, data, entries, readErr, dirErr)
	}
}
