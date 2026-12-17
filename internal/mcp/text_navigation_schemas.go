package mcp

import (
	"math"

	"go.kenn.io/docbank/document"
)

func textCitationObjectSchema() schema {
	properties, required := textCitationProperties()
	return objectSchema(properties, required...)
}

func textSectionRangeSchema() schema {
	return objectSchema(schema{"start": integerSchema(0, math.MaxInt32),
		"end": integerSchema(1, math.MaxInt32)}, "start", "end")
}

func textOutlineSchemas() (schema, schema) {
	entry := objectSchema(schema{
		"start": integerSchema(0, math.MaxInt32), "end": integerSchema(1, math.MaxInt32),
		"level": integerSchema(0, 6), "title_markdown": stringSchema(document.MaxTextOutlineTitleChars),
		"title_truncated": booleanSchema(),
	}, "start", "end", "level", "title_markdown", "title_truncated")
	return rootObjectSchema(schema{
			"citation":        textCitationObjectSchema(),
			schemaOffsetField: integerSchema(0, document.MaxTextNavigationHeadings+1),
		}, "citation", schemaOffsetField), rootObjectSchema(withPrivateCache(schema{
			"citation": textCitationObjectSchema(), "document_chars": integerSchema(1, math.MaxInt32),
			"enclosing_section": textSectionRangeSchema(),
			schemaOffsetField:   integerSchema(0, document.MaxTextNavigationHeadings+1),
			schemaTotalField:    integerSchema(1, document.MaxTextNavigationHeadings+1),
			"sections":          arraySchema(entry, document.TextOutlinePageSize),
			"next_offset":       integerSchema(1, document.MaxTextNavigationHeadings),
		}), cacheRequired("citation", "document_chars", "enclosing_section",
			schemaOffsetField, schemaTotalField, "sections")...)
}

func textSectionSchemas() (schema, schema) {
	return rootObjectSchema(schema{
			"citation": textCitationObjectSchema(), "section": textSectionRangeSchema(),
			schemaOffsetField: integerSchema(0, math.MaxInt32),
			"max_chars":       integerSchema(1, document.MaxTextSectionChars),
		}, "citation", "section", schemaOffsetField, "max_chars"), rootObjectSchema(withPrivateCache(schema{
			"citation": textCitationObjectSchema(), "section": textSectionRangeSchema(),
			schemaOffsetField: integerSchema(0, math.MaxInt32), "actual_start": integerSchema(0, math.MaxInt32),
			"actual_end": integerSchema(0, math.MaxInt32), "next_offset": integerSchema(0, math.MaxInt32),
			"complete": booleanSchema(), "text": stringSchema(document.MaxTextSectionChars),
			"text_sha256": sha256Schema(), "text_bytes": integerSchema(0, 4*document.MaxTextSectionChars),
		}), cacheRequired("citation", "section", schemaOffsetField, "actual_start", "actual_end",
			"next_offset", "complete", "text", "text_sha256", "text_bytes")...)
}

func textQuoteSchemas() (schema, schema) {
	props, required := textIdentityProperties()
	quote := stringSchema(document.MaxTextQuoteChars)
	quote["minLength"] = 1
	props["quote"] = quote
	props["match"] = enumSchema(document.TextQuoteExact, document.TextQuoteNormalized)
	props["within"] = textSectionRangeSchema()
	stored := stringSchema(document.MaxTextCitationChars)
	stored["minLength"] = 1
	candidate := objectSchema(schema{
		"citation": textCitationObjectSchema(), "text": stored,
		"before": stringSchema(document.TextQuoteContextChars), "after": stringSchema(document.TextQuoteContextChars),
		"line_start": integerSchema(1, document.MaxTextNavigationBytes), "line_end": integerSchema(1, document.MaxTextNavigationBytes),
	}, "citation", "text", "before", "after", "line_start", "line_end")
	return rootObjectSchema(props, append(required, "quote")...), rootObjectSchema(withPrivateCache(schema{
		"status":        enumSchema(document.TextQuoteUnique, document.TextQuoteAmbiguous, document.TextQuoteNotFound),
		"match":         enumSchema(document.TextQuoteExact, document.TextQuoteNormalized),
		"total_matches": integerSchema(0, document.MaxTextNavigationBytes),
		"truncated":     booleanSchema(), "matches": arraySchema(candidate, document.MaxTextQuoteMatches),
	}), cacheRequired("status", "match", "total_matches", "truncated", "matches")...)
}
