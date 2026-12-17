package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func snapshotCapabilityTree(root *cobra.Command) string {
	var b strings.Builder
	var walk func(*cobra.Command)
	walk = func(c *cobra.Command) {
		_, _ = fmt.Fprintf(&b, "%s %v %p %p %p %p\n", c.Use, c.Annotations, c.Run, c.RunE, c.Args, c.PreRunE)
		for _, flags := range []*pflag.FlagSet{c.Flags(), c.PersistentFlags()} {
			flags.VisitAll(func(f *pflag.Flag) {
				_, _ = fmt.Fprintf(&b, "%s %s %s %t %v\n", f.Name, f.DefValue, f.Value.String(), f.Changed, f.Annotations)
			})
		}
		for _, child := range c.Commands() {
			walk(child)
		}
	}
	walk(root)
	return b.String()
}

func TestCapabilitiesDrift(t *testing.T) {
	unconfigured := &cobra.Command{Use: "docbank"}
	_, err := buildCapabilities(unconfigured)
	require.ErrorContains(t, err, "configure")
	unconfigured.AddCommand(&cobra.Command{Use: "unclassified", Run: func(*cobra.Command, []string) {}})
	configureCommandGroups(unconfigured)
	_, err = buildCapabilities(unconfigured)
	require.ErrorContains(t, err, "unclassified command")

	configureCommandGroups(rootCmd)
	before := snapshotCapabilityTree(rootCmd)
	doc, err := buildCapabilities(rootCmd)
	require.NoError(t, err)
	first, err := capabilityDocumentJSON()
	require.NoError(t, err)
	second, err := capabilityDocumentJSON()
	require.NoError(t, err)
	assert.Equal(t, first, second)
	assert.Equal(t, before, snapshotCapabilityTree(rootCmd))
	require.Equal(t, 1, doc.SchemaVersion)
	add := slices.IndexFunc(doc.Commands, func(entry commandCapability) bool { return entry.Path == "docbank document add" })
	require.NotEqual(t, -1, add)
	assert.Equal(t, []conditionalRequirement{{Requirement: capRemote, When: "source is a URL"}}, doc.Commands[add].ConditionalRequires)
	require.Len(t, doc.Commands, len(commandEffects))
	seen := map[string]bool{}
	var pins []string
	for _, entry := range doc.Commands {
		path := entry.Path
		encoded, err := json.Marshal(entry)
		require.NoError(t, err)
		pins = append(pins, "command\t"+string(encoded))
		assert.False(t, seen[path], path)
		seen[path] = true
		cmd, rest, err := rootCmd.Find(strings.Fields(strings.TrimPrefix(path, "docbank ")))
		require.NoError(t, err)
		require.Empty(t, rest, path)
		assert.Equal(t, path, cmd.CommandPath())
		assert.Empty(t, cmd.Annotations[helpOnlyAnnotation])
		assert.True(t, cmd.Runnable())
		assert.Contains(t, []string{"read", "write", "introspect"}, entry.Operation, path)
		if entry.Operation == "write" {
			assert.NotEmpty(t, entry.WriteTargets, path)
		} else {
			for _, target := range entry.WriteTargets {
				assert.Equal(t, capFile, target, path)
			}
		}
		if entry.Operation == "introspect" {
			assert.Empty(t, entry.Requires, path)
		}
		for _, target := range entry.WriteTargets {
			assert.Contains(t, []string{capVault, capFile, capProcess, capRepository, capConfig, capService, capRemoteDaemon, capAgent}, target, path)
		}
		for _, need := range entry.Requires {
			assert.Contains(t, []string{capDaemon, capRepository, capProfile, capRemote}, need, path)
		}
		require.Subset(t, entry.ExitCodes, []int{0, 1, 2}, path)
		for _, code := range entry.ExitCodes {
			assert.Contains(t, []int{0, 1, 2, 3, 4, 5, 6, 7}, code, path)
		}
		if entry.Destructive {
			pins = append(pins, "destructive\t"+path)
		}
		assert.Equal(t, entry.PreviewDefault, entry.ApplyFlag != "")
		if entry.PreviewDefault {
			flag := cmd.Flags().Lookup(strings.TrimPrefix(entry.ApplyFlag, "--"))
			require.NotNil(t, flag, path)
			assert.Equal(t, "bool", flag.Value.Type())
			assert.Equal(t, "false", flag.DefValue)
			pins = append(pins, "preview\t"+path+"\t"+entry.ApplyFlag)
		}
	}
	for path := range commandEffects {
		assert.True(t, seen[path], path)
	}
	exposed := map[string]bool{}
	for _, tool := range doc.MCPTools {
		flag := tool.AllowFlag
		if flag != "" {
			require.NotNil(t, mcpCmd.PersistentFlags().Lookup(strings.TrimPrefix(flag, "--")), flag)
			exposed[flag] = true
		} else {
			flag = "-"
		}
		pins = append(pins, "tool\t"+tool.Name+"\t"+flag)
	}
	mcpCmd.PersistentFlags().VisitAll(func(flag *pflag.Flag) {
		if strings.HasPrefix(flag.Name, "allow-") {
			assert.True(t, exposed["--"+flag.Name], flag.Name)
		}
	})
	slices.Sort(pins)
	got := strings.Join(pins, "\n") + "\n"
	const path = "testdata/capabilities/pinned.golden"
	if *updateHelpGolden {
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(got), 0o644))
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, strings.ReplaceAll(string(want), "\r\n", "\n"), got)
}

