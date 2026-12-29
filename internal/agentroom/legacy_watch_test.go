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
