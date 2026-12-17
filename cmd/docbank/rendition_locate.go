package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"uuid"

	"github.com/spf13/cobra"
	"go.kenn.io/docbank/document"
	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/apiclient"
	"go.kenn.io/docbank/internal/daemonconn"
	"go.kenn.io/docbank/internal/store"
)

func newRenditionLocateCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "locate <path-or-id> --quote <text>",
		Short: "Find citation ranges for a quote in retained Markdown",
		Long: `Searches the verified Markdown body and prints JSON.
For a historical version, supply its active attachment ID.
Exits 0 for a unique match and 8 for ambiguity or no match.`,
		Example: `  docbank rendition locate id:12 --quote "Payment due"
  docbank rendition locate /invoice.pdf --quote INV-5 --match normalized`,
		Args: cobra.ExactArgs(1),
	}
	var options renditionWindowOptions
	var version, quote, match string
	options.bindRenditionFlags(cmd)
	cmd.Flags().Bool("json", false, "print JSON to stdout (the default)")
	cmd.Flags().StringVar(&version, "version", "", "content-version UUID (default: current version)")
	cmd.Flags().StringVar(&quote, "quote", "", "passage to find (1–2000 Unicode characters)")
	cmd.Flags().StringVar(&match, "match", document.TextQuoteExact, "matching mode (exact or normalized)")
	_ = cmd.MarkFlagRequired("quote")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if err := options.parseSelection(cmd, args[0], version); err != nil {
			return err
		}
		if match == "" || document.ValidateTextQuote(quote, match) != nil {
			return usageError(errors.New("provide a nonblank quote of up to 2000 characters and --match exact or normalized"))
		}
		c, err := daemonconn.Ensure(cmd.Context())
		if err != nil {
			return err
		}
		defer func() { _ = c.Close() }()
		return runRenditionLocate(cmd, c, options, quote, match)
	}
	return cmd
}

func runRenditionLocate(cmd *cobra.Command, c *daemonconn.Connection, options renditionWindowOptions, quote, match string) error {
	ctx := cmd.Context()
	node, err := options.selector.resolve(ctx, c)
	if err != nil {
		return err
	}
	if node.Kind != "file" {
		return usageError(errors.New("rendition locate requires a file"))
	}
	var request document.TextQuoteRequest
	if options.version != uuid.Nil() && options.version.String() != node.CurrentVersionID {
		request, err = historicalQuoteIdentity(ctx, c, node, options)
		if err != nil {
			return err
		}
	} else {
		options.maxChars = 1
		options.includeEmpty = true
		window, err := readCurrentWindow(ctx, c, node, &options)
		if err != nil {
			return err
		}
		request = document.TextQuoteRequest{VaultUID: uuid.MustParse(window.VaultID), NodeID: node.ID,
			ContentVersionID: options.version, ContentSHA256: node.BlobHash, RenditionAttachmentID: window.AttachmentID,
			BuildID: window.BuildID, RenditionSHA256: window.Checksum}
	}
	request.Quote, request.Match = quote, match
	result, err := c.LocateTextQuote(ctx, request)
	if err != nil {
		return err
	}
	if err := writeCLIJSON(cmd.OutOrStdout(), result); err != nil {
		return err
	}
	switch result.Status {
	case document.TextQuoteAmbiguous:
		return &exitError{code: exitQuoteNotUnique, err: errors.New("quote is ambiguous; choose a candidate or provide more context")}
	case document.TextQuoteNotFound:
		return &exitError{code: exitQuoteNotUnique, err: errors.New("quote not found in this rendition")}
	}
	return nil
}

// Windows and document summaries only describe the current version. A range
// read binds a pinned attachment to its version, build and whole-artifact hash.
func historicalQuoteIdentity(ctx context.Context, c *daemonconn.Connection, node api.Node, options renditionWindowOptions) (document.TextQuoteRequest, error) {
	var request document.TextQuoteRequest
	if options.attachment == "" {
		return request, usageError(errors.New("a historical version requires --attachment for that version"))
	}
	version, err := c.API().GetContentVersion(ctx, &apiclient.GetContentVersionRequestOptions{
		PathParams: &apiclient.GetContentVersionPath{VersionID: options.version.String()}})
	if err != nil {
		return request, err
	}
	if version == nil || version.ID != options.version.String() || version.NodeID != node.ID || !canonicalSHA256(version.BlobHash) {
		return request, fmt.Errorf("version does not match the selected file: %w", store.ErrNotFound)
	}
	stream, err := c.RenditionRange(ctx, options.attachment, 0, 1)
	if err != nil {
		return request, err
	}
	defer func() { _ = stream.Close() }()
	if stream.VersionID != version.ID {
		return request, fmt.Errorf("attachment does not belong to the selected version: %w", store.ErrNotFound)
	}
	if _, err = stream.CopyVerified(io.Discard); err != nil {
		return request, err
	}
	if options.profile != "" {
		profiles, err := windowProfiles(ctx, c)
		if err != nil {
			return request, err
		}
		profile, err := windowProfileFingerprint(profiles, options.profile)
		if err != nil {
			return request, err
		}
		if profile != stream.ProfileFingerprint {
			return request, fmt.Errorf("attachment does not belong to profile %q: %w", options.profile, store.ErrNotFound)
		}
	}
	vault, err := inspectionVaultID(ctx, c)
	if err != nil {
		return request, err
	}
	return document.TextQuoteRequest{VaultUID: vault, NodeID: node.ID, ContentVersionID: options.version,
		ContentSHA256: version.BlobHash, RenditionAttachmentID: stream.AttachmentID, BuildID: stream.BuildID,
		RenditionSHA256: stream.BlobHash}, nil
}