func TestCapabilitiesCommand(t *testing.T) {
	defer resetFlags(rootCmd)
	for _, path := range []string{"docbank document remove", "document remove", "rm"} {
		resetFlags(rootCmd)
		var out, diag bytes.Buffer
		require.Equal(t, 0, runProcess([]string{"cli", "capabilities", "--json", "--command", path}, &out, &diag), diag.String())
		var doc capabilityDocument
		require.NoError(t, json.Unmarshal(out.Bytes(), &doc))
		require.Len(t, doc.Commands, 1)
		assert.Equal(t, "docbank document remove", doc.Commands[0].Path)
		assert.False(t, doc.Commands[0].Destructive)
		assert.Contains(t, out.String(), `"mcp_tools":[]`)
	}
	for _, args := range [][]string{{"--command", "unknown"}, {"--command", ""}, {"--command", "vault"}, {"--command", "vault info extra"}, {"--command", "vault gc --run"}, {"--unknown"}, {"stray"}} {
		resetFlags(rootCmd)
		var out, diag bytes.Buffer
		require.Equal(t, exitUsage, runProcess(append([]string{"cli", "capabilities", "--json"}, args...), &out, &diag), diag.String())
		assert.Empty(t, out.String())
		var envelope processErrorEnvelope
		require.NoError(t, json.Unmarshal(diag.Bytes(), &envelope))
		assert.Equal(t, exitUsage, envelope.Error.Exit)
	}
	for _, mode := range []string{"--json", "--json=false"} {
		resetFlags(rootCmd)
		var diag bytes.Buffer
		code := runProcess([]string{"cli", "capabilities", mode}, reportTestWriter(func([]byte) (int, error) { return 0, io.ErrClosedPipe }), &diag)
		assert.Equal(t, exitGeneral, code, diag.String())
	}
	resetFlags(rootCmd)
	var out, diag bytes.Buffer
	require.Equal(t, exitSuccess, runProcess([]string{"cli", "capabilities"}, &out, &diag))
	assert.Contains(t, out.String(), "docbank trash empty")
	assert.Contains(t, out.String(), "--run")
	assert.Contains(t, out.String(), "--allow-processing")
}

func TestCapabilitiesOffline(t *testing.T) {
	bin := buildDocbank(t)
	for _, poisoned := range []bool{false, true} {
		user, vault := t.TempDir(), filepath.Join(t.TempDir(), "vault")
		if poisoned {
			require.NoError(t, os.Mkdir(vault, 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(vault, "config.toml"), []byte("[invalid TOML"), 0o600))
		}
		env := append(cliSearchChildEnv(user, vault), "DOCBANK_LOCK_DIR="+filepath.Join(user, "locks"), "DOCBANK_TELEMETRY_ENABLED=0")
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		t.Cleanup(cancel)
		cli := exec.CommandContext(ctx, bin, "cli", "capabilities", "--json")
		cli.Env = env
		document, err := cli.Output()
		require.NoError(t, err)
		configureCommandGroups(rootCmd)
		capabilities, err := capabilityDocumentJSON()
		require.NoError(t, err)
		require.Equal(t, string(capabilities), string(document))
		server := exec.CommandContext(ctx, bin, "mcp")
		server.Env = env
		input, err := server.StdinPipe()
		require.NoError(t, err)
		output, err := server.StdoutPipe()
		require.NoError(t, err)
		require.NoError(t, server.Start())
		t.Cleanup(func() {
			if server.ProcessState == nil {
				_ = server.Process.Kill()
				_ = server.Wait()
			}
		})
		reader := bufio.NewReader(output)
		exchange := func(method, params string) []byte {
			t.Helper()
			_, err := fmt.Fprintf(input, `{"jsonrpc":"2.0","id":1,"method":%q,"params":{%s"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}`+"\n", method, params)
			require.NoError(t, err)
			line, err := reader.ReadBytes('\n')
			require.NoError(t, err)
			return line
		}
		var response struct {
			Result struct {
				Resources []struct {
					URI  string `json:"uri"`
					Size int    `json:"size"`
				} `json:"resources"`
				Contents []struct {
					Text string `json:"text"`
				} `json:"contents"`
			} `json:"result"`
		}
		require.NoError(t, json.Unmarshal(exchange("resources/list", ""), &response))
		require.Len(t, response.Result.Resources, 1)
		require.Equal(t, "docbank://capabilities", response.Result.Resources[0].URI)
		require.Equal(t, len(document), response.Result.Resources[0].Size)
		require.NoError(t, json.Unmarshal(exchange("resources/read", `"uri":"docbank://capabilities",`), &response))
		require.Len(t, response.Result.Contents, 1)
		assert.Equal(t, string(document), response.Result.Contents[0].Text)
		require.NoError(t, input.Close())
		require.NoError(t, server.Wait())
		entries, err := os.ReadDir(user)
		require.NoError(t, err)
		assert.Empty(t, entries)
		entries, err = os.ReadDir(vault)
		if poisoned {
			require.NoError(t, err)
			require.Len(t, entries, 1)
			assert.Equal(t, "config.toml", entries[0].Name())
		} else {
			assert.ErrorIs(t, err, os.ErrNotExist)
		}
	}
}
