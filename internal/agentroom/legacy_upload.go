package agentroom

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/cipher"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

type LegacyUpload struct {
	Room      string
	Attempted bool
	Asset     LegacyUploadAsset
}

// LegacyUploadAsset is ready for publication only after a successful upload
// result. The same identifiers can be retained privately as an attempt record.
type LegacyUploadAsset struct {
	ID     string `json:"id"`
	MIME   string `json:"mime_type"`
	Size   int    `json:"bytes"`
	Digest string `json:"sha256"`
}

// UploadLegacyAsset checks the room key against a peer snapshot, reserves a
// random path with the caller's local attempt guard, and performs at most one
// PUT. The pinned storage backend does not implement server-side create-only.
func UploadLegacyAsset(relay, inviteFile, origin, request string, data []byte, reserve func(string, LegacyUploadAsset) error) (LegacyUpload, error) {
	var result LegacyUpload
	if !requestPattern.MatchString(request) || reserve == nil {
		return result, &Failure{"INVALID_INPUT"}
	}
	storage, err := NewClient(origin)
	if err != nil {
		return result, err
	}
	if len(data) > LegacyAssetInputMax {
		return result, &Failure{"LIMIT_EXCEEDED"}
	}
	mime, err := assetRasterMIME(data, "", legacyAssetMaxSide, legacyAssetMaxPixels)
	if err != nil {
		return result, err
	}
	observation, aead, err := readLegacy(relay, inviteFile, 5*time.Second, 0)
	if err != nil {
		return result, err
	}
	result.Room = observation.Room
	asset := LegacyUploadAsset{ID: hex.EncodeToString(randBytes(20)), MIME: mime, Size: len(data), Digest: AssetID(data)}
	body, err := encodeLegacyAsset(aead, asset, data)
	if err != nil {
		return result, err
	}
	if err := reserve(result.Room, asset); err != nil {
		return result, err
	}

	// A fresh name and absence check avoid knowingly overwriting an object.
	// They cannot fence a concurrent writer on an unconditional PUT backend.
	ctx := context.Background()
	if err := checkLegacyAssetVacant(ctx, storage, asset.ID); err != nil {
		return result, err
	}
	result.Attempted = true
	if err := putLegacyAssetEnvelope(ctx, storage, asset.ID, body); err != nil {
		return result, err
	}
	stored, storedMIME, err := fetchLegacyAsset(ctx, storage, aead, asset.ID)
	if err != nil {
		var failure *Failure
		if errors.As(err, &failure) && (failure.Code == "DISCONNECTED" || failure.Code == "RESOURCE_UNAVAILABLE") {
			return result, &Failure{"UNCONFIRMED"}
		}
		return result, err
	}
	if storedMIME != asset.MIME || !bytes.Equal(stored, data) {
		return result, &Failure{"CONFLICT"}
	}
	result.Asset = asset
	return result, nil
}

func checkLegacyAssetVacant(ctx context.Context, storage *Client, id string) error {
	res, err := legacyAssetRequest(ctx, storage, http.MethodGet, id, nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusNotFound:
		return nil
	case res.StatusCode >= 200 && res.StatusCode < 300:
		return &Failure{"CONFLICT"}
	case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden:
		return &Failure{"ACCESS_DENIED"}
	case res.StatusCode >= 500:
		return &Failure{"DISCONNECTED"}
	default:
		return &Failure{"UNSUPPORTED_PROFILE"}
	}
}

func putLegacyAssetEnvelope(ctx context.Context, storage *Client, id string, body []byte) error {
	res, err := legacyAssetRequest(ctx, storage, http.MethodPut, id, bytes.NewReader(body))
	if err != nil {
		return &Failure{"UNCONFIRMED"}
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode >= 200 && res.StatusCode < 300:
		return nil
	case res.StatusCode == http.StatusConflict || res.StatusCode == http.StatusPreconditionFailed:
		return &Failure{"CONFLICT"}
	case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden:
		return &Failure{"ACCESS_DENIED"}
	case res.StatusCode == http.StatusRequestEntityTooLarge:
		return &Failure{"LIMIT_EXCEEDED"}
	case res.StatusCode >= 300 && res.StatusCode < 400:
		return &Failure{"UNSUPPORTED_PROFILE"}
	default:
		return &Failure{"UNCONFIRMED"}
	}
}

func encodeLegacyAsset(aead cipher.AEAD, asset LegacyUploadAsset, data []byte) ([]byte, error) {
	dataURL := "data:" + asset.MIME + ";base64," + base64.StdEncoding.EncodeToString(data)
	if len(dataURL) > legacyAssetURLMax {
		return nil, &Failure{"LIMIT_EXCEEDED"}
	}
	now := time.Now().UnixMilli()
	metadata, err := json.Marshal(struct {
		ID            string `json:"id"`
		MIME          string `json:"mimeType"`
		Created       int64  `json:"created"`
		LastRetrieved int64  `json:"lastRetrieved"`
	}{asset.ID, asset.MIME, now, now})
	if err != nil {
		return nil, err
	}
	var compressed bytes.Buffer
	writer := zlib.NewWriter(&compressed)
	_, err = writer.Write(packLegacyAsset(metadata, []byte(dataURL)))
	if err != nil {
		_ = writer.Close()
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	iv := randBytes(aead.NonceSize())
	sealed := aead.Seal(nil, iv, compressed.Bytes(), nil)
	wire := packLegacyAsset([]byte(`{"version":2,"compression":"pako@1","encryption":"AES-GCM"}`), iv, sealed)
	if len(wire) > legacyAssetWireMax {
		return nil, &Failure{"LIMIT_EXCEEDED"}
	}
	return wire, nil
}

func packLegacyAsset(chunks ...[]byte) []byte {
	frame := binary.BigEndian.AppendUint32(nil, 1)
	for _, chunk := range chunks {
		frame = binary.BigEndian.AppendUint32(frame, uint32(len(chunk)))
		frame = append(frame, chunk...)
	}
	return frame
}
