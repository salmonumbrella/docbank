package mcp

import (
	"encoding/base64"
	"maps"

	"go.kenn.io/docbank/document"
)

const (
	memoryNotKeyword          = "not"
	memoryNextCursorField     = "next_cursor"
	memoryReadCollectionField = "collection_id"
	memoryLineageField        = "lineage_id"
	memoryTimeField           = "observed_at"
	memoryObservationField    = "observation"
	memoryPageBytes           = 65536
)

func memoryIDSchema() schema { return schema{"$ref": "#/$defs/id"} }

func memoryScopeProperties() schema {
	path := stringSchema(maxPathCharacters)
	path["minLength"] = 1
	return schema{memoryReadCollectionField: memoryIDSchema(), memoryLineageField: memoryIDSchema(), schemaPathField: path}
}

func memoryObservationSchema() schema { return observedSchema(nil) }

func observedSchema(extra schema, required ...string) schema {
	p := memoryScopeProperties()
	p[schemaVaultIDField] = memoryIDSchema()
	p[versionField] = memoryIDSchema()
	p[schemaNodeIDField] = integerSchema(1, 0)
	p[schemaSHA256Field] = sha256Schema()
	p[schemaSizeField] = integerSchema(0, 0)
	p[memoryTimeField] = dateTimeSchema()
	maps.Copy(p, extra)
	return objectSchema(p, append([]string{memoryReadCollectionField, memoryLineageField, schemaPathField, schemaVaultIDField,
		versionField, schemaNodeIDField, schemaSHA256Field, schemaSizeField, memoryTimeField}, required...)...)
}

func memoryPageInput(maxOffset int64, fields schema, required ...string) schema {
	maps.Copy(fields, memoryScopeProperties())
	fields[versionField] = memoryIDSchema()
	fields[memoryTimeField] = dateTimeSchema()
	fields[schemaOffsetField] = integerSchema(0, maxOffset)
	in := rootObjectSchema(fields, append(required, memoryReadCollectionField, schemaOffsetField)...)
	in["$defs"] = schema{"id": uuidSchema()}
	// A lineage can guard a path against reuse. Continuations need both immutable IDs.
	in["if"] = schema{jsonSchemaRequired: []string{versionField}}
	in["then"] = schema{
		memoryNotKeyword: schema{jsonSchemaRequired: []string{schemaPathField}},
		"if":             schema{"properties": schema{schemaOffsetField: integerSchema(1, 0)}},
		"then":           schema{jsonSchemaRequired: []string{memoryLineageField}},
	}
	in["else"] = schema{
		"properties":     schema{schemaOffsetField: schema{jsonSchemaConst: 0}},
		memoryNotKeyword: schema{jsonSchemaRequired: []string{memoryTimeField}},
		"anyOf":          []schema{{jsonSchemaRequired: []string{schemaPathField}}, {jsonSchemaRequired: []string{memoryLineageField}}},
	}
	return in
}

func memoryPageOutput(maxOffset int64, fields schema, required ...string) schema {
	fields[memoryObservationField] = memoryObservationSchema()
	fields["selection"] = enumSchema("current", "historical")
	fields["is_current"] = booleanSchema()
	fields["indexing"] = objectSchema(schema{
		"lexical": enumSchema("ready", "partial", "pending", "not_indexed", "not_current"),
	}, "lexical")
	fields[schemaOffsetField] = integerSchema(0, maxOffset)
	fields["complete"] = booleanSchema()
	fields["next_offset"] = integerSchema(1, maxOffset)
	required = append(required, memoryObservationField, "selection", "is_current", "indexing", schemaOffsetField, "complete")
	out := rootObjectSchema(withPrivateCache(fields), cacheRequired(required...)...)
	out["$defs"] = schema{"id": uuidSchema()}
	return out
}

func memoryReadSchemas() (schema, schema) {
	const maximum = document.MaxTextNavigationBytes
	in := memoryPageInput(maximum, schema{
		"heading": stringSchema(16 << 10), "heading_start": integerSchema(0, maximum-1),
		"max_bytes": integerSchema(1, memoryPageBytes),
	}, "max_bytes")
	in[memoryNotKeyword] = schema{jsonSchemaRequired: []string{"heading", "heading_start"}}
	out := memoryPageOutput(maximum, schema{
		"okf":           memoryOKFAnnotationSchema(),
		"section_start": integerSchema(0, maximum), "section_end": integerSchema(0, maximum),
		"start": integerSchema(0, maximum), "end": integerSchema(0, maximum),
		"data_base64": stringSchema(base64.StdEncoding.EncodedLen(memoryPageBytes)),
	}, "section_start", "section_end", "start", "end", "data_base64")
	return in, out
}

func memoryOutlineSchemas() (schema, schema) {
	entry := objectSchema(schema{
		"start": integerSchema(0, document.MaxTextNavigationBytes), "end": integerSchema(1, document.MaxTextNavigationBytes),
		"level": integerSchema(1, 6), "title_markdown": stringSchema(document.MaxTextOutlineTitleChars), "title_truncated": booleanSchema(),
	}, "start", "end", "level", "title_markdown", "title_truncated")
	const maximum = document.MaxTextNavigationHeadings
	return memoryPageInput(maximum, schema{}), memoryPageOutput(maximum, schema{
		schemaTotalField: integerSchema(0, maximum), "headings": arraySchema(entry, document.TextOutlinePageSize),
	}, schemaTotalField, "headings")
}

func memoryHistorySchemas() (schema, schema) {
	p := memoryScopeProperties()
	p[schemaLimitField] = integerSchema(1, 100)
	p[schemaCursorField] = stringSchema(16 << 10)
	in := rootObjectSchema(p, memoryReadCollectionField, schemaLimitField)
	in["$defs"] = schema{"id": uuidSchema()}
	in["if"] = schema{jsonSchemaRequired: []string{schemaPathField}}
	in["then"] = schema{memoryNotKeyword: schema{jsonSchemaRequired: []string{memoryLineageField}}}
	in["else"] = schema{jsonSchemaRequired: []string{memoryLineageField}}
	obs := schema{"$ref": "#/$defs/observation"}
	item := objectSchema(schema{
		memoryObservationField: obs, "checkpoint_times": arraySchema(dateTimeSchema(), 0), "same_path_unproven": obs,
	}, memoryObservationField, "checkpoint_times")
	out := rootObjectSchema(withPrivateCache(schema{
		memoryItemsField: arraySchema(item, 100), memoryNextCursorField: stringSchema(16 << 10),
	}), cacheRequired(memoryItemsField)...)
	out["$defs"] = schema{"id": uuidSchema(), memoryObservationField: memoryObservationSchema()}
	return in, out
}
