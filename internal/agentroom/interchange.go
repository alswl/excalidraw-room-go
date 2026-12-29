package agentroom

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"slices"
)

type Import struct {
	ID      string
	Source  Document
	Replace bool
	Confirm string
}

func ReadImportDocument(data []byte) (Document, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if !uniqueKeys(decoder, 0) {
		return nil, &Failure{"INVALID_INPUT"}
	}
	return ReadDocument(data)
}

func uniqueKeys(decoder *json.Decoder, depth int) bool {
	if depth > 256 {
		return false
	}
	token, err := decoder.Token()
	if err != nil {
		return false
	}
	delimiter, composite := token.(json.Delim)
	if !composite {
		return true
	}
	var close json.Delim
	switch delimiter {
	case '{':
		close = '}'
		seen := make(map[string]bool)
		for decoder.More() {
			raw, err := decoder.Token()
			key, ok := raw.(string)
			if err != nil || !ok || seen[key] || !uniqueKeys(decoder, depth+1) {
				return false
			}
			seen[key] = true
		}
	case '[':
		close = ']'
		for decoder.More() {
			if !uniqueKeys(decoder, depth+1) {
				return false
			}
		}
	default:
		return false
	}
	token, err = decoder.Token()
	return err == nil && token == close
}

func (c *Client) Import(invite Invite, input Import, preview bool) (Receipt, Change, bool, error) {
	if input.Replace && input.Confirm == "" && !preview {
		return Receipt{}, Change{}, false, &Failure{"CONFIRMATION_REQUIRED"}
	}
	intent := struct {
		Kind string
		Import
	}{"import", input}
	return c.mutate(invite, input.ID, intent, preview, func(revision uint64, doc Document) (Change, error) {
		token := ""
		if input.Replace {
			var err error
			token, err = invite.intentDigest(struct {
				Kind     string
				ID       string
				Revision uint64
				Source   Document
			}{"replace-preview", input.ID, revision, input.Source})
			if err != nil {
				return Change{}, err
			}
			if !preview && token != input.Confirm {
				return Change{}, &Failure{"CONFIRMATION_REQUIRED"}
			}
		}
		change, err := doc.merge(invite.Room, input)
		if err != nil {
			return Change{}, err
		}
		change.ReplaceToken = token
		change.BaseRevision = revision
		return change, nil
	})
}

func (d Document) merge(room string, input Import) (Change, error) {
	if field[string](Element(input.Source), "type") != "excalidraw" {
		return Change{}, &Failure{"INVALID_INPUT"}
	}
	current, err := d.Elements()
	if err != nil {
		return Change{}, err
	}
	incoming, err := input.Source.Elements()
	if err != nil {
		return Change{}, err
	}
	if len(current)+len(incoming) > maxElements {
		return Change{}, &Failure{"LIMIT_EXCEEDED"}
	}
	change := Change{
		IDs:      remapIDs(room, input.ID, "element", elementIDs(current), elementIDs(incoming)),
		GroupIDs: remapIDs(room, input.ID, "group", groupIDs(current), groupIDs(incoming)),
	}
	files, err := readFiles(d)
	if err != nil {
		return Change{}, err
	}
	incomingFiles, err := readFiles(input.Source)
	if err != nil {
		return Change{}, err
	}
	fileIDs := fileKeys(incomingFiles)
	change.FileIDs = remapIDs(room, input.ID, "file", fileKeys(files), fileIDs)
	for _, oldID := range fileIDs {
		record := incomingFiles[oldID]
		id := change.FileIDs[oldID]
		if id != oldID {
			var file Element
			if json.Unmarshal(record, &file) != nil || file == nil {
				return Change{}, &Failure{"INVALID_INPUT"}
			}
			put(file, "id", id)
			record, _ = json.Marshal(file)
		}
		files[id] = record
	}
	for _, element := range incoming {
		if err := remapElement(element, change, field[bool](element, "isDeleted")); err != nil {
			return Change{}, err
		}
		if !input.Replace && len(current) != 0 && len(element["index"]) != 0 {
			put(element, "index", nil)
		}
		change.Affected = append(change.Affected, field[string](element, "id"))
	}
	if err := validateImportReferences(incoming, files); err != nil {
		return Change{}, err
	}
	if input.Replace {
		for _, element := range current {
			if field[bool](element, "isDeleted") {
				continue
			}
			if err := advanceElement(element, input.ID); err != nil {
				return Change{}, err
			}
			put(element, "isDeleted", true)
			change.Affected = append(change.Affected, field[string](element, "id"))
		}
		previous := Document{}
		for key, value := range d {
			switch key {
			case "type", "version", "elements", "files":
			default:
				previous[key] = value
			}
			delete(d, key)
		}
		for key, value := range input.Source {
			d[key] = value
		}
		if err := d.archiveMetadata("x-agentroom-prior-"+input.ID, previous); err != nil {
			return Change{}, err
		}
	} else if err := d.mergeMetadata(input); err != nil {
		return Change{}, err
	}
	put(d, "elements", append(current, incoming...))
	put(d, "files", files)
	slices.Sort(change.Affected)
	return change, nil
}

func (d Document) mergeMetadata(input Import) error {
	collisions := Document{}
	for key, value := range input.Source {
		switch key {
		case "type", "version", "elements", "files":
			continue
		}
		if previous, exists := d[key]; !exists {
			d[key] = value
		} else if !bytes.Equal(previous, value) {
			collisions[key] = value
		}
	}
	return d.archiveMetadata("x-agentroom-import-"+input.ID, collisions)
}

