package agentroom

import (
	"encoding/base64"
	"encoding/json"
	"strings"
)

// ValidateImageResources checks that a snapshot can be returned as a complete
// local artifact. Tombstones do not require a retained image payload.
func (d Document) ValidateImageResources() error {
	elements, err := d.Elements()
	if err != nil {
		return err
	}
	files, err := readFiles(d)
	if err != nil {
		return err
	}
	return validateImageResources(elements, files)
}

func validateImageResources(elements []Element, files map[string]json.RawMessage) error {
	checked := make(map[string]bool)
	for _, element := range elements {
		if !liveElement(element) || field[string](element, "type") != "image" {
			continue
		}
		id := field[string](element, "fileId")
		if checked[id] {
			continue
		}
		var file struct {
			Mime string `json:"mimeType"`
			URL  string `json:"dataURL"`
		}
		if id == "" || files[id] == nil {
			return &Failure{"RESOURCE_UNAVAILABLE"}
		}
		if json.Unmarshal(files[id], &file) != nil {
			return &Failure{"INVALID_INPUT"}
		}
		if file.URL == "" {
			return &Failure{"RESOURCE_UNAVAILABLE"}
		}
		data, ok := strings.CutPrefix(file.URL, "data:"+file.Mime+";base64,")
		if !ok || !strings.HasPrefix(file.Mime, "image/") {
			return &Failure{"INVALID_INPUT"}
		}
		if data == "" {
			return &Failure{"RESOURCE_UNAVAILABLE"}
		}
		payload, err := base64.StdEncoding.Strict().DecodeString(data)
		if err != nil {
			return &Failure{"INVALID_INPUT"}
		}
		if len(payload) == 0 {
			return &Failure{"RESOURCE_UNAVAILABLE"}
		}
		checked[id] = true
	}
	return nil
}
