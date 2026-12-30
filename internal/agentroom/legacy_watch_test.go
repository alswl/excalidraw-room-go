package agentroom

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestLegacyMembersMissingRoster(t *testing.T) {
	view := newLegacyLiveView("synthetic")
	view.observation.Source = "scene_init"
	view.observation.State = "ready_empty"
	deadline := make(chan time.Time, 1)
	deadline <- time.Now()
	err := view.awaitInitial(&legacyConnection{ctx: context.Background()}, nil, deadline, true)
	var failure *Failure
	if !errors.As(err, &failure) || failure.Code != "UNCONFIRMED" || view.roster != nil {
		t.Fatalf("missing roster returned %v", err)
	}
}

func TestLegacyInitialUpdateLimits(t *testing.T) {
	for _, tc := range []struct {
		name   string
		frames int
		size   int
		next   int
	}{
		{"frames", 32, 1, 1},
		{"bytes", 2, 4 << 20, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buffer legacyInitialUpdates
			for i := 0; i < tc.frames; i++ {
				if err := buffer.add(nil, tc.size); err != nil {
					t.Fatal(err)
				}
			}
			var failure *Failure
			if err := buffer.add(nil, tc.next); !errors.As(err, &failure) || failure.Code != "LIMIT_EXCEEDED" {
				t.Fatalf("overflow returned %v", err)
			}
			scene := legacyScene{offsets: make(map[string]int)}
			count, err := buffer.initialize(&scene, nil)
			if err != nil || count != tc.frames || len(buffer.frames) != 0 || buffer.bytes != 0 {
				t.Fatalf("initialize: count=%d error=%v, buffer=%+v", count, err, buffer)
			}
		})
	}
}
