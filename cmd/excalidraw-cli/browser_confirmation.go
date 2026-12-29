package main

import (
	"context"
	"flag"
	"regexp"
	"slices"
	"time"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
)

var browserTargetPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

const defaultBrowserWait = 5 * time.Second

type browserConfirmation struct {
	target  string
	timeout time.Duration
}

type browserConfirmationResult struct {
	Target         string `json:"target"`
	State          string `json:"state"`
	AssetsRequired bool   `json:"assets_required"`
	Assets         string `json:"assets,omitempty"`
}

func browserConfirmationFromFlags(options *flag.FlagSet, target string, timeout time.Duration) browserConfirmation {
	if timeout == 0 && !flagProvided(options, "timeout") {
		timeout = defaultBrowserWait
	}
	return browserConfirmation{target, timeout}
}

func (b browserConfirmation) valid() bool {
	return b.target != "" && b.timeout >= 100*time.Millisecond && b.timeout <= 30*time.Second
}

func (b browserConfirmation) status(endpoint, invitePath, request, sessionPath string) (response, error) {
	client, invite, err := openScopedRoom(endpoint, invitePath, sessionPath)
	if err != nil {
		return nil, err
	}
	receipt, change, lookupErr := client.Outcome(invite, request)
	result := response{"request_id": request, "room": invite.Room}
	if receipt.ID != "" {
		result["receipt"] = receipt
		result["confirmation"] = "room"
		if receipt.HasChange && lookupErr == nil {
			result["change"] = change
		}
	}
	if lookupErr != nil {
		return result, lookupErr
	}
	result["code"] = "COMMITTED"
	return result, b.wait(client, invite, result)
}

func (b browserConfirmation) wait(client *agentroom.Client, invite agentroom.Invite, result response) error {
	ctx, cancel := context.WithTimeout(context.Background(), b.timeout)
	defer cancel()
	receipt, _ := result["receipt"].(agentroom.Receipt)
	change, hasChange := result["change"].(agentroom.Change)
	needsAssets := browserAssetsRequired(ctx, client, invite, receipt, change, hasChange)
	evidence, err := client.WaitBrowserApplication(ctx, invite, b.target, receipt, needsAssets)
	report := browserConfirmationResult{
		Target: b.target, State: "unconfirmed", AssetsRequired: needsAssets, Assets: evidence.Assets,
	}
	if err == nil {
		report.State = "confirmed"
		result["confirmation"] = "browser"
	}
	result["browser_confirmation"] = report
	if err != nil {
		result["action"] = "Check request status with the original request ID and browser target."
		return &agentroom.Failure{Code: "UNCONFIRMED"}
	}
	return nil
}

// Only evidence tied to the exact committed root can waive asset readiness.
// When the head advances, a later canvas cannot establish that the old
// commit had no assets. A retained exact-head report with ready assets can
// still confirm it.
func browserAssetsRequired(ctx context.Context, client *agentroom.Client, invite agentroom.Invite, receipt agentroom.Receipt, change agentroom.Change, hasChange bool) bool {
	if !hasChange || len(change.FileIDs) != 0 {
		return true
	}
	root, doc, err := client.ReadContext(ctx, invite)
	if err != nil || root.Revision != receipt.Revision || agentroom.AssetID(root.Sealed) != receipt.Proposal {
		return true
	}
	elements, err := doc.Elements()
	return err != nil || slices.ContainsFunc(elements, func(element agentroom.Element) bool {
		return string(element["type"]) == `"image"` && string(element["isDeleted"]) != "true"
	})
}
