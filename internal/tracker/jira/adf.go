package jira

import (
	"strings"
	"unicode"
)

// blockLevelTypes is the set of ADF node types that produce a trailing
// newline when flattened to plain text. This covers structural blocks
// defined by the Atlassian Document Format specification.
var blockLevelTypes = map[string]bool{
	"paragraph":    true,
	"heading":      true,
	"bulletList":   true,
	"orderedList":  true,
	"listItem":     true,
	"blockquote":   true,
	"codeBlock":    true,
	"rule":         true,
	"table":        true,
	"tableRow":     true,
	"tableCell":    true,
	"tableHeader":  true,
	"panel":        true,
	"decisionList": true,
	"decisionItem": true,
	"taskList":     true,
	"taskItem":     true,
}

// flattenADF recursively extracts plain text from an Atlassian
// Document Format node tree. The node parameter is the result of
// unmarshaling ADF JSON into any via [encoding/json]. Block-level
// nodes receive a trailing newline; text nodes yield their text value, and
// a file yields a mark with its name, so that a body that is only an image
// is not empty. A link keeps its address, which can be all that a sentence
// says about the issue or page it names.
// Nil or non-map input returns an empty string. Trailing whitespace
// is trimmed from the final result.
func flattenADF(node any) string {
	var b strings.Builder
	flattenADFNode(&b, node)
	return strings.TrimRight(b.String(), "\n ")
}

func flattenADFNode(b *strings.Builder, node any) {
	m, ok := node.(map[string]any)
	if !ok || m == nil {
		return
	}

	nodeType, _ := m["type"].(string)

	if nodeType == "text" {
		text, _ := m["text"].(string)
		b.WriteString(text)
		return
	}

	if nodeType == "media" || nodeType == "mediaInline" {
		attrs, _ := m["attrs"].(map[string]any)
		name, _ := attrs["alt"].(string)
		if name == "" {
			name, _ = attrs["url"].(string)
		}
		if name != "" {
			name = ": " + strings.Map(func(r rune) rune {
				if r == ']' || !unicode.IsPrint(r) {
					return '_'
				}
				return r
			}, name)
		}
		b.WriteString("[attached file")
		b.WriteString(name)
		b.WriteByte(']')
		// Several files of one group would otherwise share a line.
		if nodeType == "media" {
			b.WriteByte('\n')
		}
		return
	}

	if nodeType == "inlineCard" || nodeType == "blockCard" || nodeType == "embedCard" {
		b.WriteString(cardAddress(m))
		if nodeType != "inlineCard" {
			b.WriteByte('\n')
		}
		return
	}

	// Words of one link that differ in style are separate text nodes, so the
	// address follows the last of them.
	content, _ := m["content"].([]any)
	var linked strings.Builder
	for i, child := range content {
		flattenADFNode(b, child)
		address := linkAddress(child)
		if address == "" {
			continue
		}
		flattenADFNode(&linked, child)
		if i+1 < len(content) && linkAddress(content[i+1]) == address {
			continue
		}
		if !namesAddress(linked.String(), address) {
			b.WriteString(" (")
			b.WriteString(address)
			b.WriteByte(')')
		}
		linked.Reset()
	}

	if blockLevelTypes[nodeType] {
		b.WriteByte('\n')
	}
}

// cardAddress returns the address a link card shows, or the empty string.
func cardAddress(card map[string]any) string {
	attrs, _ := card["attrs"].(map[string]any)
	if address, _ := attrs["url"].(string); address != "" {
		return address
	}
	data, _ := attrs["data"].(map[string]any)
	address, _ := data["url"].(string)
	return address
}

// linkAddress returns the address a text node links to, or the empty string.
func linkAddress(node any) string {
	m, _ := node.(map[string]any)
	if m["type"] != "text" {
		return ""
	}
	marks, _ := m["marks"].([]any)
	for _, mark := range marks {
		mark, _ := mark.(map[string]any)
		if mark["type"] == "link" {
			attrs, _ := mark["attrs"].(map[string]any)
			address, _ := attrs["href"].(string)
			return address
		}
	}
	return ""
}

// namesAddress reports whether text already shows address, with or without its
// scheme.
func namesAddress(text, address string) bool {
	bare := func(s string) string {
		s = strings.TrimPrefix(strings.TrimSpace(s), "mailto:")
		if _, rest, found := strings.Cut(s, "://"); found {
			s = rest
		}
		return strings.TrimSuffix(s, "/")
	}
	return bare(text) == bare(address)
}

// buildADFComment wraps plain text in an ADF document suitable for
// the Jira REST API v3 comment endpoint. Each line of the input text
// becomes a separate paragraph node so that line breaks render
// correctly in Jira's UI.
func buildADFComment(text string) map[string]any {
	return adfCommentDocument(adfParagraphs(text))
}

func adfParagraphs(text string) []any {
	lines := strings.Split(text, "\n")
	paragraphs := make([]any, 0, len(lines))

	for _, line := range lines {
		var content []any
		if line != "" {
			content = []any{
				map[string]any{
					"type": "text",
					"text": line,
				},
			}
		} else {
			content = []any{}
		}
		paragraphs = append(paragraphs, map[string]any{
			"type":    "paragraph",
			"content": content,
		})
	}
	return paragraphs
}

func adfCommentDocument(content []any) map[string]any {
	return map[string]any{
		"body": map[string]any{
			"version": 1,
			"type":    "doc",
			"content": content,
		},
	}
}
