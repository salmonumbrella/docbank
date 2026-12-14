package mcp

import "maps"

const (
	memoryTypeField         = "type"
	memoryStartField        = "start"
	memoryEndField          = "end"
	memoryPropertiesKeyword = "properties"
)

func memoryOKFSchemas() (schema, schema) {
	selector := stringSchema(maxPathCharacters)
	selector["minLength"] = 1
	fields := schema{"collection_id": uuidSchema(), "mode": enumSchema("validate", "navigate", "log"), "folder": selector, schemaPathField: selector, "date": calendarDateSchema()}
	in := rootObjectSchema(maps.Clone(fields), "collection_id", "mode")
	// Tool clients reject a root oneOf. Keep date exclusive to log
	// mode and allow a path only for single-note validation.
	in["if"] = schema{memoryPropertiesKeyword: schema{"mode": enumSchema("log")}}
	in["then"] = schema{jsonSchemaRequired: []string{"date"}}
	in["else"] = schema{memoryNotKeyword: schema{jsonSchemaRequired: []string{"date"}}}
	in["dependentSchemas"] = schema{
		schemaPathField: schema{
			memoryPropertiesKeyword: schema{"mode": enumSchema("validate")},
			memoryNotKeyword:        schema{jsonSchemaRequired: []string{"folder"}},
		},
	}
	state := enumSchema("pass", "fail", "unknown")
	count := integerSchema(0, 4096)
	span := integerSchema(0, 4<<20)
	text := stringSchema(0)
	item := observedSchema(schema{
		memoryKindField: text, memoryTypeField: text, "title": text, "description": text, "license": text,
		"readiness": text, "excluded_reason": text, "evidence": okfEvidenceSchema(), "okf": memoryOKFAnnotationSchema(),
		"errors": arraySchema(text, 0), "warnings": arraySchema(text, 0),
		"log_findings": arraySchema(objectSchema(schema{"code": text, memoryStartField: span, memoryEndField: span}, "code", memoryStartField, memoryEndField), 0),
	}, memoryKindField, "readiness", "errors", "warnings")
	entry := objectSchema(schema{"date": calendarDateSchema(), memoryStartField: span, memoryEndField: span, "text": text}, "date", memoryStartField, memoryEndField, "text")
	source := observedSchema(schema{"entries": arraySchema(entry, 4096)}, "entries")
	maps.Copy(fields, schema{
		"profile": enumSchema("base", "curated"), "coverage": enumSchema("complete", "partial"), "base_state": state, "profile_state": state,
		"declared_version": text, "inspected": count, "concepts": count, "plain": count, "skills": count, "reserved": count, "malformed": count,
		memoryItemsField: arraySchema(item, 4096), "origin": enumSchema("stored", "synthesized"), "drift": enumSchema("unknown", "unlisted", "none_observed"),
		"index_observation": memoryObservationSchema(), "index_bytes": text, "paths": arraySchema(selector, 4096),
		"logs": arraySchema(source, 4096), "matched_logs": count, "entry_count": count,
	})
	out := rootObjectSchema(withPrivateCache(fields), cacheRequired("collection_id", "mode", "profile", "coverage", "base_state", "profile_state", "inspected", "concepts", "plain", "skills", "reserved", "malformed", memoryItemsField, "logs", "matched_logs", "entry_count")...)
	out["$defs"] = schema{"id": uuidSchema()}
	return in, out
}

func okfEvidenceSchema() schema {
	text := stringSchema(0)
	list := arraySchema(text, 0)
	event := objectSchema(schema{"by": text, "at": dateTimeSchema()}, "by", "at")
	source := objectSchema(schema{"id": text, "resource": text, "title": text, "author": text, "last_modified": dateTimeSchema()}, "resource")
	return objectSchema(schema{
		"recorded_tier": text, "review_applicability": text, "expiry": text, "stale_after": text, "stale_after_utc": dateTimeSchema(),
		"status": text, "superseded_by": text, "generated": event, "verified": arraySchema(event, 0), "sources": arraySchema(source, 0),
		"tags": list, "aliases": list, "warnings": list,
	})
}
