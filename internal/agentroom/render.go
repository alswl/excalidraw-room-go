package agentroom

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/color"
	_ "image/jpeg" // Register the safe embedded raster format.
	"math"
	"slices"
	"strings"
)

type point [2]float64

type renderAsset struct {
	image image.Image
	url   string
}

type drawItem struct {
	points []point
	closed bool
	fill   color.NRGBA
	stroke color.NRGBA
	width  float64
	dash   string
	asset  *renderAsset
}

type drawing struct {
	items      []drawItem
	labels     []string
	notes      []string
	background color.NRGBA
	min, max   point
}

type ImageResult struct {
	Width  int      `json:"width"`
	Height int      `json:"height"`
	Notes  []string `json:"notes,omitempty"`
}

const maxDrawingItems = 30000

func Render(doc Document, format string) ([]byte, ImageResult, error) {
	d, err := buildDrawing(doc)
	if err != nil {
		return nil, ImageResult{}, err
	}
	size := ImageResult{max(1, int(math.Ceil(d.max[0]-d.min[0]))), max(1, int(math.Ceil(d.max[1]-d.min[1]))), d.notes}
	if size.Width > 4096 || size.Height > 4096 || size.Width*size.Height > 4_000_000 {
		return nil, ImageResult{}, &Failure{"LIMIT_EXCEEDED"}
	}
	switch format {
	case "svg":
		return renderSVG(d, size), size, nil
	case "png":
		png, err := renderPNG(d, size)
		return png, size, err
	default:
		return nil, ImageResult{}, &Failure{"UNSUPPORTED_PROFILE"}
	}
}

func buildDrawing(doc Document) (drawing, error) {
	elements, err := doc.Elements()
	if err != nil {
		return drawing{}, err
	}
	files := field[map[string]json.RawMessage](Element(doc), "files")
	app := field[Element](Element(doc), "appState")
	background, err := renderColor(field[string](app, "viewBackgroundColor"), color.NRGBA{255, 255, 255, 255})
	if err != nil {
		return drawing{}, err
	}
	d := drawing{background: background}
	cache := make(map[string]*renderAsset)
	for _, element := range elements {
		if field[bool](element, "isDeleted") {
			continue
		}
		if err := d.addElement(element, files, cache); err != nil {
			return drawing{}, err
		}
		if len(d.items) > maxDrawingItems {
			return drawing{}, &Failure{"LIMIT_EXCEEDED"}
		}
	}
	if len(d.items) == 0 {
		d.max = point{1, 1}
		return d, nil
	}
	d.min = point{math.Inf(1), math.Inf(1)}
	d.max = point{math.Inf(-1), math.Inf(-1)}
	for _, item := range d.items {
		padding := item.width/2 + 8
		for _, p := range item.points {
			d.min = point{min(d.min[0], p[0]-padding), min(d.min[1], p[1]-padding)}
			d.max = point{max(d.max[0], p[0]+padding), max(d.max[1], p[1]+padding)}
		}
	}
	return d, nil
}

func (d *drawing) note(note string) {
	if !slices.Contains(d.notes, note) {
		d.notes = append(d.notes, note)
	}
}

