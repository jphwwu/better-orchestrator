package tui

import (
	"bytes"
	"fmt"
	"html"
	"image/color"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

const (
	svgCellWidth  = 8
	svgCellHeight = 17
	svgPadding    = 12
	svgBaseline   = 13
)

type svgStyle struct {
	ink, paper                       string
	bold, italic, underlined, struck bool
	reversed                         bool
}

// screenSVG draws the text and SGR styles of a TUI frame on a fixed grid.
func screenSVG(title string, m model) ([]byte, error) {
	palette := m.theme().palette
	defaults := svgStyle{ink: svgColor(palette.text), paper: svgColor(palette.base)}
	width := m.width*svgCellWidth + 2*svgPadding
	height := m.height*svgCellHeight + 2*svgPadding
	var svg bytes.Buffer
	fmt.Fprintf(&svg, "<svg xmlns=\"http://www.w3.org/2000/svg\" width=\"%d\" height=\"%d\" viewBox=\"0 0 %d %d\" role=\"img\">\n", width, height, width, height)
	fmt.Fprintf(&svg, "<title>%s</title>\n", html.EscapeString(title))
	fmt.Fprintf(&svg, "<rect width=\"%d\" height=\"%d\" rx=\"10\" fill=\"%s\"/>\n", width, height, defaults.paper)
	fmt.Fprintf(&svg, "<g font-family=\"ui-monospace, SFMono-Regular, Menlo, Consolas, monospace\" font-size=\"13\" fill=\"%s\" xml:space=\"preserve\">\n", defaults.ink)

	parser := ansi.NewParser()
	style := defaults
	for row, line := range strings.Split(m.View(), "\n") {
		x, y := svgPadding, svgPadding+row*svgCellHeight
		for line != "" {
			if line[0] == ansi.ESC {
				seq, _, length, _ := ansi.DecodeSequence(line, ansi.NormalState, parser)
				if parser.Command() != 'm' {
					return nil, fmt.Errorf("unsupported terminal sequence %q on row %d", seq, row+1)
				}

				if err := style.applySGR(parser.Params(), defaults); err != nil {
					return nil, fmt.Errorf("terminal sequence %q on row %d: %w", seq, row+1, err)
				}

				line = line[length:]
				continue
			}

			end := strings.IndexByte(line, ansi.ESC)
			if end == -1 {
				end = len(line)
			}

			run := line[:end]
			runWidth := ansi.StringWidth(run) * svgCellWidth
			style.draw(&svg, run, x, y, runWidth, defaults)
			x += runWidth
			line = line[end:]
		}
	}

	svg.WriteString("</g>\n</svg>\n")
	return svg.Bytes(), nil
}

func (s *svgStyle) applySGR(params ansi.Params, defaults svgStyle) error {
	if len(params) == 0 {
		*s = defaults
	}

	for len(params) > 0 {
		code := params[0].Param(0)
		consumed := 1
		switch code {
		case 0:
			*s = defaults
		case 1, 22:
			s.bold = code == 1
		case 3, 23:
			s.italic = code == 3
		case 4, 24:
			s.underlined = code == 4
		case 7, 27:
			s.reversed = code == 7
		case 9, 29:
			s.struck = code == 9
		case 38, 48:
			var rgb color.Color
			consumed = ansi.ReadStyleColor(params, &rgb)
			if rgb == nil || consumed == 0 {
				return fmt.Errorf("invalid SGR color")
			}

			if code == 38 {
				s.ink = svgColor(rgb)
			} else {
				s.paper = svgColor(rgb)
			}
		case 39:
			s.ink = defaults.ink
		case 49:
			s.paper = defaults.paper
		default:
			return fmt.Errorf("unsupported SGR style %d", code)
		}

		params = params[consumed:]
	}

	return nil
}

func (s svgStyle) draw(svg *bytes.Buffer, text string, x, y, width int, defaults svgStyle) {
	if s.reversed {
		s.ink, s.paper = s.paper, s.ink
	}

	if s.paper != defaults.paper {
		fmt.Fprintf(svg, "<rect x=\"%d\" y=\"%d\" width=\"%d\" height=\"%d\" fill=\"%s\"/>\n", x, y, width, svgCellHeight, s.paper)
	}

	if strings.TrimSpace(text) == "" && !s.underlined && !s.struck {
		return
	}

	fmt.Fprintf(svg, "<text x=\"%d\" y=\"%d\" textLength=\"%d\" lengthAdjust=\"spacingAndGlyphs\"", x, y+svgBaseline, width)
	if s.ink != defaults.ink {
		fmt.Fprintf(svg, " fill=\"%s\"", s.ink)
	}
	if s.bold {
		svg.WriteString(" font-weight=\"bold\"")
	}
	if s.italic {
		svg.WriteString(" font-style=\"italic\"")
	}

	var decorations []string
	if s.underlined {
		decorations = append(decorations, "underline")
	}
	if s.struck {
		decorations = append(decorations, "line-through")
	}
	if len(decorations) != 0 {
		fmt.Fprintf(svg, " text-decoration=\"%s\"", strings.Join(decorations, " "))
	}

	fmt.Fprintf(svg, ">%s</text>\n", html.EscapeString(text))
}

func svgColor(c color.Color) string {
	r, g, b, _ := c.RGBA()
	return fmt.Sprintf("#%02x%02x%02x", r>>8, g>>8, b>>8)
}
