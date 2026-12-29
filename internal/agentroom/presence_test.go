package agentroom

import (
	"slices"
	"testing"
	"time"
)

func TestPresenceExpiryAndHistoryGap(t *testing.T) {
	now := time.Now()
	p := presence{leases: map[string]lease{
		"expired": {until: now},
		"active":  {until: now.Add(time.Second)},
		"left":    {left: true},
	}}
	p.expire(now, 2)
	state := p.snapshot(0, true, 2)
	if !slices.Equal(state.Members, []string{"active"}) || len(state.Events) != 1 ||
		state.Events[0].Kind != "expired" || state.Events[0].Member != "expired" {
		t.Fatalf("unexpected state: %+v", state)
	}
	p.expire(now, 2)
	if p.sequence != 1 {
		t.Fatal("expiry was recorded twice")
	}
	for revision := range maxEvents {
		p.emit("scene", "", uint64(revision)+3)
	}
	state = p.snapshot(0, true, maxEvents+2)
	if !state.Gap || len(state.Events) != 0 || state.Sequence != maxEvents+1 {
		t.Fatalf("expired cursor was accepted: %+v", state)
	}
}
