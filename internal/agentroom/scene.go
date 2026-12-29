package agentroom

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"sort"
	"strings"
	"time"
)

const maxElements = 1000

type Element map[string]json.RawMessage
type Document map[string]json.RawMessage

type Batch struct {
	Protocol int               `json:"protocol"`
	ID       string            `json:"id"`
	Expect   map[string]string `json:"expect,omitempty"`
	Ops      []Operation       `json:"ops"`
}

type Operation struct {
	Op        string   `json:"op"`
	ID        string   `json:"id"`
	X         *float64 `json:"x,omitempty"`
	Y         *float64 `json:"y,omitempty"`
	Width     float64  `json:"width,omitempty"`
	Height    float64  `json:"height,omitempty"`
	Text      *string  `json:"text,omitempty"`
	Start     string   `json:"start,omitempty"`
	End       string   `json:"end,omitempty"`
	Container string   `json:"container,omitempty"`
}

type Conflict struct {
	ID       string `json:"id"`
	Expected string `json:"expected"`
	Current  string `json:"current"`
}

func (Conflict) Error() string { return "CONFLICT" }

type Change struct {
	IDs      map[string]string `json:"ids"`
	Affected []string          `json:"affected"`
}

func put(e map[string]json.RawMessage, key string, value any) {
	e[key], _ = json.Marshal(value)
}

func field[T any](e Element, key string) (value T) {
	_ = json.Unmarshal(e[key], &value)
	return value
}

func ReadDocument(data []byte) (Document, error) {
	var doc Document
	if json.Unmarshal(data, &doc) != nil || doc == nil {
		return nil, &Failure{"INVALID_INPUT"}
	}
	if _, err := doc.Elements(); err != nil {
		return nil, err
	}
	return doc, nil
}

func EmptyDocument() Document {
	return Document{
		"type": json.RawMessage(`"excalidraw"`), "version": json.RawMessage(`2`),
		"elements": json.RawMessage(`[]`), "appState": json.RawMessage(`{}`),
		"files": json.RawMessage(`{}`),
	}
}

func (d Document) Elements() ([]Element, error) {
	var elements []Element
	if json.Unmarshal(d["elements"], &elements) != nil || elements == nil {
		return nil, &Failure{"INVALID_INPUT"}
	}
	if len(elements) > maxElements {
		return nil, &Failure{"LIMIT_EXCEEDED"}
	}
	seen := make(map[string]bool, len(elements))
	for _, e := range elements {
		id := field[string](e, "id")
		if id == "" || seen[id] {
			return nil, &Failure{"INVALID_INPUT"}
		}
		seen[id] = true
	}
	return elements, nil
}

func Tokens(elements []Element) map[string]string {
	result := make(map[string]string, len(elements))
	for _, e := range elements {
		result[field[string](e, "id")] = digest(e)
	}
	return result
}

