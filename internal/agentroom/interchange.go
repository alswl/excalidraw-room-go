package agentroom

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"maps"
	"slices"
	"time"
)

const maxSeedFiles = 32

type SeedDrawing struct {
	Elements []Element          `json:"elements"`
	Files    map[string]Element `json:"files"`
}

func imageReferences(elements []Element) (map[string][]string, error) {
	refs := make(map[string][]string)
	for _, e := range elements {
		if field[string](e, "type") != "image" || field[bool](e, "isDeleted") {
			continue
		}
		key := field[string](e, "fileId")
		if !roomPattern.MatchString(key) {
			return nil, failure("INVALID_FILE_REFERENCE")
		}
		refs[key] = append(refs[key], id(e))
	}
	return refs, nil
}

func uploadSeedFiles(ctx context.Context, invite Invite, source SeedDrawing, storage *HTTPStorage) ([]Element, map[string]string, error) {
	refs, err := imageReferences(source.Elements)
	if err != nil {
		return nil, nil, err
	}
	if len(refs) == 0 {
		return source.Elements, nil, nil
	}
	if storage == nil {
		return nil, nil, failure("IMAGE_STORAGE_UNVERIFIED")
	}
	if len(refs) > maxSeedFiles {
		return nil, nil, failure("LIMIT_EXCEEDED")
	}
	keys := slices.Sorted(maps.Keys(refs))
	replacements := make(map[string]string, len(refs))
	files := make([]storedFile, 0, len(refs))
	for _, oldID := range keys {
		if source.Files[oldID] == nil {
			return nil, nil, failure("RESOURCE_UNAVAILABLE")
		}
		file, err := parseImageFile(source.Files[oldID], oldID)
		if err != nil {
			return nil, nil, err
		}
		var random [20]byte
		rand.Read(random[:])
		newID := hex.EncodeToString(random[:])
		replacements[oldID] = newID
		file.record = maps.Clone(file.record)
		file.record.set("id", newID)
		if field[int64](file.record, "created") <= 0 {
			file.record.set("created", time.Now().UnixMilli())
		}
		files = append(files, file)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	verified := make(map[string]string, len(refs))
	for _, file := range files {
		actual, err := storage.putVerified(ctx, invite.aead, file)
		if err != nil {
			return nil, nil, err
		}
		evidence := actual.evidence(nil)
		verified[evidence.ID] = evidence.Digest
	}
	elements := slices.Clone(source.Elements)
	for i, e := range elements {
		if field[string](e, "type") != "image" {
			continue
		}
		if fileID := replacements[field[string](e, "fileId")]; fileID != "" {
			elements[i] = maps.Clone(e)
			elements[i].set("fileId", fileID)
			if !field[bool](e, "isDeleted") {
				elements[i].set("status", "saved")
			}
		}
	}
	return elements, verified, nil
}

func (s *Session) coldFiles(ctx context.Context, refs map[string][]string, known map[string]string) (map[string]Element, map[string]string, error) {
	loaded := make(map[string]Element, len(refs))
	verified := make(map[string]string, len(refs))
	if len(refs) == 0 {
		return loaded, verified, nil
	}
	if s.storage == nil {
		return nil, nil, failure("IMAGE_STORAGE_UNVERIFIED")
	}
	if len(refs) > maxSeedFiles {
		return nil, nil, failure("LIMIT_EXCEEDED")
	}
	ctx, cancel := context.WithTimeout(ctx, assetTimeout)
	defer cancel()
	size := 0
	for _, key := range slices.Sorted(maps.Keys(refs)) {
		file, err := s.storage.read(ctx, s.invite.aead, key)
		if err != nil {
			return nil, nil, err
		}
		digest := file.evidence(nil).Digest
		if known[key] != "" && known[key] != digest {
			return nil, nil, failure("STORAGE_CONTENT_MISMATCH")
		}
		size += len(file.record["dataURL"])
		if size > 8<<20 {
			return nil, nil, failure("LIMIT_EXCEEDED")
		}
		loaded[key] = file.record
		verified[key] = digest
	}
	return loaded, verified, nil
}

// ExportFiles cold-reads the files referenced by the same scene snapshot
// used for an export. Standalone asset evidence also requires a live replica.
func (s *Session) ExportFiles(ctx context.Context, snapshot Snapshot) (map[string]Element, error) {
	refs, err := imageReferences(snapshot.Elements)
	if err != nil {
		return nil, err
	}
	files, _, err := s.coldFiles(ctx, refs, snapshot.verifiedFiles)
	return files, err
}

func (s *Session) ReadAsset(ctx context.Context, key string) (AssetEvidence, error) {
	var result AssetEvidence
	snapshot, err := s.Snapshot(ctx)
	if err != nil {
		return result, err
	}
	if snapshot.State != "ready" {
		return result, failure("UNSYNCED")
	}
	refs, err := imageReferences(snapshot.Elements)
	if err != nil {
		return result, err
	}
	imageIDs := refs[key]
	if len(imageIDs) == 0 {
		return result, failure("RESOURCE_UNAVAILABLE")
	}
	if s.storage == nil {
		return result, failure("IMAGE_STORAGE_UNVERIFIED")
	}
	file, err := s.storage.read(ctx, s.invite.aead, key)
	if err != nil {
		return result, err
	}
	result = file.evidence(imageIDs)
	err = s.call(ctx, func(r *replica) error {
		current, err := imageReferences(r.elements)
		if err != nil {
			return err
		}
		if !r.ready || r.snapshot.Connection != snapshot.Connection || !slices.Equal(current[key], imageIDs) {
			return failure("CONFLICT")
		}
		if old := r.verifiedFiles[key]; old != "" && old != result.Digest {
			return failure("STORAGE_CONTENT_MISMATCH")
		}
		r.verifiedFiles[key] = result.Digest
		return nil
	})
	return result, err
}
