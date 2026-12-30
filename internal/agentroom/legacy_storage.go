package agentroom

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/cipher"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	legacyAssetPath      = "/api/v2/files/"
	legacyAssetWireMax   = 4 << 20
	legacyAssetURLMax    = 3 << 20
	legacyAssetMetaMax   = 16 << 10
	legacyAssetPlainMax  = legacyAssetURLMax + legacyAssetMetaMax + 12
	legacyAssetMaxSide   = 4096
	legacyAssetMaxPixels = 8_000_000
	// LegacyAssetInputMax keeps the base64 data URL within the browser upload limit.
	LegacyAssetInputMax = (legacyAssetURLMax - len("data:image/jpeg;base64,")) / 4 * 3
)

// ReadLegacyAsset uses the same authenticated peer observation and local room
// key. The storage request carries only the file ID from a live image.
func ReadLegacyAsset(relay, inviteFile, origin, id string) ([]byte, string, error) {
	if origin == "" {
		return nil, "", &Failure{"UNSUPPORTED_PROFILE"}
	}
	storage, err := NewClient(origin)
	if err != nil {
		return nil, "", err
	}
	// The fork uses path segment IDs. Apply the same bounded ASCII alphabet
	// used for legacy room identifiers before constructing any storage URL.
	if !legacyRoomPattern.MatchString(id) {
		return nil, "", &Failure{"INVALID_INPUT"}
	}
	observation, aead, err := readLegacy(relay, inviteFile, 5*time.Second, 0)
	if err != nil {
		return nil, "", err
	}
	return readReferencedLegacyAsset(context.Background(), storage, aead, observation, id)
}

func readReferencedLegacyAsset(ctx context.Context, storage *Client, aead cipher.AEAD, observation LegacyObservation, id string) ([]byte, string, error) {
	referenced, err := legacyAssetReferenced(observation, id)
	if err != nil {
		return nil, "", err
	}
	if !referenced {
		return nil, "", &Failure{"RESOURCE_UNAVAILABLE"}
	}
	return fetchLegacyAsset(ctx, storage, aead, id)
}

func legacyAssetReferenced(observation LegacyObservation, id string) (bool, error) {
	elements, err := observation.Document.Elements()
	if err != nil {
		return false, err
	}
	for _, element := range elements {
		if liveElement(element) && field[string](element, "type") == "image" && field[string](element, "fileId") == id {
			return true, nil
		}
	}
	return false, nil
}

func fetchLegacyAsset(ctx context.Context, storage *Client, aead cipher.AEAD, id string) ([]byte, string, error) {
	file, err := fetchLegacyAssetRecord(ctx, storage, aead, id)
	return file.data, file.raster.MIME, err
}

type legacyAssetRecord struct {
	data     []byte
	raster   assetRecord
	metadata Element
}

func fetchLegacyAssetRecord(ctx context.Context, storage *Client, aead cipher.AEAD, id string) (legacyAssetRecord, error) {
	body, err := getLegacyAssetEnvelope(ctx, storage, id)
	if err != nil {
		return legacyAssetRecord{}, err
	}
	return decodeLegacyAsset(body, aead, id)
}

func legacyAssetRequest(ctx context.Context, storage *Client, method, id string, body io.Reader) (*http.Response, error) {
	return legacyStorageRequest(ctx, storage, method, legacyAssetPath, id, body)
}

func legacyStorageRequest(ctx context.Context, storage *Client, method, path, id string, body io.Reader) (*http.Response, error) {
	if !legacyRoomPattern.MatchString(id) {
		return nil, &Failure{"INVALID_INPUT"}
	}
	req, err := http.NewRequestWithContext(ctx, method, storage.endpoint+path+id, body)
	if err != nil {
		return nil, &Failure{"INVALID_INPUT"}
	}
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("Cache-Control", "no-cache")
	if method == http.MethodPut {
		req.Header.Set("Content-Type", "application/octet-stream")
		// A body without GetBody cannot be rewound for a transport retry.
		req.GetBody = nil
	}
	res, err := storage.http.Do(req)
	if err != nil {
		return nil, &Failure{"DISCONNECTED"}
	}
	return res, nil
}

func getLegacyAssetEnvelope(ctx context.Context, storage *Client, id string) ([]byte, error) {
	return getLegacyStorageEnvelope(ctx, storage, legacyAssetPath, id, legacyAssetWireMax)
}

func getLegacyStorageEnvelope(ctx context.Context, storage *Client, path, id string, limit int64) ([]byte, error) {
	res, err := legacyStorageRequest(ctx, storage, http.MethodGet, path, id, nil)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusNoContent:
		if path == legacyScenePath {
			return nil, nil
		}
		return nil, &Failure{"UNSUPPORTED_PROFILE"}
	case http.StatusNotFound, http.StatusGone:
		return nil, &Failure{"RESOURCE_UNAVAILABLE"}
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, &Failure{"ACCESS_DENIED"}
	case http.StatusRequestEntityTooLarge:
		return nil, &Failure{"LIMIT_EXCEEDED"}
	default:
		if res.StatusCode >= 500 {
			return nil, &Failure{"DISCONNECTED"}
		}
		return nil, &Failure{"UNSUPPORTED_PROFILE"}
	}
	if encoding := res.Header.Get("Content-Encoding"); encoding != "" && !strings.EqualFold(encoding, "identity") {
		return nil, &Failure{"UNSUPPORTED_PROFILE"}
	}
	if res.ContentLength > limit {
		return nil, &Failure{"LIMIT_EXCEEDED"}
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return nil, &Failure{"DISCONNECTED"}
	}
	if int64(len(body)) > limit {
		return nil, &Failure{"LIMIT_EXCEEDED"}
	}
	return body, nil
}

