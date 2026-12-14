package document

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestMarkdownHeader(t *testing.T) {
	for _, tc := range []struct {
		raw, payload, body string
		found, unclosed    bool
	}{
		{"", "", "", false, false},
		{"\ufeffplain", "", "plain", false, false},
		{"---", "", "---", false, true},
		{"\ufeff---\r\na: b\r\n", "", "---\r\na: b\r\n", false, true},
		{"---\n---", "", "", true, false},
		{"---\n# YAML\n...\nBody", "# YAML\n", "Body", true, false},
		{"\ufeff---\r\na: 🌱\r\n---\r\n# B", "a: 🌱\r\n", "# B", true, false},
		{"---\na: b\n...", "a: b\n", "", true, false},
		{"---\n ---\n--- \n...\r\nEnd", " ---\n--- \n", "End", true, false},
		{"---\n---\r", "", "---\n---\r", false, true},
	} {
		raw := []byte(tc.raw)
		start, end, body, found, unclosed := MarkdownHeader(raw)
		require.Equal(t, tc.found, found, tc.raw)
		require.Equal(t, tc.unclosed, unclosed, tc.raw)
		require.Equal(t, tc.payload, string(raw[start:end]))
		require.Equal(t, tc.body, string(raw[body:]))
		require.Equal(t, body, ParseOKF("x.md", raw).BodyStart)
	}
	for _, prefix := range []string{" ", "\n", "\ufeff\ufeff", "...\n", "--- ", "----"} {
		raw := []byte(prefix + "---\ntype: A\n---\n")
		_, _, _, found, unclosed := MarkdownHeader(raw)
		require.False(t, found)
		require.False(t, unclosed)
	}
}

func TestOKFDelimiters(t *testing.T) {
	for _, tc := range []struct{ raw, code, body string }{
		{"---\ntype: A\n...\nB", "invalid_delimiter", "B"},
		{"\ufeff---\ntype: A\n--- ", "unclosed_frontmatter", "---\ntype: A\n--- "},
	} {
		n := ParseOKF("a.md", []byte(tc.raw))
		require.Equal(t, "malformed", n.Kind)
		require.Contains(t, n.Errors, tc.code)
		require.Equal(t, tc.body, tc.raw[n.BodyStart:])
		require.Nil(t, n.Fields)
		log := ParseOKF("log.md", []byte(tc.raw))
		require.Equal(t, "log", log.Kind)
		require.Contains(t, log.Errors, "log_frontmatter")
		require.Contains(t, log.Errors, tc.code)
	}
}

func TestOKFHeaderBudget(t *testing.T) {
	const prefix = "type: Test\n#"
	payload := prefix + strings.Repeat("x", (256<<10)-len(prefix)-1) + "\n"
	atLimit := ParseOKF("a.md", []byte("---\n"+payload+"---\n"+payload))
	require.Equal(t, "concept", atLimit.Kind)
	raw := "---\n[" + payload + "---\nBody"
	over := ParseOKF("a.md", []byte(raw))
	require.Equal(t, "unavailable", over.Kind)
	require.Nil(t, over.Fields)
	require.Equal(t, "Body", raw[over.BodyStart:])
	require.Contains(t, over.Warnings, "header_too_large")
	require.Empty(t, over.Errors)
	for _, tc := range []struct{ name, kind, finding string }{
		{"index.md", "index", ""},
		{"sub/index.md", "index", "nested_frontmatter"},
		{"log.md", "log", "log_frontmatter"},
	} {
		n := ParseOKF(tc.name, []byte(raw))
		require.Equal(t, tc.kind, n.Kind, tc.name)
		require.Contains(t, n.Warnings, "header_too_large")
		require.Nil(t, n.Fields)
		require.Empty(t, n.Version)
		require.Equal(t, "Body", raw[n.BodyStart:])
		if tc.finding == "" {
			require.Empty(t, n.Errors)
		} else {
			require.Equal(t, []string{tc.finding}, n.Errors)
		}
	}
}

