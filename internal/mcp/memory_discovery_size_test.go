package mcp

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/docbank/internal/api"
)

func TestMemoryDiscoveryLargeInspection(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../daemonconn/testdata/memory_discovery.json")
	require.NoError(t, err)
	var cases []struct {
		Tool   string         `json:"tool"`
		Report jsontext.Value `json:"report"`
	}
	require.NoError(t, json.Unmarshal(raw, &cases))
	var inspection api.InspectMemoryCitationsReport
	for _, tc := range cases {
		if tc.Tool == inspectMemoryCitationsTool.name {
			require.NoError(t, json.Unmarshal(tc.Report, &inspection))
		}
	}
	require.Len(t, inspection.Sources, 1)
	inspection.Sources[0].Title = strings.Repeat("x", 600<<10)
	value := inspectMemoryCitationsOutput{newPrivateCache(), inspection}
	validator := mustResolveSchema(catalogMap(toolCatalog(ServerOptions{}))[inspectMemoryCitationsTool.name].OutputSchema)
	result, err := boundedToolSuccess(validator, value, nil)
	require.NoError(t, err)
	body, err := json.Marshal(result)
	require.NoError(t, err)
	require.Less(t, len(body), maxToolResponseBytes)
	require.Equal(t, 1, strings.Count(string(body), inspection.Sources[0].Title))
	value.Sources[0].Title = strings.Repeat("x", maxToolResponseBytes)
	_, err = boundedToolSuccess(validator, value, nil)
	require.ErrorIs(t, err, errToolResultTooLarge)
}