func (d Document) archiveMetadata(key string, metadata Document) error {
	if len(metadata) == 0 {
		return nil
	}
	if _, exists := d[key]; exists {
		return &Failure{"CONFLICT"}
	}
	put(d, key, metadata)
	return nil
}

func readFiles(d Document) (map[string]json.RawMessage, error) {
	files := make(map[string]json.RawMessage)
	if raw, ok := d["files"]; ok && json.Unmarshal(raw, &files) != nil {
		return nil, &Failure{"INVALID_INPUT"}
	}
	if files == nil {
		files = make(map[string]json.RawMessage)
	}
	for id, raw := range files {
		var record Element
		if id == "" || json.Unmarshal(raw, &record) != nil || field[string](record, "id") != id {
			return nil, &Failure{"INVALID_INPUT"}
		}
	}
	return files, nil
}

func fileKeys(files map[string]json.RawMessage) []string {
	ids := make([]string, 0, len(files))
	for id := range files {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func elementIDs(elements []Element) []string {
	ids := make([]string, 0, len(elements))
	for _, e := range elements {
		ids = append(ids, field[string](e, "id"))
	}
	return ids
}

func groupIDs(elements []Element) []string {
	seen := make(map[string]bool)
	var ids []string
	for _, e := range elements {
		for _, id := range field[[]string](e, "groupIds") {
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	return ids
}

func remapIDs(room, request, kind string, existing, incoming []string) map[string]string {
	target := make(map[string]bool, len(existing))
	for _, id := range existing {
		target[id] = true
	}
	reserved := make(map[string]bool, len(existing)+len(incoming))
	for _, ids := range [][]string{existing, incoming} {
		for _, id := range ids {
			reserved[id] = true
		}
	}
	result := make(map[string]string, len(incoming))
	for _, old := range incoming {
		id := old
		if target[old] {
			id = freshID(room, request, kind, old, reserved)
		}
		result[old] = id
	}
	return result
}

func freshID(room, request, kind, old string, reserved map[string]bool) string {
	sum := sha256.Sum256([]byte(room + "/" + request + "/" + kind + "/" + old))
	id := hex.EncodeToString(sum[:10])
	for reserved[id] {
		sum = sha256.Sum256(sum[:])
		id = hex.EncodeToString(sum[:10])
	}
	reserved[id] = true
	return id
}

func remapElement(e Element, change Change, detach bool) error {
	for _, key := range []string{"id", "containerId", "frameId", "fileId"} {
		ids := change.IDs
		if key == "fileId" {
			ids = change.FileIDs
		}
		// Historical links may be absent from an exported tombstone. Never
		// resolve a missing link against a destination element or resource.
		if err := remapField(e, key, ids, detach && (key != "fileId" || !liveElement(e))); err != nil {
			return err
		}
	}
	if raw, ok := e["groupIds"]; ok && !bytes.Equal(raw, []byte("null")) {
		var groups []string
		if json.Unmarshal(raw, &groups) != nil {
			return &Failure{"INVALID_INPUT"}
		}
		for i, old := range groups {
			id, ok := change.GroupIDs[old]
			if !ok || old == "" {
				return &Failure{"INVALID_INPUT"}
			}
			groups[i] = id
		}
		put(e, "groupIds", groups)
	}
	if err := remapBoundReferences(e, change.IDs, detach); err != nil {
		return err
	}
	for _, key := range []string{"startBinding", "endBinding"} {
		raw, ok := e[key]
		if !ok || bytes.Equal(raw, []byte("null")) {
			continue
		}
		var binding Element
		if json.Unmarshal(raw, &binding) != nil || field[string](binding, "elementId") == "" {
			return &Failure{"INVALID_INPUT"}
		}
		if err := remapField(binding, "elementId", change.IDs, detach); err != nil {
			return err
		}
		if field[string](binding, "elementId") == "" {
			put(e, key, nil)
		} else {
			put(e, key, binding)
		}
	}
	return nil
}

func remapField(e Element, key string, ids map[string]string, detach bool) error {
	raw, ok := e[key]
	if !ok || bytes.Equal(raw, []byte("null")) {
		return nil
	}
	var old string
	if json.Unmarshal(raw, &old) != nil || old == "" {
		return &Failure{"INVALID_INPUT"}
	}
	id, ok := ids[old]
	if !ok {
		if !detach {
			return &Failure{"CONFLICT"}
		}
		put(e, key, nil)
	} else if old != id {
		put(e, key, id)
	}
	return nil
}

func remapBoundReferences(e Element, ids map[string]string, detach bool) error {
	raw, ok := e["boundElements"]
	if !ok || bytes.Equal(raw, []byte("null")) {
		return nil
	}
	var references []Element
	if json.Unmarshal(raw, &references) != nil {
		return &Failure{"INVALID_INPUT"}
	}
	kept := references[:0]
	for _, ref := range references {
		if field[string](ref, "id") == "" {
			return &Failure{"INVALID_INPUT"}
		}
		if err := remapField(ref, "id", ids, detach); err != nil {
			return err
		}
		if field[string](ref, "id") != "" {
			kept = append(kept, ref)
		}
	}
	put(e, "boundElements", kept)
	return nil
}

func advanceVersion(element Element) error {
	version := field[int](element, "version")
	if version >= math.MaxInt32 {
		return &Failure{"LIMIT_EXCEEDED"}
	}
	put(element, "version", version+1)
	return nil
}