func (d *drawing) addElement(element Element, files map[string]json.RawMessage, cache map[string]*renderAsset) error {
	x, y := field[float64](element, "x"), field[float64](element, "y")
	w, h := field[float64](element, "width"), field[float64](element, "height")
	if !position(&x, &y) || w < 0 || h < 0 || w > 1e6 || h > 1e6 {
		return &Failure{"INVALID_INPUT"}
	}
	angle := field[float64](element, "angle")
	sine, cosine := math.Sincos(angle)
	cx, cy := x+w/2, y+h/2
	typeName := field[string](element, "type")
	opacity := 100.0
	if raw := element["opacity"]; raw != nil {
		if json.Unmarshal(raw, &opacity) != nil || opacity < 0 || opacity > 100 {
			return &Failure{"INVALID_INPUT"}
		}
	}
	item, err := renderStyle(element, opacity)
	if err != nil {
		return err
	}
	if field[string](element, "frameId") != "" {
		d.note("Frame membership is preserved in the scene; exports do not clip to frame bounds.")
	}
	if item.fill.A != 0 && !slices.Contains([]string{"", "solid"}, field[string](element, "fillStyle")) {
		d.note("Pattern fills use a solid approximation.")
	}
	if field[int](element, "roughness") != 0 {
		d.note("Strokes use clean geometry instead of the browser's sketch effect.")
	}
	if raw := element["roundness"]; len(raw) != 0 && !bytes.Equal(raw, []byte("null")) {
		d.note("Rounded corners use the underlying shape geometry.")
	}
	switch typeName {
	case "rectangle", "frame", "image":
		item.points = rectangle(x, y, w, h)
		item.closed = true
	case "diamond":
		item.points = []point{{x + w/2, y}, {x + w, y + h/2}, {x + w/2, y + h}, {x, y + h/2}}
		item.closed = true
	case "ellipse":
		item.closed = true
		for i := range 48 {
			a := float64(i) * math.Pi / 24
			item.points = append(item.points, point{cx + w/2*math.Cos(a), cy + h/2*math.Sin(a)})
		}
	case "line", "arrow", "freedraw":
		var offsets []point
		if json.Unmarshal(element["points"], &offsets) != nil || len(offsets) < 2 || len(offsets) > 4096 {
			return &Failure{"INVALID_INPUT"}
		}
		low, high := offsets[0], offsets[0]
		for _, p := range offsets {
			if math.Abs(p[0]) > 2e6 || math.Abs(p[1]) > 2e6 {
				return &Failure{"INVALID_INPUT"}
			}
			low, high = point{min(low[0], p[0]), min(low[1], p[1])}, point{max(high[0], p[0]), max(high[1], p[1])}
			item.points = append(item.points, point{x + p[0], y + p[1]})
		}
		cx, cy = x+(low[0]+high[0])/2, y+(low[1]+high[1])/2
		item.fill = color.NRGBA{}
		if typeName == "freedraw" {
			d.note("Freehand paths use uniform stroke width.")
		}
	case "text":
		if err := d.addText(element, x, y, cx, cy, sine, cosine, item.stroke); err != nil {
			return err
		}
		return nil
	default:
		return &Failure{"UNSUPPORTED_PROFILE"}
	}
	for i, p := range item.points {
		item.points[i] = rotatePoint(p, cx, cy, sine, cosine)
	}
	if typeName == "image" {
		raw := element["crop"]
		if w <= 0 || h <= 0 || (len(raw) != 0 && !bytes.Equal(raw, []byte("null"))) {
			return &Failure{"UNSUPPORTED_PROFILE"}
		}
		id := field[string](element, "fileId")
		asset := cache[id]
		if asset == nil {
			if len(cache) >= 16 {
				return &Failure{"LIMIT_EXCEEDED"}
			}
			asset, err = loadAsset(files[id])
			if err != nil {
				return err
			}
			cache[id] = asset
		}
		flip := field[[2]int](element, "scale")
		if flip[0] < 0 {
			item.points[0], item.points[1] = item.points[1], item.points[0]
			item.points[2], item.points[3] = item.points[3], item.points[2]
		}
		if flip[1] < 0 {
			item.points[0], item.points[3] = item.points[3], item.points[0]
			item.points[1], item.points[2] = item.points[2], item.points[1]
		}
		item.asset, item.width = asset, 0
		item.fill.A = uint8(math.Round(opacity * 2.55))
	}
	d.items = append(d.items, item)
	if typeName == "arrow" || typeName == "line" {
		d.addArrowHead(item, field[string](element, "endArrowhead"), false)
		d.addArrowHead(item, field[string](element, "startArrowhead"), true)
	}
	return nil
}

func rectangle(x, y, w, h float64) []point {
	return []point{{x, y}, {x + w, y}, {x + w, y + h}, {x, y + h}}
}

func rotatePoint(p point, cx, cy, sine, cosine float64) point {
	return point{cx + (p[0]-cx)*cosine - (p[1]-cy)*sine, cy + (p[0]-cx)*sine + (p[1]-cy)*cosine}
}

