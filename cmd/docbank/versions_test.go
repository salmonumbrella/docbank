package main

import (
	"bytes"
	"context"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/apiclient"
	"go.kenn.io/docbank/internal/daemonconn"
)

func TestVersionPruneReportExplainsRetainedVersions(t *testing.T) {
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	writeVersionPruneReport(cmd, api.VersionPruneReport{
		DependencyRetained: []api.ContentVersion{{}, {}},
	})
	assert.Contains(t, out.String(), "retained 2 selected version(s) protected by dependencies or holds")
}

func TestVersionsShowIncludesAuxiliaryMD5(t *testing.T) {
	_ = setupVaultHome(t)
	source := writeSourceFile(t, "versioned.txt", "versioned content")
	_, err := runCLI(t, "add", source, "--dest", "/archive")
	require.NoError(t, err)

	c, err := daemonconn.Ensure(context.Background())
	require.NoError(t, err)
	node, err := c.API().ResolvePath(context.Background(), &apiclient.ResolvePathRequestOptions{Query: &apiclient.ResolvePathQuery{Path: "/archive/versioned.txt"}})

	require.NoError(t, err)
	require.NotEmpty(t, node.MD5)

	out, err := runCLI(t, "versions", "show", node.CurrentVersionID)
	require.NoError(t, err, out)
	assert.Contains(t, out, "Blob:           "+node.BlobHash)
	assert.Contains(t, out, "MD5:            "+node.MD5)
}
