package document

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOKFCurated(t *testing.T) {
	const stamp = "generated: {by: tool/v1, at: \"2026-12-14T00:00:00Z\"}"
	const guide = "type: Guide\ntitle: A\ndescription: Read A.\n"
	const skill = "name: run\ndescription: Run.\nmetadata:\n  type: Skill\n  status: stable\n  " + stamp
	for _, tc := range []struct {
		name, path, fields string
		selected, resource bool
		state              string
		findings           []string
	}{
		{"plain", "a.md", "", false, false, "ordinary", nil},
		{"selected", "a.md", "", true, false, "fail", []string{"missing_type", "missing_title", "missing_description", "missing_generated"}},
		{"typed", "a.md", "type: Guide", false, false, "fail", []string{"missing_title", "missing_description", "missing_generated"}},
		{"complete", "a.md", guide + stamp + "\nx-extra: [7, true]", false, false, "pass", nil},
		{"selected readme", "README.md", guide, true, false, "fail", []string{"missing_generated"}},
		{"root index", "index.md", "okf_version: '0.3'", true, false, "exempt", nil},
		{"nested index", "d/index.md", "", true, false, "exempt", nil},
		{"log", "d/log.md", "", true, false, "exempt", nil},
		{"resource", "d/examples/a.md", "type: Guide", true, true, "exempt", nil},
		{"example skill", "d/examples/SKILL.md", "", true, true, "exempt", nil},
		{"portable skill", "SKILL.md", "name: run\ndescription: Run.\nmetadata: {author: sample}", false, false, "ordinary", nil},
		{"managed skill", "d/SKILL.md", skill, false, false, "pass", nil},
		{"selected skill", "d/SKILL.md", skill, true, false, "pass", nil},
		{"missing skill status", "d/SKILL.md", strings.Replace(skill, "  status: stable\n", "", 1), false, false, "fail", []string{"missing_status"}},
		{"bad skill status", "SKILL.md", strings.Replace(skill, "stable", "paused", 1), true, false, "fail", []string{"invalid_status"}},
		{"wrong skill type", "SKILL.md", strings.Replace(skill, "Skill", "Guide", 1), true, false, "fail", []string{"invalid_type"}},
		{"missing native fields", "SKILL.md", strings.TrimPrefix(skill, "name: run\ndescription: Run.\n"), true, false, "fail", []string{"missing_name", "missing_description"}},
		{"selected portable", "SKILL.md", "name: run\ndescription: Run.", true, false, "fail", []string{"missing_type", "missing_status", "missing_generated"}},
		{"misplaced fields", "SKILL.md", skill + "\ntitle: Run\ntype: Skill\n" + stamp, false, false, "fail", []string{"forbidden_title", "forbidden_type", "forbidden_generated"}},
		{"other basename", "skill.md", skill, false, false, "ordinary", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := "body"
			if tc.fields != "" {
				raw = "---\n" + tc.fields + "\n---\nbody"
			}
			n := ParseOKF(tc.path, []byte(raw))
			require.Empty(t, n.Errors)
			state, findings := CheckCurated(tc.path, n, tc.selected, tc.resource)
			require.Equal(t, tc.state, state)
			require.ElementsMatch(t, tc.findings, findings)
			require.Empty(t, n.Errors)
			if tc.fields == skill {
				require.Equal(t, "untyped", n.Kind)
				require.Empty(t, n.Type)
			}
		})
	}
}

