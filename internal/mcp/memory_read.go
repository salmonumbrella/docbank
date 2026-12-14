package mcp

import (
	"context"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/daemonconn"
)

var memoryReadTool = toolDefinition{
	name: "read_memory", title: "Read original Memory Markdown",
	description: "Read untrusted original bytes by collection and relative path, current lineage or exact version. " +
		"Choose a full heading or its absolute byte start. Keep that selector, pin the returned version, lineage and observed_at, " +
		"and resume at next_offset in bytes. Join decoded pages before interpreting UTF-8.",
	schemas: memoryReadSchemas, idempotent: true,
}

var memoryOutlineTool = toolDefinition{
	name: "get_memory_outline", title: "Read Memory headings",
	description: "List untrusted Markdown heading previews and absolute byte bounds. Use start as heading_start in read_memory. " +
		"Pin the returned version, lineage and observed_at for subsequent pages. Offset counts headings.",
	schemas: memoryOutlineSchemas, idempotent: true,
}

var memoryHistoryTool = toolDefinition{
	name: "list_memory_history", title: "List recoverable Memory versions",
	description: "List surviving observations and checkpoint times by former relative path or lineage. " +
		"Pass next_cursor as cursor to continue. A reused path may have separate lineages. Never follow same_path_unproven automatically.",
	schemas: memoryHistorySchemas, idempotent: true,
}

type memoryReadOutput struct {
	privateCache
	api.MemoryReadPage
}

type memoryOutlineOutput struct {
	privateCache
	api.MemoryOutlinePage
}

type memoryHistoryOutput struct {
	privateCache
	api.MemoryHistoryPage
}

func decodeMemoryArguments(raw []byte, q interface{ Validate() error }) error {
	if len(raw) > 16<<10 {
		return invalidToolArgumentsError()
	}
	if err := decodeReadArguments(raw, q); err != nil {
		return err
	}
	if err := q.Validate(); err != nil {
		return invalidToolArgumentsError()
	}
	return nil
}

func readMemory(ctx context.Context, lease *daemonLease, raw []byte) (memoryReadOutput, error) {
	var q api.MemoryReadRequest
	if err := decodeMemoryArguments(raw, &q); err != nil {
		return memoryReadOutput{}, err
	}
	page, err := daemonRead(ctx, lease, func(ctx context.Context, c *daemonconn.Connection) (api.MemoryReadPage, error) {
		return c.ReadMemory(ctx, q)
	})
	if err != nil {
		return memoryReadOutput{}, err
	}
	return memoryReadOutput{newPrivateCache(), page}, nil
}

func getMemoryOutline(ctx context.Context, lease *daemonLease, raw []byte) (memoryOutlineOutput, error) {
	var q api.MemoryOutlineRequest
	if err := decodeMemoryArguments(raw, &q); err != nil {
		return memoryOutlineOutput{}, err
	}
	page, err := daemonRead(ctx, lease, func(ctx context.Context, c *daemonconn.Connection) (api.MemoryOutlinePage, error) {
		return c.GetMemoryOutline(ctx, q)
	})
	if err != nil {
		return memoryOutlineOutput{}, err
	}
	return memoryOutlineOutput{newPrivateCache(), page}, nil
}

func listMemoryHistory(ctx context.Context, lease *daemonLease, raw []byte) (memoryHistoryOutput, error) {
	var q api.MemoryHistoryRequest
	if err := decodeMemoryArguments(raw, &q); err != nil {
		return memoryHistoryOutput{}, err
	}
	page, err := daemonRead(ctx, lease, func(ctx context.Context, c *daemonconn.Connection) (api.MemoryHistoryPage, error) {
		return c.ListMemoryHistory(ctx, q)
	})
	if err != nil {
		return memoryHistoryOutput{}, err
	}
	return memoryHistoryOutput{newPrivateCache(), page}, nil
}

var memoryReadMessages = map[string]string{
	"memory_canceled":          "The Memory read was canceled.",
	"memory_timeout":           "The Memory read timed out.",
	"memory_missing":           "The watched file is missing.",
	"memory_unavailable":       "The requested Memory evidence is unavailable.",
	"memory_pending":           "Current Memory status is pending. Retry after the next scan.",
	"memory_stale":             "The Memory observation or cursor is stale. Restart from the first page.",
	"memory_ambiguous_heading": "Several headings match. Use get_memory_outline and select a heading_start.",
	"memory_heading_missing":   "The selected heading was not found.",
	"memory_invalid":           "Check the Memory selector and page bounds.",
	"memory_limit":             "The request exceeds a Memory read limit.",
	"memory_integrity":         "Docbank could not verify the original Memory bytes.",
}