func digest(value any) string {
	data, _ := json.Marshal(value)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (b Batch) Validate() error {
	if b.Protocol != Protocol || !requestPattern.MatchString(b.ID) || len(b.Ops) == 0 || len(b.Ops) > 100 {
		return &Failure{"INVALID_INPUT"}
	}
	for _, op := range b.Ops {
		if op.ID == "" || len(op.ID) > 128 {
			return &Failure{"INVALID_INPUT"}
		}
	}
	return nil
}

type edit struct {
	batch    Batch
	elements []Element
	index    map[string]Element
	tokens   map[string]string
	change   Change
	changed  map[string]bool
}

func (d Document) Apply(room string, b Batch) (Change, error) {
	if err := b.Validate(); err != nil {
		return Change{}, err
	}
	elements, err := d.Elements()
	if err != nil {
		return Change{}, err
	}
	e := edit{
		batch: b, elements: elements, index: make(map[string]Element),
		tokens: Tokens(elements), changed: make(map[string]bool),
		change: Change{IDs: make(map[string]string)},
	}
	for _, element := range elements {
		e.index[field[string](element, "id")] = element
	}
	for _, op := range b.Ops {
		if err := e.apply(room, op); err != nil {
			return Change{}, err
		}
	}
	if len(e.elements) > maxElements {
		return Change{}, &Failure{"LIMIT_EXCEEDED"}
	}
	for id := range e.changed {
		e.change.Affected = append(e.change.Affected, id)
		element := e.index[id]
		version := field[int](element, "version")
		if version >= math.MaxInt32 {
			return Change{}, &Failure{"LIMIT_EXCEEDED"}
		}
		put(element, "version", version+1)
		put(element, "updated", time.Now().UnixMilli())
		nonce := sha256.Sum256([]byte(b.ID + "/" + id))
		put(element, "versionNonce", binary.BigEndian.Uint32(nonce[:])&math.MaxInt32)
	}
	sort.Strings(e.change.Affected)
	put(d, "elements", e.elements)
	return e.change, nil
}

func (e *edit) checked(id string) (Element, error) {
	if resolved := e.change.IDs[id]; resolved != "" {
		id = resolved
	}
	element := e.index[id]
	token := e.tokens[id]
	if element == nil || (token != "" && e.batch.Expect[id] != token) {
		return nil, Conflict{id, e.batch.Expect[id], token}
	}
	if field[bool](element, "isDeleted") {
		return nil, &Failure{"TOMBSTONED"}
	}
	return element, nil
}

func (e *edit) mark(element Element) {
	e.changed[field[string](element, "id")] = true
}

func (e *edit) apply(room string, op Operation) error {
	switch op.Op {
	case "move", "set-text":
		return e.modify(op)
	case "rectangle", "text", "arrow":
		return e.create(room, op)
	default:
		return &Failure{"INVALID_INPUT"}
	}
}

func position(x, y *float64) bool {
	return x != nil && y != nil && math.Abs(*x) <= 1e6 && math.Abs(*y) <= 1e6
}

func validText(text *string) bool {
	return text != nil && strings.TrimSpace(*text) != "" && len(*text) <= 4096
}

func (e *edit) create(room string, op Operation) error {
	if !requestPattern.MatchString(op.ID) || e.change.IDs[op.ID] != "" || e.index[op.ID] != nil {
		return &Failure{"INVALID_INPUT"}
	}
	hash := sha256.Sum256([]byte(room + "/" + e.batch.ID + "/" + op.ID))
	id := hex.EncodeToString(hash[:10])
	if e.index[id] != nil {
		return Conflict{id, "", e.tokens[id]}
	}
	element := Element{}
	put(element, "id", id)
	put(element, "type", op.Op)
	put(element, "angle", 0)
	put(element, "strokeColor", "#1e1e1e")
	put(element, "backgroundColor", "transparent")
	put(element, "fillStyle", "solid")
	put(element, "strokeWidth", 2)
	put(element, "strokeStyle", "solid")
	put(element, "roughness", 1)
	put(element, "opacity", 100)
	put(element, "seed", binary.BigEndian.Uint32(hash[:])&math.MaxInt32)
	put(element, "isDeleted", false)
	put(element, "locked", false)
	put(element, "groupIds", []string{})
	put(element, "frameId", nil)
	put(element, "index", nil)
	put(element, "roundness", nil)
	put(element, "boundElements", []reference{})
	switch op.Op {
	case "rectangle":
		if !position(op.X, op.Y) || op.Width <= 0 || op.Height <= 0 || op.Width > 1e6 || op.Height > 1e6 {
			return &Failure{"INVALID_INPUT"}
		}
		put(element, "x", *op.X)
		put(element, "y", *op.Y)
		put(element, "width", op.Width)
		put(element, "height", op.Height)
	case "text":
		if !validText(op.Text) || (op.Container == "" && !position(op.X, op.Y)) {
			return &Failure{"INVALID_INPUT"}
		}
		textFields(element, *op.Text)
		put(element, "containerId", nil)
		if op.Container == "" {
			put(element, "x", *op.X)
			put(element, "y", *op.Y)
		} else {
			container, err := e.checked(op.Container)
			if err != nil {
				return err
			}
			if !isContainer(container) || field[bool](container, "locked") || slices.ContainsFunc(field[[]reference](container, "boundElements"), func(r reference) bool { return r.Type == "text" }) {
				return &Failure{"INVALID_INPUT"}
			}
			put(element, "containerId", field[string](container, "id"))
			centerText(element, container)
			if err := appendRef(container, reference{id, "text"}); err != nil {
				return err
			}
			e.mark(container)
		}
	case "arrow":
		start, err := e.checked(op.Start)
		if err != nil {
			return err
		}
		end, err := e.checked(op.End)
		if err != nil {
			return err
		}
		if field[string](start, "id") == field[string](end, "id") ||
			!bindable(start) || !bindable(end) {
			return &Failure{"INVALID_INPUT"}
		}
		arrowGeometry(element, start, end)
		put(element, "startBinding", endpoint(start))
		put(element, "endBinding", endpoint(end))
		put(element, "startArrowhead", nil)
		put(element, "endArrowhead", "arrow")
		put(element, "lastCommittedPoint", nil)
		put(element, "elbowed", false)
		for _, node := range []Element{start, end} {
			if err := appendRef(node, reference{id, "arrow"}); err != nil {
				return err
			}
			e.mark(node)
		}
	}
	e.elements = append(e.elements, element)
	e.index[id] = element
	e.change.IDs[op.ID] = id
	e.mark(element)
	return nil
}

type reference struct {
	ID   string `json:"id"`
	Type string `json:"type"`
}

func appendRef(element Element, ref reference) error {
	var refs []json.RawMessage
	if raw, exists := element["boundElements"]; exists && json.Unmarshal(raw, &refs) != nil {
		return &Failure{"INVALID_INPUT"}
	}
	newRef, _ := json.Marshal(ref)
	put(element, "boundElements", append(refs, newRef))
	return nil
}

func bindable(element Element) bool {
	width, height := field[float64](element, "width"), field[float64](element, "height")
	x, y := field[float64](element, "x"), field[float64](element, "y")
	return field[string](element, "type") == "rectangle" && !field[bool](element, "locked") &&
		field[float64](element, "angle") == 0 && width > 0 && width <= 1e6 && height > 0 && height <= 1e6 &&
		position(&x, &y)
}

func isContainer(element Element) bool {
	return bindable(element) || field[string](element, "type") == "arrow"
}

func endpoint(node Element) map[string]any {
	return map[string]any{"elementId": field[string](node, "id"), "focus": 0, "gap": 4}
}

func center(e Element) (float64, float64) {
	x, y := field[float64](e, "x"), field[float64](e, "y")
	if field[string](e, "type") == "arrow" {
		points := field[[][2]float64](e, "points")
		if len(points) == 2 {
			return x + (points[0][0]+points[1][0])/2, y + (points[0][1]+points[1][1])/2
		}
	}
	return x + field[float64](e, "width")/2, y + field[float64](e, "height")/2
}

func anchor(node Element, dx, dy float64) (float64, float64) {
	x, y := center(node)
	scale := 1 / math.Max(math.Abs(dx)/(field[float64](node, "width")/2+4),
		math.Abs(dy)/(field[float64](node, "height")/2+4))
	return x + dx*scale, y + dy*scale
}

func arrowGeometry(arrow, start, end Element) {
	sx, sy := center(start)
	ex, ey := center(end)
	dx, dy := ex-sx, ey-sy
	if dx == 0 && dy == 0 {
		dx = 1
	}
	sx, sy = anchor(start, dx, dy)
	ex, ey = anchor(end, -dx, -dy)
	put(arrow, "x", sx)
	put(arrow, "y", sy)
	put(arrow, "width", math.Abs(ex-sx))
	put(arrow, "height", math.Abs(ey-sy))
	put(arrow, "points", [][2]float64{{0, 0}, {ex - sx, ey - sy}})
}

func textFields(element Element, text string) {
	put(element, "fontFamily", 1)
	put(element, "fontSize", 20)
	put(element, "lineHeight", 1.25)
	put(element, "textAlign", "center")
	put(element, "verticalAlign", "middle")
	put(element, "autoResize", true)
	updateText(element, text)
}

func updateText(element Element, text string) {
	longest := 0
	lines := strings.Split(text, "\n")
	for _, line := range lines {
		longest = max(longest, len([]rune(line)))
	}
	fontSize := field[float64](element, "fontSize")
	lineHeight := field[float64](element, "lineHeight")
	if fontSize <= 0 || fontSize > 1e4 {
		fontSize = 20
	}
	if lineHeight <= 0 || lineHeight > 10 {
		lineHeight = 1.25
	}
	put(element, "text", text)
	put(element, "originalText", text)
	put(element, "width", fontSize*0.6*float64(longest))
	put(element, "height", fontSize*lineHeight*float64(len(lines)))
}

func centerText(text, container Element) {
	x, y := center(container)
	put(text, "x", x-field[float64](text, "width")/2)
	put(text, "y", y-field[float64](text, "height")/2)
}

func (e *edit) modify(op Operation) error {
	element, err := e.checked(op.ID)
	if err != nil {
		return err
	}
	if field[bool](element, "locked") {
		return &Failure{"INVALID_INPUT"}
	}
	switch op.Op {
	case "set-text":
		if field[string](element, "type") != "text" || !validText(op.Text) {
			return &Failure{"INVALID_INPUT"}
		}
		updateText(element, *op.Text)
		if id := field[string](element, "containerId"); id != "" {
			container, err := e.checked(id)
			if err != nil {
				return err
			}
			centerText(element, container)
		}
	case "move":
		if !position(op.X, op.Y) || !bindable(element) {
			return &Failure{"INVALID_INPUT"}
		}
		put(element, "x", *op.X)
		put(element, "y", *op.Y)
		if err := e.updateBindings(element); err != nil {
			return err
		}
	}
	e.mark(element)
	return nil
}

func (e *edit) updateBindings(container Element) error {
	var refs []reference
	if raw, ok := container["boundElements"]; ok && json.Unmarshal(raw, &refs) != nil {
		return &Failure{"INVALID_INPUT"}
	}
	for _, ref := range refs {
		target, err := e.checked(ref.ID)
		if err != nil {
			return err
		}
		if field[bool](target, "locked") || field[string](target, "type") != ref.Type {
			return &Failure{"INVALID_INPUT"}
		}
		switch ref.Type {
		case "text":
			if field[string](target, "containerId") != field[string](container, "id") {
				return &Failure{"INVALID_INPUT"}
			}
			centerText(target, container)
		case "arrow":
			if field[bool](target, "elbowed") || len(field[[][2]float64](target, "points")) != 2 {
				return &Failure{"INVALID_INPUT"}
			}
			start, end, err := e.arrowNodes(target)
			if err != nil {
				return err
			}
			if field[string](container, "id") != field[string](start, "id") &&
				field[string](container, "id") != field[string](end, "id") {
				return &Failure{"INVALID_INPUT"}
			}
			arrowGeometry(target, start, end)
			if err := e.updateLabels(target); err != nil {
				return err
			}
		default:
			return &Failure{"INVALID_INPUT"}
		}
		e.mark(target)
	}
	return nil
}

func (e *edit) arrowNodes(arrow Element) (Element, Element, error) {
	type binding struct {
		ElementID string `json:"elementId"`
	}
	start, err := e.checked(field[binding](arrow, "startBinding").ElementID)
	if err != nil {
		return nil, nil, err
	}
	end, err := e.checked(field[binding](arrow, "endBinding").ElementID)
	if err != nil {
		return nil, nil, err
	}
	if !bindable(start) || !bindable(end) {
		return nil, nil, &Failure{"INVALID_INPUT"}
	}
	return start, end, nil
}

func (e *edit) updateLabels(arrow Element) error {
	var refs []reference
	if raw, ok := arrow["boundElements"]; ok && json.Unmarshal(raw, &refs) != nil {
		return &Failure{"INVALID_INPUT"}
	}
	for _, ref := range refs {
		label, err := e.checked(ref.ID)
		if err != nil {
			return err
		}
		if ref.Type != "text" || field[string](label, "type") != "text" ||
			field[string](label, "containerId") != field[string](arrow, "id") ||
			field[bool](label, "locked") {
			return &Failure{"INVALID_INPUT"}
		}
		centerText(label, arrow)
		e.mark(label)
	}
	return nil
}

func AsConflict(err error) *Conflict {
	var result Conflict
	if errors.As(err, &result) {
		return &result
	}
	return nil
}