func TestOKFCuratedFields(t *testing.T) {
	const stamp = "generated: {by: human:alex, at: 2026-12-14T00:00:00Z}"
	const guide = "type: Guide\ntitle: A\ndescription: Read A.\n"
	for _, tc := range []struct{ name, fields, finding string }{
		{"blank title", "type: Guide\ntitle: '  '\ndescription: Read.\n" + stamp, "invalid_title"},
		{"not a title", "type: Guide\ntitle: [A]\ndescription: Read.\n" + stamp, "invalid_title"},
		{"blank type", "type: '  '\ntitle: A\ndescription: Read.\n" + stamp, "invalid_type"},
		{"not a type", "type: true\ntitle: A\ndescription: Read.\n" + stamp, "invalid_type"},
		{"one line", "type: Guide\ntitle: A\ndescription: First. Second.\n" + stamp, ""},
		{"280 runes", "type: Guide\ntitle: A\ndescription: " + strings.Repeat("界", 280) + "\n" + stamp, ""},
		{"281 runes", "type: Guide\ntitle: A\ndescription: " + strings.Repeat("界", 281) + "\n" + stamp, "invalid_description"},
		{"multiple lines", "type: Guide\ntitle: A\ndescription: |-\n  One\n  Two\n" + stamp, "invalid_description"},
		{"carriage return", "type: Guide\ntitle: A\ndescription: \"One\\rTwo\"\n" + stamp, "invalid_description"},
		{"blank description", "type: Guide\ntitle: A\ndescription: ' '\n" + stamp, "invalid_description"},
		{"native UTC", guide + stamp, ""},
		{"explicit UTC", guide + "generated:\n  by: tool/v1\n  at: '2026-12-14T00:00:00.125+00:00'\n  x-extra: yes", ""},
		{"alias", guide + "x-gen: &stamp {by: tool/v1, at: 2026-12-14T00:00:00Z}\ngenerated: *stamp", "invalid_generated"},
		{"absent actor", guide + "generated: {at: 2026-12-14T00:00:00Z}", "invalid_generated"},
		{"blank actor", guide + "generated: {by: '  ', at: 2026-12-14T00:00:00Z}", "invalid_generated"},
		{"invalid actor", guide + "generated: {by: 'human:', at: 2026-12-14T00:00:00Z}", "invalid_generated"},
		{"no time", guide + "generated: {by: tool/v1}", "invalid_generated"},
		{"date only", guide + "generated: {by: tool/v1, at: 2026-12-14}", "invalid_generated"},
		{"bad date", guide + "generated: {by: tool/v1, at: 2026-02-29T00:00:00Z}", "invalid_generated"},
		{"local time", guide + "generated: {by: tool/v1, at: 2026-12-14T00:00:00}", "invalid_generated"},
		{"not UTC", guide + "generated: {by: tool/v1, at: 2026-12-14T00:00:00+05:30}", "invalid_generated"},
		{"not a mapping", guide + "generated: [{by: tool/v1, at: 2026-12-14T00:00:00Z}]", "invalid_generated"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := ParseOKF("a.md", []byte("---\n"+tc.fields+"\n---\n# Display title"))
			state, findings := CheckCurated("a.md", n, true, false)
			if tc.finding == "" {
				require.Equal(t, "pass", state)
				require.Empty(t, findings)
			} else {
				require.Equal(t, "fail", state)
				require.Equal(t, []string{tc.finding}, findings)
			}
		})
	}
}

func TestOKFCuratedReference(t *testing.T) {
	for _, name := range []string{"reference.md", "reference-sha256.md"} {
		raw, err := os.ReadFile("testdata/okf/" + name)
		require.NoError(t, err)
		n := ParseOKF(name, raw)
		require.Empty(t, n.Errors)
		state, findings := CheckCurated(name, n, false, false)
		require.Equal(t, "fail", state)
		require.Equal(t, []string{"missing_generated"}, findings)
		require.Empty(t, n.Errors)
		if name == "reference-sha256.md" {
			source := okfField(n.Fields, "sources").Content[0]
			require.Equal(t, strings.Repeat("ab", 32), okfString(okfField(source, "x-docbank-sha256")))
		}
	}
}

func TestOKFCuratedUnassessed(t *testing.T) {
	for _, fields := range []string{"type: [", "type: Guide\nx: " + strings.Repeat("a", 256<<10)} {
		n := ParseOKF("a.md", []byte("---\n"+fields+"\n---\n"))
		state, findings := CheckCurated("a.md", n, true, false)
		require.Equal(t, "unknown", state)
		require.Empty(t, findings)
	}
}
