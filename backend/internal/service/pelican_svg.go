package service

import (
	"encoding/xml"
	"errors"
	"io"
	"regexp"
	"strings"
)

const (
	pelicanSvgBytesLimit      = 10000
	pelicanCurveCommandsLimit = 80
	pelicanPrimitiveLimit     = 80
	pelicanGroupLimit         = 12
)

// PelicanSvgMetrics 是鹈鹕 SVG 质量判定使用的四项指标。
type PelicanSvgMetrics struct {
	SVGBytes       int `json:"svg_bytes"`
	CurveCommands  int `json:"curve_commands"`
	PrimitiveCount int `json:"primitive_count"`
	GroupCount     int `json:"group_count"`
}

// PelicanSvgVerdict 是前后端共用的鹈鹕 SVG 判定结果。
type PelicanSvgVerdict struct {
	Verdict     string            `json:"verdict"`
	FailedRules []string          `json:"failed_rules"`
	Metrics     PelicanSvgMetrics `json:"-"`
}

// CalculatePelicanSvgVerdict 从完整模型响应中提取 SVG，并按统一阈值判定。
func CalculatePelicanSvgVerdict(response string) PelicanSvgVerdict {
	raw := extractPelicanSvg(response)
	if raw == "" {
		return PelicanSvgVerdict{Verdict: "invalid", FailedRules: []string{}}
	}

	metrics, err := measurePelicanSvg(raw)
	if err != nil {
		return PelicanSvgVerdict{Verdict: "invalid", FailedRules: []string{}}
	}

	failed := make([]string, 0, 4)
	if metrics.SVGBytes < pelicanSvgBytesLimit {
		failed = append(failed, "svg_bytes")
	}
	if metrics.CurveCommands < pelicanCurveCommandsLimit {
		failed = append(failed, "curve_commands")
	}
	if metrics.PrimitiveCount < pelicanPrimitiveLimit {
		failed = append(failed, "primitive_count")
	}
	if metrics.GroupCount < pelicanGroupLimit {
		failed = append(failed, "group_count")
	}

	verdict := "normal"
	switch len(failed) {
	case 1:
		verdict = "suspect"
	case 2, 3, 4:
		verdict = "degraded"
	}
	return PelicanSvgVerdict{Verdict: verdict, FailedRules: failed, Metrics: metrics}
}

var pelicanFencedBlockRE = regexp.MustCompile("(?is)```(?:svg|xml|html)?\\s*\\n?([\\s\\S]*?)```")

// extractPelicanSvg 优先从 Markdown 代码块提取完整、平衡的 svg 元素，再回退到全文扫描。
func extractPelicanSvg(input string) string {
	if input == "" {
		return ""
	}
	for _, match := range pelicanFencedBlockRE.FindAllStringSubmatch(input, -1) {
		if candidate := extractBalancedPelicanSvg(match[1]); candidate != "" {
			return candidate
		}
	}
	return extractBalancedPelicanSvg(input)
}

// extractBalancedPelicanSvg 提取第一个完整、平衡的 svg 元素，支持嵌套 svg 和自闭合根元素。
func extractBalancedPelicanSvg(input string) string {
	if input == "" {
		return ""
	}
	lower := strings.ToLower(input)
	searchFrom := 0
	for searchFrom < len(input) {
		start := strings.Index(lower[searchFrom:], "<svg")
		if start < 0 {
			return ""
		}
		start += searchFrom
		if start+4 < len(input) && !isPelicanTagBoundary(input[start+4]) {
			searchFrom = start + 4
			continue
		}
		firstTagEndRel := strings.IndexByte(input[start:], '>')
		if firstTagEndRel < 0 {
			return ""
		}
		firstTagEnd := start + firstTagEndRel
		if firstTagEnd > start && input[firstTagEnd-1] == '/' {
			return strings.TrimSpace(input[start : firstTagEnd+1])
		}

		depth := 1
		cursor := firstTagEnd + 1
		for cursor < len(input) {
			nextOpenRel := strings.Index(lower[cursor:], "<svg")
			nextCloseRel := strings.Index(lower[cursor:], "</svg>")
			nextOpen := -1
			nextClose := -1
			if nextOpenRel >= 0 {
				nextOpen = cursor + nextOpenRel
			}
			if nextCloseRel >= 0 {
				nextClose = cursor + nextCloseRel
			}
			if nextOpen >= 0 && (nextClose < 0 || nextOpen < nextClose) {
				if nextOpen+4 < len(input) && isPelicanTagBoundary(input[nextOpen+4]) {
					tagEndRel := strings.IndexByte(input[nextOpen:], '>')
					if tagEndRel < 0 {
						break
					}
					tagEnd := nextOpen + tagEndRel
					if tagEnd == nextOpen || input[tagEnd-1] != '/' {
						depth++
					}
					cursor = tagEnd + 1
					continue
				}
				cursor = nextOpen + 4
				continue
			}
			if nextClose < 0 {
				break
			}
			depth--
			closeEnd := nextClose + len("</svg>")
			if depth <= 0 {
				return strings.TrimSpace(input[start:closeEnd])
			}
			cursor = closeEnd
		}
		searchFrom = firstTagEnd + 1
	}
	return ""
}

func isPelicanTagBoundary(ch byte) bool {
	return ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' || ch == '/' || ch == '>'
}

func measurePelicanSvg(svg string) (PelicanSvgMetrics, error) {
	metrics := PelicanSvgMetrics{SVGBytes: len([]byte(svg))}
	decoder := xml.NewDecoder(strings.NewReader(svg))
	depth := 0
	rootSeen := false
	rootClosed := false
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return PelicanSvgMetrics{}, err
		}
		if token == nil {
			break
		}
		switch value := token.(type) {
		case xml.StartElement:
			if depth == 0 {
				if rootSeen || strings.ToLower(value.Name.Local) != "svg" {
					return PelicanSvgMetrics{}, errors.New("SVG root must be svg")
				}
				rootSeen = true
			}
			depth++
			switch strings.ToLower(value.Name.Local) {
			case "path", "circle", "ellipse", "rect", "line", "polygon", "polyline":
				metrics.PrimitiveCount++
			case "g":
				metrics.GroupCount++
			}
			for _, attr := range value.Attr {
				if attr.Name.Local != "d" {
					continue
				}
				for _, ch := range attr.Value {
					if strings.ContainsRune("CcQqSsAa", ch) {
						metrics.CurveCommands++
					}
				}
			}
		case xml.EndElement:
			if depth <= 0 {
				return PelicanSvgMetrics{}, errors.New("unexpected SVG closing tag")
			}
			depth--
			if depth == 0 {
				rootClosed = true
			}
		case xml.CharData:
			if depth == 0 && strings.TrimSpace(string(value)) != "" {
				return PelicanSvgMetrics{}, errors.New("non-whitespace data outside SVG root")
			}
		}
	}
	if !rootSeen || !rootClosed || depth != 0 {
		return PelicanSvgMetrics{}, errors.New("incomplete SVG document")
	}
	return metrics, nil
}

func (v PelicanSvgVerdict) applyToTestEvent(event *TestEvent) {
	if event == nil {
		return
	}
	event.Verdict = v.Verdict
	event.FailedRules = append([]string{}, v.FailedRules...)
	if v.Verdict == "invalid" {
		return
	}
	event.SVGBytes = intPointer(v.Metrics.SVGBytes)
	event.CurveCommands = intPointer(v.Metrics.CurveCommands)
	event.PrimitiveCount = intPointer(v.Metrics.PrimitiveCount)
	event.GroupCount = intPointer(v.Metrics.GroupCount)
}

func intPointer(value int) *int { return &value }
