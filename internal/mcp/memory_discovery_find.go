package mcp

import (
	"context"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/daemonconn"
	"go.kenn.io/docbank/internal/processing"
)

var findMemoryCitationsTool = toolDefinition{
	name: "find_memory_citations", title: "Find Memory notes citing a resource",
	description: "Match the exact declared resource, including case and whitespace, across authorized current notes, including unindexed notes. Support unchecked. If complete is false the audit is incomplete, even with no matches. Diagnostics share the page limit. Continue with next_cursor.",
	schemas:     findMemoryCitationsSchemas, idempotent: true,
}

type findMemoryCitationsOutput struct {
	privateCache
	api.FindMemoryCitationsReport
}

func findMemoryCitations(ctx context.Context, lease *daemonLease, raw []byte) (findMemoryCitationsOutput, error) {
	report, err := readMemoryDiscovery(ctx, lease, raw, (*daemonconn.Connection).FindMemoryCitations)
	if err != nil {
		return findMemoryCitationsOutput{}, err
	}
	return findMemoryCitationsOutput{newPrivateCache(), report}, nil
}

func findMemoryCitationsSchemas() (schema, schema) {
	resource := discoveryStringSchema()
	in := discoveryInputSchema(schema{"resource": resource}, "resource")
	text := stringSchema(0)
	item := observedSchema(schema{
		"readiness": text, "reason": text, "title": text, "count": integerSchema(1, processing.MaxMemoryLinks),
		"labels": arraySchema(memoryLabelSchema("matched"), processing.MaxMemoryLinks),
	}, "readiness", "title", "count", "labels")
	fields, required := memoryLabelFields("unmatched", "ambiguous", "invalid_resource")
	fields["readiness"], fields["reason"] = text, text
	diagnostic := observedSchema(fields, append([]string{"readiness"}, required...)...)
	out := discoveryPageSchema(schema{
		"resource": resource, "support": enumSchema("Support unchecked"), "complete": booleanSchema(),
		"reasons":        arraySchema(enumSchema("unavailable", "malformed_frontmatter", "limit"), 0),
		schemaTotalField: integerSchema(0, 0), memoryItemsField: arraySchema(item, 100), "diagnostics": arraySchema(diagnostic, 100),
	}, "resource", "support", "complete", "reasons", memoryItemsField, "diagnostics")
	out["if"] = schema{memoryPropertiesKeyword: schema{"complete": schema{"const": true}}}
	out["then"] = schema{jsonSchemaRequired: []string{schemaTotalField}}
	out["else"] = schema{memoryNotKeyword: schema{jsonSchemaRequired: []string{schemaTotalField}}}
	return in, out
}
