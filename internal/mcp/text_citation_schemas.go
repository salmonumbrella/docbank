package mcp

import "math"

//nolint:goconst // Citation wire fields remain beside their closed schemas.
func textIdentityProperties() (schema, []string) {
	properties := schema{
		"vault_uid":          uuidSchema(),
		"node_id":            integerSchema(1, math.MaxInt64),
		"content_version_id": uuidSchema(), "content_sha256": sha256Schema(),
		"rendition_attachment_id": sha256Schema(), "build_id": sha256Schema(),
		"rendition_sha256": sha256Schema(),
	}
	required := []string{"vault_uid", "node_id", "content_version_id", "content_sha256",
		"rendition_attachment_id", "build_id", "rendition_sha256"}
	return properties, required
}

func textCitationProperties() (schema, []string) {
	properties, required := textIdentityProperties()
	properties["version"] = integerSchema(1, 1)
	properties["start"] = integerSchema(0, math.MaxInt32)
	properties["end"] = integerSchema(1, math.MaxInt32)
	return properties, append(append([]string{"version"}, required...), "start", "end")
}

func textCitationSchemas() (schema, schema) {
	properties, required := textCitationProperties()
	text := stringSchema(maxRenditionChars)
	text["minLength"] = 1
	return rootObjectSchema(properties, required...), rootObjectSchema(withPrivateCache(schema{
		"citation": objectSchema(properties, required...), "text": text,
		"text_sha256": sha256Schema(), "text_bytes": integerSchema(1, 4*maxRenditionChars),
	}), cacheRequired("citation", "text", "text_sha256", "text_bytes")...)
}