func TestOKFType(t *testing.T) {
	for _, value := range []string{"null", "''", "'   '", "[]", "{name: Guide}", "42", "true", "0xA", "1e500"} {
		n := ParseOKF("page.md", []byte("---\ntype: "+value+"\n---"))
		require.Equal(t, "untyped", n.Kind, value)
		require.Empty(t, n.Type)
		require.Contains(t, n.Warnings, "missing_type")
		require.Empty(t, n.Errors)
	}
	for _, value := range []string{"2026-12-14", "0b10", "1_000", "on"} {
		n := ParseOKF("page.md", []byte("---\ntype: "+value+"\n---"))
		require.Equal(t, "concept", n.Kind, value)
		require.Equal(t, value, n.Type)
	}
	n := ParseOKF("page.md", []byte("---\ntype: yes\nx: &a [*a]\n---"))
	require.Equal(t, "concept", n.Kind)
	require.Equal(t, "yes", n.Type)
	require.Equal(t, yaml.AliasNode, n.Fields.Content[3].Content[0].Kind)
}

func TestOKFScalarAlias(t *testing.T) {
	n := ParseOKF("page.md", []byte("---\nx: &label Guide\ntype: *label\ntitle: *label\n---"))
	require.Equal(t, "concept", n.Kind)
	require.Equal(t, "Guide", n.Type)
	require.Equal(t, "Guide", n.Title)
	require.Empty(t, n.Warnings)
	alias := n.Fields.Content[3]
	require.Equal(t, yaml.AliasNode, alias.Kind)
	require.Same(t, n.Fields.Content[1], alias.Alias)
	require.Same(t, alias.Alias, okfField(n.Fields, "type"))
	require.Equal(t, "Guide", okfString(alias))

	for _, target := range []string{"true", "1", "[*label]", "{type: Guide, self: *label}"} {
		x := ParseOKF("page.md", []byte("---\nx: &label "+target+"\ntype: *label\n---"))
		require.Equal(t, "untyped", x.Kind, target)
		require.Empty(t, x.Errors)
		require.Equal(t, yaml.AliasNode, x.Fields.Content[3].Kind)
		if x.Fields.Content[1].Kind != yaml.ScalarNode {
			require.Same(t, x.Fields.Content[3], okfField(x.Fields, "type"))
		}
	}
	chain := &yaml.Node{Kind: yaml.AliasNode, Alias: alias}
	require.Empty(t, okfString(chain))
	chain.Alias = chain
	require.Empty(t, okfString(chain))
	chain.Alias = nil
	require.Empty(t, okfString(chain))
}

func TestOKFExtensionKeys(t *testing.T) {
	n := ParseOKF("page.md", []byte("---\ntype: Guide\nx: [{1: a, '1': b}]\n---"))
	require.Equal(t, "concept", n.Kind)
	require.Empty(t, n.Errors)
	keys := n.Fields.Content[3].Content[0].Content
	require.Equal(t, "!!int", keys[0].Tag)
	require.Equal(t, "!!str", keys[2].Tag)
	for _, fields := range []string{"x: [{1: a, 1: b}]", "x: [{a: 1, 'a': 2}]", "x: &k type\n*k : Guide\ntype: Note"} {
		bad := ParseOKF("page.md", []byte("---\n"+fields+"\n---"))
		require.Contains(t, bad.Errors, "invalid_mapping", fields)
	}
}

func TestOKFNumericVersion(t *testing.T) {
	n := ParseOKF("index.md", []byte("---\nokf_version: 0.3\n---"))
	require.Equal(t, "0.3", n.Version)
	require.Empty(t, n.Warnings)
	require.Equal(t, "!!float", n.Fields.Content[1].Tag)
	empty := ParseOKF("index.md", []byte("---\nokf_version:\n---"))
	require.NotContains(t, empty.Warnings, "unknown_version")
	other := ParseOKF("index.md", []byte("---\nokf_version: 0.30\n---"))
	require.Equal(t, "0.30", other.Version)
	require.Contains(t, other.Warnings, "unknown_version")
}

