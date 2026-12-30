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
	if timeout < 100*time.Millisecond || timeout > 30*time.Second {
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

// ReadLegacyStoredAsset downloads only assets referenced by live images in
// the authenticated, explicitly selected stored document.
func ReadLegacyStoredAsset(inviteFile, origin, id string) ([]byte, string, error) {
	if !legacyRoomPattern.MatchString(id) {
		return nil, "", &Failure{"INVALID_INPUT"}
	}
	storage, room, aead, err := legacyStorageInputs(inviteFile, origin)
	if err != nil {
		return nil, "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	observation, err := observeLegacyStorage(ctx, storage, room, aead)
	if err != nil {
		return nil, "", err
	}
	return readReferencedLegacyAsset(ctx, storage, aead, observation, id)
}

func legacyStorageInputs(inviteFile, origin string) (*Client, string, cipher.AEAD, error) {
	storage, err := NewClient(origin)
	if err != nil {
		return nil, "", nil, err
	}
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
