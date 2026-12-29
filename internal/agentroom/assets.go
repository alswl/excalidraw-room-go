package agentroom

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"image"
	"strings"
)

type mapFiles = map[string]json.RawMessage

type assetRecord struct {
	ID   string `json:"id"`
	MIME string `json:"mimeType"`
	URL  string `json:"dataURL"`
}

func AssetID(data []byte) string {
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

func (c *Client) AddAsset(invite Invite, request string, data []byte, preview bool) (Receipt, Change, bool, error) {
	mime, err := assetRasterMIME(data, "", 2048, 2_000_000)
	if err != nil {
		return Receipt{}, Change{}, false, err
	}
	id := AssetID(data)
	intent := struct {
		Kind string
		ID   string
	}{"asset-add", id}
	return c.mutate(invite, request, intent, preview, func(_ uint64, doc Document) (Change, error) {
		files, err := readFiles(doc)
		if err != nil {
			return Change{}, err
		}
		if files[id] != nil {
			existing, err := extractAsset(files, id)
			var record assetRecord
			if err != nil || !bytes.Equal(existing, data) ||
				json.Unmarshal(files[id], &record) != nil || record.MIME != mime {
				return Change{}, &Failure{"CONFLICT"}
			}
		} else {
			record := assetRecord{id, mime, "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)}
			files[id], err = json.Marshal(record)
			if err != nil {
				return Change{}, err
			}
			put(doc, "files", files)
		}
		return Change{FileIDs: map[string]string{"asset": id}, Affected: []string{}}, nil
	})
}

func (d Document) Asset(id string) ([]byte, error) {
	files, err := readFiles(d)
	if err != nil {
		return nil, err
	}
	return extractAsset(files, id)
}

func extractAsset(files mapFiles, id string) ([]byte, error) {
	var file assetRecord
	if id == "" || len(files[id]) == 0 {
		return nil, &Failure{"RESOURCE_UNAVAILABLE"}
	}
	if json.Unmarshal(files[id], &file) != nil || file.ID != id {
		return nil, &Failure{"INVALID_INPUT"}
	}
	return file.bytes()
}

func (file assetRecord) bytes() ([]byte, error) {
	if file.URL == "" {
		return nil, &Failure{"RESOURCE_UNAVAILABLE"}
	}
	encoded, ok := strings.CutPrefix(file.URL, "data:"+file.MIME+";base64,")
	if !ok || !strings.HasPrefix(file.MIME, "image/") {
		return nil, &Failure{"INVALID_INPUT"}
	}
	data, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return nil, &Failure{"INVALID_INPUT"}
	}
	if len(data) == 0 {
		return nil, &Failure{"RESOURCE_UNAVAILABLE"}
	}
	return data, nil
}

func assetRasterMIME(data []byte, expected string, maxSide, maxPixels int) (string, error) {
	config, format, err := image.DecodeConfig(bytes.NewReader(data))
	mime := "image/" + format
	if expected != "" && (err != nil || mime != expected) {
		return "", &Failure{"INVALID_INPUT"}
	}
	if err != nil || (format != "png" && format != "jpeg") {
		return "", &Failure{"UNSUPPORTED_PROFILE"}
	}
	if config.Width <= 0 || config.Height <= 0 || config.Width > maxSide || config.Height > maxSide ||
		config.Width*config.Height > maxPixels {
		return "", &Failure{"LIMIT_EXCEEDED"}
	}
	if _, _, err := image.Decode(bytes.NewReader(data)); err != nil {
		return "", &Failure{"INVALID_INPUT"}
	}
	return mime, nil
}