func TestOKFOriginal(t *testing.T) {
	raw := []byte("---\r\n# keep\r\ntype: Odd\r\nx-a: {z: '07'}\r\ntitle: A\r\ndescription: Read A.\r\n---\r\nBody")
	before := bytes.Clone(raw)
	n := ParseOKF("a.md", raw)
	require.Equal(t, "concept", n.Kind)
	require.Equal(t, "Odd", n.Type)
	require.Equal(t, "A", n.Title)
	require.Equal(t, "Read A.", n.Description)
	require.Equal(t, "Body", string(raw[n.BodyStart:]))
	require.Equal(t, yaml.MappingNode, n.Fields.Kind)
	require.Contains(t, n.Fields.HeadComment+"\n"+n.Fields.Content[0].HeadComment, "# keep")
	require.Equal(t, "07", n.Fields.Content[3].Content[1].Value)
	require.Equal(t, yaml.SingleQuotedStyle, n.Fields.Content[3].Content[1].Style)
	require.Empty(t, n.Errors)
	require.Empty(t, n.Warnings)
	require.Equal(t, before, raw)

	for _, s := range []string{"plain", "---\nmetadata: {type: Skill}\n---\n"} {
		x := ParseOKF("SKILL.md", []byte(s))
		require.Equal(t, "untyped", x.Kind)
		require.Contains(t, x.Warnings, "missing_type")
		require.Empty(t, x.Errors)
	}
	for _, s := range []string{"", "[", "[a]", "type: A\ntype: B", "type: A\nx: [{a: 1, 'a': 2}]",
		"type: A\n--- # second document\ntype: B", "type: A\nx: *undefined"} {
		x := ParseOKF("b.md", []byte("---\n"+s+"\n---\n"))
		require.Equal(t, "malformed", x.Kind, s)
		require.Contains(t, x.Errors, "invalid_mapping", s)
		require.Nil(t, x.Fields)
		require.Empty(t, x.Type)
	}
}

func TestOKFReserved(t *testing.T) {
	raw := []byte("---\nokf_version: \"0.3\"\ntype: X\ntitle: Bundle\ndescription: Overview\nlicense: MIT\nx-more: [a]\n---\n# Go\n* [A](a.md)\n")
	root := ParseOKF("index.md", raw)
	require.Equal(t, "index", root.Kind)
	require.Equal(t, "0.3", root.Version)
	require.Equal(t, "Bundle", root.Title)
	require.Equal(t, "Overview", root.Description)
	require.Equal(t, "MIT", root.License)
	require.Equal(t, "a", root.Fields.Content[11].Content[0].Value)
	require.Empty(t, root.Type)
	require.Empty(t, root.Warnings)

	for _, tc := range []struct{ path, kind, finding string }{
		{"d/index.md", "index", "nested_frontmatter"},
		{"d/log.md", "log", "log_frontmatter"},
		{"log.md", "log", "log_frontmatter"},
	} {
		n := ParseOKF(tc.path, raw)
		require.Equal(t, tc.kind, n.Kind)
		require.Contains(t, n.Errors, tc.finding)
		require.Empty(t, n.Type)
		require.Empty(t, n.Version)
		require.Empty(t, n.Title)
		require.Empty(t, n.License)
		broken := ParseOKF(tc.path, []byte("---\ntype: [\n---\n# Log\n"))
		require.Equal(t, tc.kind, broken.Kind)
		require.Contains(t, broken.Errors, tc.finding)
		require.Contains(t, broken.Errors, "invalid_mapping")
		plain := ParseOKF(tc.path, []byte("# Heading\n"))
		require.Equal(t, tc.kind, plain.Kind)
		require.Empty(t, plain.Errors)
		require.Empty(t, plain.Warnings)
	}
	for _, path := range []string{"Index.md", "d/LOG.md", "i/index.md.md", "catalog.md"} {
		n := ParseOKF(path, raw)
		require.Equal(t, "concept", n.Kind, path)
		require.Empty(t, n.Version)
		require.Empty(t, n.License)
	}
	unknown := ParseOKF("index.md", []byte("---\nokf_version: '1.0'\ntitle: Later\n---"))
	require.Equal(t, "1.0", unknown.Version)
	require.Contains(t, unknown.Warnings, "unknown_version")
	require.Equal(t, "Later", unknown.Title)
	require.Empty(t, unknown.Errors)
	undeclared := ParseOKF("index.md", []byte("---\ntitle: Here\n---"))
	require.Empty(t, undeclared.Version)
	require.Empty(t, undeclared.Errors)
	require.Empty(t, undeclared.Warnings)
}