func decodeLegacyAsset(body []byte, aead cipher.AEAD, id string) (legacyAssetRecord, error) {
	chunks, err := splitLegacyAsset(body, 3)
	if err != nil {
		return legacyAssetRecord{}, err
	}
	if len(chunks[0]) > 1024 {
		return legacyAssetRecord{}, &Failure{"LIMIT_EXCEEDED"}
	}
	encoding, err := decodeLegacyAssetMetadata(chunks[0])
	if err != nil {
		return legacyAssetRecord{}, err
	}
	if field[int](encoding, "version") != 2 || field[string](encoding, "compression") != "pako@1" ||
		field[string](encoding, "encryption") != "AES-GCM" {
		return legacyAssetRecord{}, &Failure{"UNSUPPORTED_PROFILE"}
	}
	if len(chunks[1]) != aead.NonceSize() || len(chunks[2]) < aead.Overhead() {
		return legacyAssetRecord{}, &Failure{"INVALID_INPUT"}
	}
	compressed, err := aead.Open(nil, chunks[1], chunks[2], nil)
	if err != nil {
		return legacyAssetRecord{}, &Failure{"KEY_REJECTED"}
	}
	plain, err := inflateLegacyAsset(compressed)
	if err != nil {
		return legacyAssetRecord{}, err
	}
	contents, err := splitLegacyAsset(plain, 2)
	if err != nil {
		return legacyAssetRecord{}, err
	}
	if len(contents[0]) > legacyAssetMetaMax || len(contents[1]) > legacyAssetURLMax {
		return legacyAssetRecord{}, &Failure{"LIMIT_EXCEEDED"}
	}
	metadata, err := decodeLegacyAssetMetadata(contents[0])
	if err != nil {
		return legacyAssetRecord{}, err
	}
	file := assetRecord{ID: field[string](metadata, "id"), MIME: field[string](metadata, "mimeType"), URL: string(contents[1])}
	if file.ID == "" || file.MIME == "" {
		return legacyAssetRecord{}, &Failure{"INVALID_INPUT"}
	}
	if file.ID != id {
		return legacyAssetRecord{}, &Failure{"CONFLICT"}
	}
	if file.MIME != "image/png" && file.MIME != "image/jpeg" {
		return legacyAssetRecord{}, &Failure{"UNSUPPORTED_PROFILE"}
	}
	data, err := file.bytes()
	if err != nil {
		var failure *Failure
		if errors.As(err, &failure) && failure.Code == "RESOURCE_UNAVAILABLE" {
			// The envelope authenticated. An empty image is invalid content.
			return legacyAssetRecord{}, &Failure{"INVALID_INPUT"}
		}
		return legacyAssetRecord{}, err
	}
	if _, err := assetRasterMIME(data, file.MIME, legacyAssetMaxSide, legacyAssetMaxPixels); err != nil {
		return legacyAssetRecord{}, err
	}
	return legacyAssetRecord{data, file, metadata}, nil
}

func decodeLegacyAssetMetadata(data []byte) (Element, error) {
	var metadata Element
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if !utf8.Valid(data) || !uniqueKeys(decoder, 0) || json.Unmarshal(data, &metadata) != nil || metadata == nil {
		return nil, &Failure{"INVALID_INPUT"}
	}
	return metadata, nil
}

func splitLegacyAsset(data []byte, count int) ([][]byte, error) {
	if len(data) < 4 {
		return nil, &Failure{"INVALID_INPUT"}
	}
	if binary.BigEndian.Uint32(data) != 1 {
		return nil, &Failure{"UNSUPPORTED_PROFILE"}
	}
	data = data[4:]
	chunks := make([][]byte, count)
	for i := range chunks {
		if len(data) < 4 {
			return nil, &Failure{"INVALID_INPUT"}
		}
		length := binary.BigEndian.Uint32(data)
		data = data[4:]
		if uint64(length) > uint64(len(data)) {
			return nil, &Failure{"INVALID_INPUT"}
		}
		chunks[i], data = data[:length], data[length:]
	}
	if len(data) != 0 {
		return nil, &Failure{"INVALID_INPUT"}
	}
	return chunks, nil
}

func inflateLegacyAsset(compressed []byte) ([]byte, error) {
	source := bytes.NewReader(compressed)
	reader, err := zlib.NewReader(source)
	if err != nil {
		return nil, &Failure{"INVALID_INPUT"}
	}
	defer func() { _ = reader.Close() }()
	data, err := io.ReadAll(io.LimitReader(reader, legacyAssetPlainMax+1))
	if len(data) > legacyAssetPlainMax {
		return nil, &Failure{"LIMIT_EXCEEDED"}
	}
	if err != nil || source.Len() != 0 {
		return nil, &Failure{"INVALID_INPUT"}
	}
	return data, nil
}
