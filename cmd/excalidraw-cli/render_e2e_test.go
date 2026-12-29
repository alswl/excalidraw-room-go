package main

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"image/color"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/alswl/excalidraw-room-go/internal/agentroom"
)

func exerciseRender(t *testing.T, run func(int, string, ...string) testResult, dir, tokenPath string) {
	t.Helper()
	invite := filepath.Join(dir, "render.invite")
	source := filepath.Join("testdata", "core-render.excalidraw")
	run(0, "OK", "room", "create", "--create-token-file", tokenPath, "--invite-out", invite, "--seed", source)
	pngPath, svgPath := filepath.Join(dir, "core.png"), filepath.Join(dir, "core.svg")
	p := run(0, "OK", "scene", "export", "--invite-file", invite, "--output", pngPath, "--format", "png")
	s := run(0, "OK", "scene", "export", "--invite-file", invite, "--output", svgPath, "--format", "svg")
	if p.Image.Width < 175 || p.Image.Height < 128 || !testSize(p.Image, s.Image) {
		t.Fatalf("PNG and SVG canvas dimensions differ: %+v %+v", p.Image, s.Image)
	}
	raster := fileBytes(t, pngPath)
	img, err := png.Decode(bytes.NewReader(raster))
	if err != nil || img.Bounds().Dx() != p.Image.Width || img.Bounds().Dy() != p.Image.Height {
		t.Fatal("PNG dimensions or encoding invalid")
	}
	want := map[color.NRGBA]int{
		{0x22, 0x55, 0xaa, 255}: 500,
		{0x33, 0x99, 0x55, 255}: 500,
		{0xff, 0x24, 0x47, 255}: 250,
		{0xff, 0xdd, 0x24, 255}: 250,
	}
	counts := make(map[color.NRGBA]int)
	textPixels, arrowPixels := 0, 0
	for y := range img.Bounds().Dy() {
		for x := range img.Bounds().Dx() {
			c := color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
			counts[c]++
			if c == (color.NRGBA{0x1e, 0x1e, 0x1e, 255}) {
				if y < 25 {
					textPixels++
				}
				if y >= 50 && y < 75 && x >= 75 && x < 125 {
					arrowPixels++
				}
			}
		}
	}
	for c, bound := range want {
		if counts[c] < bound {
			t.Fatalf("missing rendered color %+v: only %d pixels", c, counts[c])
		}
	}
	if textPixels < 30 || arrowPixels < 30 {
		t.Fatalf("missing text or connector pixels: %d, %d", textPixels, arrowPixels)
	}

	svg := fileBytes(t, svgPath)
	scene, err := agentroom.ReadDocument(fileBytes(t, source))
	if err != nil {
		t.Fatal(err)
	}
	var files map[string]struct {
		URL string `json:"dataURL"`
	}
	if err := json.Unmarshal(scene["files"], &files); err != nil {
		t.Fatal(err)
	}
	in, seenImage, paths := xml.NewDecoder(bytes.NewReader(svg)), false, 0
	for {
		token, err := in.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if start, ok := token.(xml.StartElement); ok {
			switch start.Name.Local {
			case "svg", "title", "rect":
			case "path":
				paths++
			case "image":
				for _, attribute := range start.Attr {
					if attribute.Name.Local == "href" && attribute.Value == files["owned-checker"].URL {
						seenImage = true
					}
				}
			default:
				t.Fatalf("unexpected SVG element %s", start.Name.Local)
			}
		}
	}
	if !seenImage || paths < 20 || !bytes.Contains(svg, []byte("CORE &amp; SAFE &lt;A&gt;")) {
		t.Fatal("SVG did not retain the embedded image, shapes and escaped label")
	}
	untrusted := filepath.Join(dir, "unsafe-render.excalidraw")
	raw := bytes.ReplaceAll(fileBytes(t, source), []byte("image/png"), []byte("image/svg+xml"))
	if err := os.WriteFile(untrusted, raw, 0600); err != nil {
		t.Fatal(err)
	}
	unsafeInvite := filepath.Join(dir, "unsafe-render.invite")
	run(0, "OK", "room", "create", "--create-token-file", tokenPath, "--invite-out", unsafeInvite, "--seed", untrusted)
	rejected := filepath.Join(dir, "unsafe.svg")
	run(3, "UNSUPPORTED_PROFILE", "scene", "export", "--invite-file", unsafeInvite, "--output", rejected, "--format", "svg")
	if _, err := os.Stat(rejected); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unsafe image export created an output file")
	}
	t.Logf("verified render: PNG %dx%d, text=%d connector=%d pixels; SVG %d paths and exact embedded PNG", p.Image.Width, p.Image.Height, textPixels, arrowPixels, paths)
}

func testSize(a, b agentroom.ImageResult) bool { return a.Width == b.Width && a.Height == b.Height }

func fileBytes(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
