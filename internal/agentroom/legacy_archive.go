package agentroom

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"
)

// The strict create request encodes the sealed document in base64 alongside
// its 20-character room and epoch, 43-character bearer and initial revision.
const strictSeedEnvelopeBytes = len(`{"room":"","token":"","epoch":"","revision":1,"sealed":""}`) + 20 + 43 + 20

type LegacyArchive struct {
	Room            string
	ElementDigest   string
	RecheckedDigest string
	Files           int
	Data            []byte
}

// ArchiveLegacy builds a self-contained seed only if two authenticated scene
// observations agree. Storage reads happen between the observations.
func ArchiveLegacy(relay, inviteFile, origin string, timeout time.Duration) (LegacyArchive, error) {
	var result LegacyArchive
	endpoint, room, aead, err := legacyLiveInputs(relay, inviteFile, timeout)
	if err != nil {
		return result, err
	}
	result.Room = room
	var storage *Client
	if origin != "" {
		storage, err = NewClient(origin)
		if err != nil {
			return result, err
		}
	}

	initial := LegacyObservation{Profile: "legacy", State: "disconnected", Scope: "peer_observation"}
	first, err := observeLegacy(endpoint, room, aead, timeout, 0, initial)
	if err != nil {
		return result, err
	}
	if len(first.MissingRefs) != 0 {
		return result, &Failure{"RESOURCE_UNAVAILABLE"}
	}
	if len(first.Missing) != 0 && storage == nil {
		return result, &Failure{"UNSUPPORTED_PROFILE"}
	}
	elements := first.Document["elements"]
	result.ElementDigest = AssetID(elements)
	base, err := json.Marshal(first.Document)
	if err != nil {
		return result, err
	}
	// Bound work before fetching and as the embedded file records accumulate.
	sealedOverhead := aead.NonceSize() + aead.Overhead()
	fits := func(plain int) bool {
		return strictSeedEnvelopeBytes+base64.StdEncoding.EncodedLen(plain+sealedOverhead) <= MaxBody
	}
	if !fits(len(base)) {
		return result, &Failure{"LIMIT_EXCEEDED"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	files := make(mapFiles, len(first.Missing))
	size := len(base)
	for _, id := range first.Missing {
		file, err := fetchLegacyAssetRecord(ctx, storage, aead, id)
		if err != nil {
			return result, err
		}
		record, err := json.Marshal(archiveLegacyFile(file))
		if err != nil {
			return result, err
		}
		size += len(id) + len(record) + 3
		if len(files) != 0 {
			size++
		}
		if !fits(size) {
			return result, &Failure{"LIMIT_EXCEEDED"}
		}
		files[id] = record
	}

	second, err := observeLegacy(endpoint, room, aead, timeout, 0, initial)
	if err != nil {
		return result, err
	}
	result.RecheckedDigest = AssetID(second.Document["elements"])
	if !bytes.Equal(elements, second.Document["elements"]) {
		return result, &Failure{"CONFLICT"}
	}
	put(first.Document, "files", files)
	if err := first.Document.ValidateImageResources(); err != nil {
		return result, err
	}
	data, err := json.Marshal(first.Document)
	if err != nil {
		return result, err
	}
	if !fits(len(data)) {
		return result, &Failure{"LIMIT_EXCEEDED"}
	}
	result.Files = len(files)
	result.Data = append(data, '\n')
	return result, nil
}

func archiveLegacyFile(file legacyAssetRecord) Element {
	metadata := file.metadata
	// Drop case aliases of the known fields so readers that match JSON keys
	// case-insensitively use the validated ID, MIME and data URL.
	for key := range metadata {
		if strings.EqualFold(key, "id") || strings.EqualFold(key, "mimeType") || strings.EqualFold(key, "dataURL") {
			delete(metadata, key)
		}
	}
	put(metadata, "id", file.raster.ID)
	put(metadata, "mimeType", file.raster.MIME)
	put(metadata, "dataURL", file.raster.URL)
	return metadata
}
