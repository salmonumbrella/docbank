package document

import (
	"path"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// CheckCurated checks authored fields separately from base OKF conformance.
// The caller supplies selection and skill ownership after authorization.
// Findings are unprefixed profile codes. A base-only collection skips this
// check and reports ordinary even for typed concepts.
func CheckCurated(name string, n OKFNote, selected, skillResource bool) (state string, findings []string) {
	base := path.Base(name)
	if skillResource || base == "index.md" || base == "log.md" {
		return "exempt", nil
	}
	if n.Kind == "malformed" || n.Kind == "unavailable" {
		return "unknown", nil
	}

	skill := base == "SKILL.md"
	fields := n.Fields
	if skill {
		fields = okfField(n.Fields, "metadata")
	}
	if !selected && n.Kind != "concept" && (!skill || !hasCuratedMetadata(fields)) {
		return "ordinary", nil
	}

	check := func(mapping *yaml.Node, key string, valid func(*yaml.Node) bool) {
		field := okfField(mapping, key)
		switch {
		case field == nil:
			findings = append(findings, "missing_"+key)
		case !valid(field):
			findings = append(findings, "invalid_"+key)
		}
	}
	if skill {
		check(n.Fields, "name", curatedText)
		check(n.Fields, "description", curatedText)
		check(fields, "type", func(v *yaml.Node) bool { return okfString(v) == "Skill" })
		check(fields, "status", func(v *yaml.Node) bool {
			s := okfString(v)
			return s == "draft" || s == "stable" || s == "deprecated"
		})
		for _, key := range []string{"title", "type", "generated"} {
			if okfField(n.Fields, key) != nil {
				findings = append(findings, "forbidden_"+key)
			}
		}
	} else {
		check(fields, "type", curatedText)
		check(fields, "title", curatedText)
		check(fields, "description", func(v *yaml.Node) bool {
			return curatedText(v) && !strings.ContainsAny(v.Value, "\r\n\u0085\u2028\u2029") && utf8.RuneCountInString(v.Value) <= 280
		})
	}
	check(fields, "generated", curatedGeneration)
	if len(findings) != 0 {
		return "fail", findings
	}
	return "pass", nil
}

// Portable skills can carry unrelated extension keys in metadata.
func hasCuratedMetadata(fields *yaml.Node) bool {
	return okfField(fields, "type") != nil || okfField(fields, "status") != nil || okfField(fields, "generated") != nil
}

func curatedText(v *yaml.Node) bool {
	return strings.TrimSpace(okfString(v)) != ""
}

func curatedGeneration(v *yaml.Node) bool {
	if _, ok := okfEvent(v); !ok {
		return false
	}
	// The event parser accepts dates and normalizes offsets. The profile
	// requires the author to supply an instant explicitly in UTC.
	at := okfField(v, "at").Value
	return strings.HasSuffix(at, "Z") || strings.HasSuffix(at, "z") || strings.HasSuffix(at, "+00:00")
}
