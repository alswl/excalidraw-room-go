package agentroom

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

func validateImageResources(elements []Element, files mapFiles) error {
	checked := make(map[string]bool)
	for _, element := range elements {
		if !liveElement(element) || field[string](element, "type") != "image" {
			continue
		}
		id := field[string](element, "fileId")
		if checked[id] {
			continue
		}
		if _, err := extractAsset(files, id); err != nil {
			return err
		}
		checked[id] = true
	}
	return nil
}
