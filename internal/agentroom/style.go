package agentroom

import (
	"regexp"
	"slices"
)

type Style struct {
	StrokeColor     *string  `json:"strokeColor,omitempty"`
	BackgroundColor *string  `json:"backgroundColor,omitempty"`
	FillStyle       *string  `json:"fillStyle,omitempty"`
	StrokeStyle     *string  `json:"strokeStyle,omitempty"`
	StrokeWidth     *float64 `json:"strokeWidth,omitempty"`
	Roughness       *int     `json:"roughness,omitempty"`
	Opacity         *int     `json:"opacity,omitempty"`
	FontSize        *float64 `json:"fontSize,omitempty"`
	FontFamily      *int     `json:"fontFamily,omitempty"`
	TextAlign       *string  `json:"textAlign,omitempty"`
}

var colorPattern = regexp.MustCompile("^#[[:xdigit:]]{6}([[:xdigit:]]{2})?$")

func (e *edit) style(element Element, style *Style) error {
	if style == nil || *style == (Style{}) {
		return &Failure{"INVALID_INPUT"}
	}
	for name, color := range map[string]*string{
		"strokeColor": style.StrokeColor, "backgroundColor": style.BackgroundColor,
	} {
		if color != nil {
			if *color != "transparent" && !colorPattern.MatchString(*color) {
				return &Failure{"INVALID_INPUT"}
			}
			put(element, name, *color)
		}
	}
	if err := enumStyle(element, "fillStyle", style.FillStyle, "solid", "hachure", "cross-hatch", "zigzag"); err != nil {
		return err
	}
	if err := enumStyle(element, "strokeStyle", style.StrokeStyle, "solid", "dashed", "dotted"); err != nil {
		return err
	}
	if err := numericStyle(element, "strokeWidth", style.StrokeWidth, 0.25, 32); err != nil {
		return err
	}
	if err := numericStyle(element, "roughness", style.Roughness, 0, 2); err != nil {
		return err
	}
	if err := numericStyle(element, "opacity", style.Opacity, 0, 100); err != nil {
		return err
	}
	if style.FontSize == nil && style.FontFamily == nil && style.TextAlign == nil {
		return nil
	}
	if field[string](element, "type") != "text" {
		return &Failure{"INVALID_INPUT"}
	}
	if err := numericStyle(element, "fontSize", style.FontSize, 1, 512); err != nil {
		return err
	}
	if err := numericStyle(element, "fontFamily", style.FontFamily, 1, 3); err != nil {
		return err
	}
	if err := enumStyle(element, "textAlign", style.TextAlign, "left", "center", "right"); err != nil {
		return err
	}
	if style.FontSize != nil || style.FontFamily != nil {
		measureText(element, field[string](element, "text"), true)
		if containerID := field[string](element, "containerId"); containerID != "" {
			container, err := e.checked(containerID)
			if err != nil {
				return err
			}
			centerText(element, container)
		} else if err := e.updateBindings(element); err != nil {
			return err
		}
	}
	return nil
}

func enumStyle(element Element, name string, value *string, choices ...string) error {
	if value == nil {
		return nil
	}
	if !slices.Contains(choices, *value) {
		return &Failure{"INVALID_INPUT"}
	}
	put(element, name, *value)
	return nil
}

func numericStyle[T int | float64](element Element, name string, value *T, minValue, maxValue T) error {
	if value == nil {
		return nil
	}
	if *value < minValue || *value > maxValue {
		return &Failure{"INVALID_INPUT"}
	}
	put(element, name, *value)
	return nil
}
