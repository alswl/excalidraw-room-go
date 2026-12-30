package agentroom

import (
	"bytes"
	"context"
	"crypto/cipher"
	"encoding/json"
	"errors"
	"slices"
	"time"
	"unicode/utf8"
)

const (
	legacyScenePath        = "/api/v2/rooms/"
	legacySceneVersionSize = 4
	LegacyStorageScope     = "storage_snapshot"
	LegacyStorageSource    = "http_storage"
)

// ReadLegacyStoredScene reads the explicitly selected HTTP snapshot using a
// private legacy invite. It opens no relay connection.
func ReadLegacyStoredScene(inviteFile, origin string, timeout time.Duration) (LegacyObservation, error) {
	result := storedLegacyObservation("")
	if !validLegacyStorageTimeout(timeout) {
		return result, &Failure{"INVALID_INPUT"}
	}
	storage, room, aead, err := legacyStorageInputs(inviteFile, origin)
	if err != nil {
		return result, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return observeLegacyStorage(ctx, storage, room, aead)
}

type LegacyStoredAsset struct {
	Observation LegacyObservation
	AssetState  string
	Data        []byte
	MIME        string
}

// ReadLegacyStoredAsset downloads only assets referenced by live images in
// the authenticated, explicitly selected stored document.
func ReadLegacyStoredAsset(inviteFile, origin, id string, timeout time.Duration) (LegacyStoredAsset, error) {
	result := LegacyStoredAsset{Observation: storedLegacyObservation("")}
	if !legacyRoomPattern.MatchString(id) || !validLegacyStorageTimeout(timeout) {
		return result, &Failure{"INVALID_INPUT"}
	}
	storage, room, aead, err := legacyStorageInputs(inviteFile, origin)
	if err != nil {
		return result, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	result.Observation, err = observeLegacyStorage(ctx, storage, room, aead)
	if err != nil {
		return result, err
	}
	referenced, err := legacyAssetReferenced(result.Observation, id)
	if err != nil {
		return result, err
	}
	if !referenced {
		result.AssetState = "not_referenced"
		return result, &Failure{"RESOURCE_UNAVAILABLE"}
	}
	result.Data, result.MIME, err = fetchLegacyAsset(ctx, storage, aead, id)
	result.AssetState = "verified"
	if err != nil {
		result.AssetState = "unverified"
		var failure *Failure
		if errors.As(err, &failure) && failure.Code == "RESOURCE_UNAVAILABLE" {
			result.AssetState = "storage_missing"
		}
	}
	return result, err
}

func validLegacyStorageTimeout(timeout time.Duration) bool {
	return timeout >= 100*time.Millisecond && timeout <= 30*time.Second
}

func legacyStorageInputs(inviteFile, origin string) (*Client, string, cipher.AEAD, error) {
	storage, err := NewClient(origin)
	if err != nil {
		return nil, "", nil, err
	}
	// Storage-only reads have an operation-wide deadline on their requests.
	// Leave the shared client's per-request timeout intact for other modes.
	storage.http.Timeout = 0
	room, aead, err := readLegacyInvite(inviteFile)
	return storage, room, aead, err
}

func storedLegacyObservation(room string) LegacyObservation {
	return LegacyObservation{Profile: "legacy", Room: room, State: "awaiting_snapshot", Scope: LegacyStorageScope}
}

func observeLegacyStorage(ctx context.Context, storage *Client, room string, aead cipher.AEAD) (LegacyObservation, error) {
	result := storedLegacyObservation(room)
	body, err := getLegacyStorageEnvelope(ctx, storage, legacyScenePath, room, legacyFrameLimit)
	var failure *Failure
	if (err == nil && len(body) == 0) || (errors.As(err, &failure) && failure.Code == "RESOURCE_UNAVAILABLE") {
		result.State = "storage_missing"
		return result, &Failure{"UNSYNCED"}
	}
	if err != nil {
		return result, err
	}
	headerSize := legacySceneVersionSize + aead.NonceSize()
	if len(body) < headerSize+aead.Overhead() {
		return result, &Failure{"INVALID_INPUT"}
	}
	// The clear counter precedes the nonce in the browser frame. It is not
	// evidence of a commit and is not used to accept the decrypted document.
	data, err := aead.Open(nil, body[legacySceneVersionSize:headerSize], body[headerSize:], nil)
	if err != nil {
		return result, &Failure{"KEY_REJECTED"}
	}
	var elements []Element
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if !utf8.Valid(data) || !uniqueKeys(decoder, 0) || json.Unmarshal(data, &elements) != nil {
		return result, &Failure{"INVALID_INPUT"}
	}
	if err := validateLegacyElements(elements); err != nil {
		return result, err
	}
	result.Source = LegacyStorageSource
	result.State = "ready_empty"
	if slices.ContainsFunc(elements, liveElement) {
		result.State = "ready"
	}
	return result.withStoredOrder(elements), nil
}
