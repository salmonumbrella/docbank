package document

import (
	"bytes"
	"errors"
	"io"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

const maxOKFHeaderBytes = 256 << 10

// MarkdownHeader locates an initial frontmatter block after an optional UTF-8
// BOM. The half-open payload [start, end) includes its final line ending.
// Without a pair, body points just past the BOM and only an unmatched opening
// delimiter sets unclosed. All offsets refer to the original bytes.
func MarkdownHeader(raw []byte) (start, end, body int, found, unclosed bool) {
	if bytes.HasPrefix(raw, []byte("\ufeff")) {
		body = len("\ufeff")
	}
	pos := body
	for line := range bytes.Lines(raw[body:]) {
		next := pos + len(line)
		if content, ok := bytes.CutSuffix(line, []byte("\n")); ok {
			line = bytes.TrimSuffix(content, []byte("\r"))
		}
		if pos == body {
			if string(line) != "---" {
				return 0, 0, body, false, false
			}
			start = next
		} else if string(line) == "---" || string(line) == "..." {
			return start, pos, next, true, false
		}
		pos = next
	}
	return 0, 0, body, false, start != 0
}

// OKFNote describes one original Markdown file. Fields keeps the authored
// mapping, including extensions and comments. Version and License refer only
// to a root index. Errors and Warnings contain codes, never parser text.
// A header_too_large warning means the header assessment is unknown, even
// when the filename still identifies an index or log.
type OKFNote struct {
	Kind, Type, Title, Description string
	Version, License               string
	Fields                         *yaml.Node
	BodyStart                      int
	Errors, Warnings               []string
}

// ParseOKF classifies an authorized, collection-relative path under OKF v0.3.
// It leaves body validation, editorial policy and evidence assessment to callers.
func ParseOKF(name string, raw []byte) OKFNote {
	start, end, body, found, unclosed := MarkdownHeader(raw)
	n := OKFNote{BodyStart: body}
	switch path.Base(name) {
	case "index.md":
		n.Kind = "index"
		if name != "index.md" && (found || unclosed) {
			n.Errors = append(n.Errors, "nested_frontmatter")
		}
	case "log.md":
		n.Kind = "log"
		if found || unclosed {
			n.Errors = append(n.Errors, "log_frontmatter")
		}
	}

	switch {
	case unclosed:
		n.Errors = append(n.Errors, "unclosed_frontmatter")
	case found && raw[end] != '-':
		n.Errors = append(n.Errors, "invalid_delimiter")
	case end-start > maxOKFHeaderBytes:
		if n.Kind == "" {
			n.Kind = "unavailable"
		}
		n.Warnings = append(n.Warnings, "header_too_large")
		return n
	case found:
		n.Fields = parseOKFMapping(raw[start:end])
		if n.Fields == nil {
			n.Errors = append(n.Errors, "invalid_mapping")
		}
	}
	if len(n.Errors) != 0 {
		if n.Kind == "" {
			n.Kind = "malformed"
		}
		return n
	}
	if n.Kind == "log" || (n.Kind == "index" && name != "index.md") {
		return n
	}
	n.Title = okfString(okfField(n.Fields, "title"))
	n.Description = okfString(okfField(n.Fields, "description"))
	if n.Kind == "index" {
		n.License = okfString(okfField(n.Fields, "license"))
		version := okfField(n.Fields, "okf_version")
		n.Version = okfString(version)
		// Keep the original spelling of an unquoted version such as 0.3.
		if version != nil && version.Kind == yaml.ScalarNode && (version.Tag == "!!float" || version.Tag == "!!int") {
			n.Version = version.Value
		}
		if !okfAbsent(version) && n.Version != "0.3" {
			n.Warnings = append(n.Warnings, "unknown_version")
		}
		return n
	}
	n.Type = okfString(okfField(n.Fields, "type"))
	if strings.TrimSpace(n.Type) == "" {
		n.Type = ""
		n.Kind = "untyped"
		n.Warnings = append(n.Warnings, "missing_type")
	} else {
		n.Kind = "concept"
	}
	return n
}

func parseOKFMapping(payload []byte) *yaml.Node {
	if !utf8.Valid(payload) {
		return nil
	}
	decoder := yaml.NewDecoder(bytes.NewReader(payload))
	var doc, extra yaml.Node
	if decoder.Decode(&doc) != nil || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil
	}
	fields := doc.Content[0]
	if !errors.Is(decoder.Decode(&extra), io.EOF) || !uniqueOKFKeys(fields) {
		return nil
	}
	// yaml.v3 can attach boundary comments to the document wrapper, which
	// callers never see. Keep them in order on the returned mapping.
	if doc.HeadComment != "" {
		fields.HeadComment = strings.TrimSuffix(doc.HeadComment+"\n"+fields.HeadComment, "\n")
	}
	if doc.FootComment != "" {
		fields.FootComment = strings.TrimPrefix(fields.FootComment+"\n"+doc.FootComment, "\n")
	}
	return fields
}

// Decoding into nodes bypasses yaml.v3's duplicate-key check. Descend only
// through Content, never through an alias to a collection.
func uniqueOKFKeys(node *yaml.Node) bool {
	if node.Kind == yaml.MappingNode {
		type scalarKey struct{ tag, value string }
		seen := make(map[scalarKey]bool, len(node.Content)/2)
		for i := 0; i < len(node.Content); i += 2 {
			key := okfResolveScalarAlias(node.Content[i])
			id := scalarKey{key.Tag, key.Value}
			if key.Kind != yaml.ScalarNode || seen[id] {
				return false
			}
			seen[id] = true
		}
	}
	for _, child := range node.Content {
		if !uniqueOKFKeys(child) {
			return false
		}
	}
	return true
}

// okfResolveScalarAlias borrows a scalar target without modifying Fields.
// Leave every other alias intact so callers can distinguish it from absence.
func okfResolveScalarAlias(n *yaml.Node) *yaml.Node {
	if n != nil && n.Kind == yaml.AliasNode && n.Alias != nil && n.Alias.Kind == yaml.ScalarNode {
		return n.Alias
	}
	return n
}

func okfField(mapping *yaml.Node, key string) *yaml.Node {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i < len(mapping.Content); i += 2 {
		if k := okfResolveScalarAlias(mapping.Content[i]); k.Value == key && okfString(k) == key {
			return okfResolveScalarAlias(mapping.Content[i+1])
		}
	}
	return nil
}

// yaml.v3 implicitly tags dates and legacy numbers, and falls back to strings
// on numeric overflow. Use YAML 1.2 core syntax for plain string fields while
// keeping the original nodes available to the evidence reader.
var okfCoreNumber = regexp.MustCompile(`^(?:0o[0-7]+|0x[0-9a-fA-F]+|[-+]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][-+]?[0-9]+)?|[-+]?\.(?:inf|Inf|INF)|\.(?:nan|NaN|NAN))$`)

func okfString(node *yaml.Node) string {
	node = okfResolveScalarAlias(node)
	if node == nil || node.Kind != yaml.ScalarNode {
		return ""
	}
	if node.Style == 0 {
		if node.Tag == "!!null" || node.Tag == "!!bool" || okfCoreNumber.MatchString(node.Value) {
			return ""
		}
	} else if node.Tag != "!!str" {
		return ""
	}
	return node.Value
}
