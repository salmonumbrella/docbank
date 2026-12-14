package mcp

import (
	"context"

	"go.kenn.io/docbank/internal/daemonconn"
)

const memoryStatusField = "status"

func readMemoryDiscovery[Q interface{ Validate() error }, R any](ctx context.Context, lease *daemonLease, raw []byte, call func(*daemonconn.Connection, context.Context, Q) (R, error)) (R, error) {
	var q Q
	if len(raw) > 16<<10 || decodeReadArguments(raw, &q) != nil || q.Validate() != nil {
		var zero R
		return zero, invalidToolArgumentsError()
	}
	return daemonReadWithRetry(ctx, lease, false, func(ctx context.Context, c *daemonconn.Connection) (R, error) {
		return call(c, ctx, q)
	})
}

func discoveryInputSchema(fields schema, required ...string) schema {
	fields["collection_id"] = uuidSchema()
	fields["limit"] = integerSchema(1, 100)
	fields["cursor"] = cursorSchema()
	return rootObjectSchema(fields, append(required, "collection_id")...)
}

func discoveryOutputSchema(fields schema, required ...string) schema {
	fields["collection_id"] = memoryIDSchema()
	out := rootObjectSchema(withPrivateCache(fields), cacheRequired(append(required, "collection_id")...)...)
	out["$defs"] = schema{"id": uuidSchema()}
	return out
}

func discoveryPageSchema(fields schema, required ...string) schema {
	fields["truncated"] = booleanSchema()
	fields["next_cursor"] = cursorSchema()
	return discoveryOutputSchema(fields, append(required, "truncated")...)
}

func discoveryStringSchema() schema {
	s := stringSchema(16 << 10)
	s["minLength"] = 1
	return s
}
