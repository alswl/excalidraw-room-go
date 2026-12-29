package agentroom

import (
	"bytes"
	"compress/zlib"
	"crypto/cipher"
	"encoding/binary"
	"encoding/json"
	"image"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	legacyAssetPath     = "/api/v2/files/"
	legacyAssetWireMax  = 4 << 20
	legacyAssetURLMax   = 3 << 20
	legacyAssetMetaMax  = 16 << 10
	legacyAssetPlainMax = legacyAssetURLMax + legacyAssetMetaMax + 12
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
	elements, err := observation.Document.Elements()
	if err != nil {
		return nil, "", err
	}
	for _, element := range elements {
		if liveElement(element) && field[string](element, "type") == "image" && field[string](element, "fileId") == id {
			body, err := getLegacyAssetEnvelope(storage, id)
			if err != nil {
				return nil, "", err
			}
			return decodeLegacyAsset(body, aead, id)
		}
	}
	return nil, "", &Failure{"RESOURCE_UNAVAILABLE"}
}

func getLegacyAssetEnvelope(storage *Client, id string) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, storage.endpoint+legacyAssetPath+id, nil)
	if err != nil {
		return nil, &Failure{"INVALID_INPUT"}
	}
	req.Header.Set("Accept-Encoding", "identity")
	res, err := storage.http.Do(req)
	if err != nil {
		return nil, &Failure{"DISCONNECTED"}
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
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
	if res.ContentLength > legacyAssetWireMax {
		return nil, &Failure{"LIMIT_EXCEEDED"}
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, legacyAssetWireMax+1))
	if err != nil {
		return nil, &Failure{"DISCONNECTED"}
	}
	if len(body) > legacyAssetWireMax {
		return nil, &Failure{"LIMIT_EXCEEDED"}
	}
	return body, nil
}

func decodeLegacyAsset(body []byte, aead cipher.AEAD, id string) ([]byte, string, error) {
	chunks, err := splitLegacyAsset(body, 3)
	if err != nil {
		return nil, "", err
	}
	if len(chunks[0]) > 1024 {
		return nil, "", &Failure{"LIMIT_EXCEEDED"}
	}
	encoding, err := decodeLegacyAssetMetadata(chunks[0])
	if err != nil {
		return nil, "", err
	}
	if field[int](encoding, "version") != 2 || field[string](encoding, "compression") != "pako@1" ||
		field[string](encoding, "encryption") != "AES-GCM" {
		return nil, "", &Failure{"UNSUPPORTED_PROFILE"}
	}
	if len(chunks[1]) != aead.NonceSize() || len(chunks[2]) < aead.Overhead() {
		return nil, "", &Failure{"INVALID_INPUT"}
	}
	compressed, err := aead.Open(nil, chunks[1], chunks[2], nil)
	if err != nil {
		return nil, "", &Failure{"KEY_REJECTED"}
	}
	plain, err := inflateLegacyAsset(compressed)
	if err != nil {
		return nil, "", err
	}
	contents, err := splitLegacyAsset(plain, 2)
	if err != nil {
		return nil, "", err
	}
	if len(contents[0]) > legacyAssetMetaMax || len(contents[1]) > legacyAssetURLMax {
		return nil, "", &Failure{"LIMIT_EXCEEDED"}
	}
	metadata, err := decodeLegacyAssetMetadata(contents[0])
	if err != nil {
		return nil, "", err
	}
	file := assetRecord{ID: field[string](metadata, "id"), MIME: field[string](metadata, "mimeType"), URL: string(contents[1])}
	if file.ID == "" || file.MIME == "" {
		return nil, "", &Failure{"INVALID_INPUT"}
	}
	if file.ID != id {
		return nil, "", &Failure{"CONFLICT"}
	}
	if file.MIME != "image/png" && file.MIME != "image/jpeg" {
		return nil, "", &Failure{"UNSUPPORTED_PROFILE"}
	}
	data, err := file.bytes()
	if err != nil {
		return nil, "", err
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || "image/"+format != file.MIME {
		return nil, "", &Failure{"INVALID_INPUT"}
	}
	if config.Width <= 0 || config.Height <= 0 || config.Width > 4096 || config.Height > 4096 ||
		config.Width*config.Height > 8_000_000 {
		return nil, "", &Failure{"LIMIT_EXCEEDED"}
	}
	if _, _, err := image.Decode(bytes.NewReader(data)); err != nil {
		return nil, "", &Failure{"INVALID_INPUT"}
	}
	return data, file.MIME, nil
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