func renderColor(css string, fallback color.NRGBA) (color.NRGBA, error) {
	switch css {
	case "":
		return fallback, nil
	case "transparent":
		return color.NRGBA{}, nil
	case "black":
		return color.NRGBA{0, 0, 0, 255}, nil
	case "white":
		return color.NRGBA{255, 255, 255, 255}, nil
	}
	raw := strings.TrimPrefix(css, "#")
	if len(raw) == 3 {
		raw = string([]byte{raw[0], raw[0], raw[1], raw[1], raw[2], raw[2]})
	}
	data, err := hex.DecodeString(raw)
	if err != nil || (len(data) != 3 && len(data) != 4) {
		return color.NRGBA{}, &Failure{"UNSUPPORTED_PROFILE"}
	}
	result := color.NRGBA{data[0], data[1], data[2], 255}
	if len(data) == 4 {
		result.A = data[3]
	}
	return result, nil
}

func renderStyle(e Element, opacity float64) (drawItem, error) {
	stroke, err := renderColor(field[string](e, "strokeColor"), color.NRGBA{30, 30, 30, 255})
	if err != nil {
		return drawItem{}, err
	}
	fill, err := renderColor(field[string](e, "backgroundColor"), color.NRGBA{})
	if err != nil {
		return drawItem{}, err
	}
	width := 2.0
	if raw := e["strokeWidth"]; raw != nil && (json.Unmarshal(raw, &width) != nil || width < 0 || width > 128) {
		return drawItem{}, &Failure{"INVALID_INPUT"}
	}
	stroke.A = uint8(math.Round(float64(stroke.A) * opacity / 100))
	fill.A = uint8(math.Round(float64(fill.A) * opacity / 100))
	return drawItem{stroke: stroke, fill: fill, width: width, dash: field[string](e, "strokeStyle")}, nil
}

func (d *drawing) addArrowHead(item drawItem, kind string, start bool) {
	if kind == "" || item.stroke.A == 0 || item.width == 0 {
		return
	}
	i, step := len(item.points)-1, -1
	if start {
		i, step = 0, 1
	}
	tip := item.points[i]
	for j := i + step; j >= 0 && j < len(item.points); j += step {
		p := item.points[j]
		dx, dy := tip[0]-p[0], tip[1]-p[1]
		n := math.Hypot(dx, dy)
		if n == 0 {
			continue
		}
		if kind != "arrow" && kind != "triangle" {
			d.note("Arrow heads other than open arrows and triangles use an open-arrow approximation.")
		}
		length := min(max(8, item.width*4), n*.8)
		dx, dy = dx/n*length, dy/n*length
		left := point{tip[0] - dx + dy*0.45, tip[1] - dy - dx*0.45}
		right := point{tip[0] - dx - dy*0.45, tip[1] - dy + dx*0.45}
		head := drawItem{points: []point{left, tip, right}, stroke: item.stroke, width: item.width}
		if kind == "triangle" {
			head.closed, head.fill = true, item.stroke
		}
		d.items = append(d.items, head)
		return
	}
}

func loadAsset(raw json.RawMessage) (*renderAsset, error) {
	var file struct {
		MIME string `json:"mimeType"`
		URL  string `json:"dataURL"`
	}
	if json.Unmarshal(raw, &file) != nil {
		return nil, &Failure{"RESOURCE_UNAVAILABLE"}
	}
	if file.MIME != "image/png" && file.MIME != "image/jpeg" {
		return nil, &Failure{"UNSUPPORTED_PROFILE"}
	}
	encoded, ok := strings.CutPrefix(file.URL, "data:"+file.MIME+";base64,")
	if !ok || len(encoded) > MaxBody || strings.ContainsAny(encoded, " \t\r\n") {
		return nil, &Failure{"INVALID_INPUT"}
	}
	data, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return nil, &Failure{"INVALID_INPUT"}
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || file.MIME != "image/"+format {
		return nil, &Failure{"INVALID_INPUT"}
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 2048 || cfg.Height > 2048 || cfg.Width*cfg.Height > 2_000_000 {
		return nil, &Failure{"LIMIT_EXCEEDED"}
	}
	raster, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, &Failure{"INVALID_INPUT"}
	}
	return &renderAsset{raster, file.URL}, nil
}
