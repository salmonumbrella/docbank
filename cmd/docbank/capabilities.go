package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"go.kenn.io/docbank/internal/mcp"
)

type capabilityDocument struct {
	SchemaVersion int                  `json:"schema_version"`
	Commands      []commandCapability  `json:"commands"`
	MCPTools      []mcp.ToolCapability `json:"mcp_tools"`
}

type commandCapability struct {
	Path                string                   `json:"path"`
	Operation           string                   `json:"operation"`
	WriteTargets        []string                 `json:"write_targets"`
	Destructive         bool                     `json:"destructive"`
	PreviewDefault      bool                     `json:"preview_default"`
	ApplyFlag           string                   `json:"apply_flag"`
	Requires            []string                 `json:"requires"`
	ConditionalRequires []conditionalRequirement `json:"conditional_requires"`
	ExitCodes           []int                    `json:"exit_codes"`
}

type conditionalRequirement struct {
	Requirement string `json:"requirement"`
	When        string `json:"when"`
}

// Start from the installed tree, including hidden workers. Compatibility
// copies share the canonical command's effects and get no extra entry.
func buildCapabilities(root *cobra.Command) (capabilityDocument, error) {
	var doc capabilityDocument
	if !slices.ContainsFunc(root.Commands(), func(child *cobra.Command) bool { return child.Name() == "help" }) {
		return doc, errors.New("configure command groups before building capabilities")
	}
	var walk func(*cobra.Command) error
	walk = func(cmd *cobra.Command) error {
		if cmd.Runnable() && cmd.Annotations[helpOnlyAnnotation] == "" {
			path := canonicalCommandPath(cmd)
			effect, ok := commandEffects[path]
			if !ok {
				return fmt.Errorf("unclassified command %q", path)
			}
			if cmd.Annotations[legacyCommandReplacement] == "" {
				entry := commandCapability{
					Path: path, Operation: effect.operation, WriteTargets: effect.targets,
					Destructive: effect.destructive, Requires: effect.requires, ExitCodes: effect.exitCodes(),
				}
				if path == "docbank document add" {
					entry.ConditionalRequires = []conditionalRequirement{{Requirement: capRemote, When: "source is a URL"}}
				}
				if flag := cmd.Flags().Lookup("run"); flag != nil && flag.Value.Type() == "bool" && flag.DefValue == "false" {
					entry.PreviewDefault, entry.ApplyFlag = true, "--run"
				}
				doc.Commands = append(doc.Commands, entry)
			}
		}
		for _, child := range cmd.Commands() {
			if err := walk(child); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(root); err != nil {
		return doc, err
	}
	slices.SortFunc(doc.Commands, func(a, b commandCapability) int { return strings.Compare(a.Path, b.Path) })
	doc.SchemaVersion = 1
	doc.MCPTools = mcp.ToolCapabilities()
	return doc, nil
}

// Each host composes one server at startup. Serve these exact CLI bytes from
// memory, without consulting the command tree on a client request.
func capabilityDocumentJSON() ([]byte, error) {
	doc, err := buildCapabilities(rootCmd)
	if err != nil {
		return nil, fmt.Errorf("building capabilities: %w", err)
	}
	var buf bytes.Buffer
	if err := writeCLIJSON(&buf, doc); err != nil {
		return nil, fmt.Errorf("encoding capabilities: %w", err)
	}
	return buf.Bytes(), nil
}

func newCapabilitiesCommand() *cobra.Command {
	var path string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "capabilities",
		Short: "List command effects, requirements and MCP tool permissions",
		Long: `Inspect this build offline. Effects include optional flags and requirements
describe the default form. Use --command to inspect one command.
The MCP list includes disabled tools and the flags that expose them.`,
		Example: `  docbank cli capabilities --json
  docbank cli capabilities --command "trash empty"`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			doc, err := buildCapabilities(cmd.Root())
			if err != nil {
				return err
			}
			if cmd.Flags().Changed("command") {
				words := strings.Fields(path)
				if len(words) > 0 && words[0] == cmd.Root().Name() {
					words = words[1:]
				}
				target, rest, err := cmd.Root().Find(words)
				index := slices.IndexFunc(doc.Commands, func(c commandCapability) bool {
					return c.Path == canonicalCommandPath(target)
				})
				if err != nil || len(rest) != 0 || index < 0 || slices.ContainsFunc(words, func(s string) bool { return strings.HasPrefix(s, "-") }) {
					return withHint(usageError(fmt.Errorf("unknown command %q", path)), `run "docbank cli capabilities" to list commands`)
				}
				doc.Commands = doc.Commands[index : index+1]
				doc.MCPTools = nil
			}
			if asJSON {
				return writeCLIJSON(cmd.OutOrStdout(), doc)
			}
			return writeCapabilities(cmd.OutOrStdout(), doc)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON to stdout")
	cmd.Flags().StringVar(&path, "command", "", "show one command path, with or without docbank")
	return cmd
}

func writeCapabilities(out io.Writer, doc capabilityDocument) error {
	w := tabwriter.NewWriter(out, 2, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "COMMAND\tOPERATION\tWRITE TARGETS\tDESTRUCTIVE\tPREVIEW\tAPPLY\tREQUIRES\tCONDITIONAL REQUIREMENTS\tEXITS")
	for _, c := range doc.Commands {
		var conditional []string
		for _, requirement := range c.ConditionalRequires {
			conditional = append(conditional, requirement.Requirement+" ("+requirement.When+")")
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%t\t%t\t%s\t%s\t%s\t%v\n", c.Path, c.Operation,
			strings.Join(c.WriteTargets, ","), c.Destructive, c.PreviewDefault, c.ApplyFlag, strings.Join(c.Requires, ","), strings.Join(conditional, ","), c.ExitCodes)
	}
	if len(doc.MCPTools) > 0 {
		_, _ = fmt.Fprintln(w, "\nMCP TOOL\tWRITE\tDESTRUCTIVE\tIDEMPOTENT\tOPEN WORLD\tALLOW FLAG")
		for _, tool := range doc.MCPTools {
			_, _ = fmt.Fprintf(w, "%s\t%t\t%t\t%t\t%t\t%s\n", tool.Name, tool.Write, tool.Destructive, tool.Idempotent, tool.OpenWorld, tool.AllowFlag)
		}
	}
	if err := w.Flush(); err != nil {
		return fmt.Errorf("writing capabilities: %w", err)
	}
	return nil
}
