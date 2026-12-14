package mcp

import (
	"context"
	"encoding/json/jsontext"
	"math"
	"strings"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/daemonconn"
)

const memoryItemsField = "items"

var memoryCollectionsTool = toolDefinition{
	name: "list_memory_collections", title: "List Memory collections",
	description: "List accessible Memory collection IDs and their vault IDs. Use a collection_id to list or search Markdown sources.",
	schemas:     memoryCollectionsSchemas, idempotent: true,
}

var memoryListTool = toolDefinition{
	name: "list_memory_sources", title: "List Memory sources",
	description: "List observed Markdown versions in one collection, including pending text. Check complete_as_of for scan freshness. Pass next as cursor with the same limit (default 20).",
	schemas:     func() (schema, schema) { return memorySourceSchemas(false) }, idempotent: true,
}

var memorySearchTool = toolDefinition{
	name: "search_memory_sources", title: "Search Memory sources",
	description: "Search indexed Markdown. Pending text may be missing. Reuse q, relative folder and limit (default 20) with next as cursor.",
	schemas:     func() (schema, schema) { return memorySourceSchemas(true) }, idempotent: true,
}

const memoryCollectionField = "collection_id"

func memoryCollectionsSchemas() (schema, schema) {
	ref := objectSchema(schema{schemaVaultIDField: uuidSchema(), memoryCollectionField: uuidSchema()}, schemaVaultIDField, memoryCollectionField)
	return rootObjectSchema(schema{}), rootObjectSchema(withPrivateCache(schema{
		memoryItemsField: arraySchema(ref, 0),
	}), cacheRequired(memoryItemsField)...)
}

func memorySourceSchemas(search bool) (schema, schema) {
	input := schema{memoryCollectionField: uuidSchema(), schemaLimitField: integerSchema(1, 100), schemaCursorField: cursorSchema()}
	required := []string{memoryCollectionField}
	fields := schema{
		"okf":                 memoryOKFAnnotationSchema(),
		memoryCollectionField: uuidSchema(), "lineage_id": uuidSchema(), schemaVaultIDField: uuidSchema(),
		schemaPathField: stringSchema(maxPathCharacters), schemaNodeIDField: integerSchema(1, math.MaxInt64),
		versionField: uuidSchema(), schemaSHA256Field: sha256Schema(), schemaSizeField: integerSchema(0, math.MaxInt64),
		"observed_at": dateTimeSchema(), "readiness": enumSchema("ready", "partial", "pending", "not_indexed"),
	}
	if search {
		q := stringSchema(8192)
		q["minLength"] = 1
		input["q"] = q
		input["folder"] = discoveryStringSchema()
		required = append(required, "q")
		fields["snippet"] = stringSchema(240)
	}
	item := objectSchema(fields, memoryCollectionField, "lineage_id", schemaVaultIDField, schemaPathField, schemaNodeIDField, versionField, schemaSHA256Field, schemaSizeField, "observed_at", "readiness")
	return rootObjectSchema(input, required...), rootObjectSchema(withPrivateCache(schema{
		memoryItemsField: arraySchema(item, 100), "complete_as_of": dateTimeSchema(), "capture_mode": enumSchema("starting", "native", "polling"),
		schemaTotalField: integerSchema(0, 0), "next": cursorSchema(),
	}), cacheRequired(memoryItemsField, "complete_as_of", "capture_mode", schemaTotalField)...)
}

type memoryCollectionsOutput struct {
	privateCache
	api.MemoryCollectionPage
}

func listMemoryCollections(ctx context.Context, lease *daemonLease, raw []byte) (memoryCollectionsOutput, error) {
	if err := decodeReadArguments(raw, &struct{}{}); err != nil {
		return memoryCollectionsOutput{}, err
	}
	page, err := daemonRead(ctx, lease, func(ctx context.Context, c *daemonconn.Connection) (api.MemoryCollectionPage, error) {
		return c.MemoryCollections(ctx)
	})
	if err != nil {
		return memoryCollectionsOutput{}, err
	}
	return memoryCollectionsOutput{privateCache: newPrivateCache(), MemoryCollectionPage: page}, nil
}

type memorySourcesOutput struct {
	privateCache
	api.MemorySourcePage
}

func readMemorySources(ctx context.Context, lease *daemonLease, raw []byte, search bool) (memorySourcesOutput, error) {
	var input struct {
		CollectionID string         `json:"collection_id"`
		Q            string         `json:"q"`
		Folder       jsontext.Value `json:"folder"`
		Limit        int            `json:"limit"`
		Cursor       string         `json:"cursor"`
	}
	if err := decodeReadArguments(raw, &input); err != nil {
		return memorySourcesOutput{}, err
	}
	if search && strings.TrimSpace(input.Q) == "" || !search && input.Q != "" {
		return memorySourcesOutput{}, invalidToolArgumentsError()
	}
	// Keep explicit null distinct from omission, which searches the whole collection.
	var folder string
	if input.Folder != nil {
		if !search || decodeReadArguments(input.Folder, &folder) != nil {
			return memorySourcesOutput{}, invalidToolArgumentsError()
		}
		var ok bool
		if folder, ok = api.NormalizeMemorySearchFolder(folder); !ok {
			return memorySourcesOutput{}, invalidToolArgumentsError()
		}
	}
	// Like other scoped Memory reads, never replay a folder against a replacement daemon.
	page, err := daemonReadWithRetry(ctx, lease, input.Folder == nil, func(ctx context.Context, c *daemonconn.Connection) (api.MemorySourcePage, error) {
		if input.Folder != nil {
			return c.SearchMemoryFolder(ctx, input.CollectionID, input.Q, folder, input.Cursor, input.Limit)
		}
		return c.MemorySources(ctx, input.CollectionID, input.Q, input.Cursor, input.Limit)
	})
	if err != nil {
		return memorySourcesOutput{}, err
	}
	return memorySourcesOutput{privateCache: newPrivateCache(), MemorySourcePage: page}, nil
}
