package agentroom

import (
	"context"
	"errors"
	"image/color"
	"testing"
)

type renderCancelContext struct {
	context.Context
	cancel context.CancelFunc
	checks int
}

func (c *renderCancelContext) Err() error {
	c.checks--
	if c.checks == 0 {
		c.cancel()
	}
	return c.Context.Err()
}

func TestRenderCancelsDuringOutputWork(t *testing.T) {
	item := drawItem{points: rectangle(2, 2, 490, 490), closed: true, fill: color.NRGBA{R: 255, A: 255}}
	for _, tc := range []struct {
		name   string
		render func(context.Context, drawing, ImageResult) ([]byte, error)
		checks int
	}{
		{"PNG raster", renderPNG, 24},
		{"SVG paths", renderSVG, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scene := drawing{background: color.NRGBA{A: 255}, items: []drawItem{item, item, item, item, item}}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			out, err := tc.render(&renderCancelContext{ctx, cancel, tc.checks}, scene, ImageResult{Width: 500, Height: 500})
			if !errors.Is(err, context.Canceled) || len(out) != 0 {
				t.Fatalf("rendered %d bytes, error=%v", len(out), err)
			}
		})
	}
}
