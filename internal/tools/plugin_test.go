package tools

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

const (
	// pluginManifestPath is the OpenAI plugin manifest, relative to this package.
	pluginManifestPath = "../../plugin/openai/.agent-plugin/plugin.json"
	// pluginMCPPath is the plugin's MCP server list, relative to this package.
	pluginMCPPath = "../../plugin/openai/.mcp.json"
	// pluginMCPRef is how the manifest names the MCP server list, relative to
	// the package root.
	pluginMCPRef = "./.mcp.json"
	// pluginMCPServersKey is the only top-level key the portal accepts in .mcp.json.
	pluginMCPServersKey = "mcpServers"
	// pluginIconPath is the plugin's listing icon, relative to this package.
	pluginIconPath = "../../plugin/openai/assets/icon.png"
	// siteIconPath is the website's 512 px icon, which the listing icon copies.
	siteIconPath = "../../site/public/web-app-manifest-512x512.png"
)

// TestOpenAIPluginPackage pins two upload rules of OpenAI's plugin portal: a
// manifest that does not name .mcp.json shows "No MCPs connected", and any
// top-level key of .mcp.json but mcpServers ($schema included) fails with
// "Extra inputs are not permitted".
func TestOpenAIPluginPackage(t *testing.T) {
	t.Parallel()

	var manifest struct {
		MCPServers string `json:"mcpServers"`
	}

	manifestJSON, err := os.ReadFile(pluginManifestPath)
	if err != nil {
		t.Fatalf("read %s: %v", pluginManifestPath, err)
	}

	if err := json.Unmarshal(manifestJSON, &manifest); err != nil {
		t.Fatalf("decode %s: %v", pluginManifestPath, err)
	}

	if manifest.MCPServers != pluginMCPRef {
		t.Errorf("plugin.json mcpServers = %q, want %q", manifest.MCPServers, pluginMCPRef)
	}

	var servers map[string]json.RawMessage

	serversJSON, err := os.ReadFile(pluginMCPPath)
	if err != nil {
		t.Fatalf("read %s: %v", pluginMCPPath, err)
	}

	if err := json.Unmarshal(serversJSON, &servers); err != nil {
		t.Fatalf("decode %s: %v", pluginMCPPath, err)
	}

	if _, ok := servers[pluginMCPServersKey]; !ok {
		t.Errorf(".mcp.json has no %s", pluginMCPServersKey)
	}

	for key := range servers {
		if key != pluginMCPServersKey {
			t.Errorf(".mcp.json has top-level key %q, the portal accepts only %s", key, pluginMCPServersKey)
		}
	}
}

const (
	// minPositiveReviewCases and minNegativeReviewCases are the counts OpenAI's
	// initial MCP review requires in review.test_cases.
	minPositiveReviewCases = 5
	minNegativeReviewCases = 3
	// toolsTriggeredSeparator splits the tools_triggered field into tool names.
	toolsTriggeredSeparator = ","
)

// TestOpenAIPluginReviewTestCases pins OpenAI's review rules: 5 positive and
// 3 negative cases, every field the submission requires filled in, and every
// tool named in tools_triggered registered on the server.
func TestOpenAIPluginReviewTestCases(t *testing.T) {
	t.Parallel()

	var manifest struct {
		Extensions struct {
			OpenAI struct {
				Review struct {
					TestCases struct {
						Positive []struct {
							Description      string `json:"description"`
							Prompt           string `json:"prompt"`
							ToolsTriggered   string `json:"tools_triggered"`
							ExpectedBehavior string `json:"expected_behavior"`
						} `json:"positive"`
						Negative []struct {
							Description string `json:"description"`
							Prompt      string `json:"prompt"`
						} `json:"negative"`
					} `json:"test_cases"`
				} `json:"review"`
			} `json:"com.openai"`
		} `json:"extensions"`
	}

	manifestJSON, err := os.ReadFile(pluginManifestPath)
	if err != nil {
		t.Fatalf("read %s: %v", pluginManifestPath, err)
	}

	if err := json.Unmarshal(manifestJSON, &manifest); err != nil {
		t.Fatalf("decode %s: %v", pluginManifestPath, err)
	}

	cases := manifest.Extensions.OpenAI.Review.TestCases
	if len(cases.Positive) < minPositiveReviewCases {
		t.Errorf("%d positive test cases, OpenAI requires %d", len(cases.Positive), minPositiveReviewCases)
	}

	if len(cases.Negative) < minNegativeReviewCases {
		t.Errorf("%d negative test cases, OpenAI requires %d", len(cases.Negative), minNegativeReviewCases)
	}

	registered := listTools(t, NewServer(offlineDeps()))

	for _, c := range cases.Positive {
		if c.Description == "" || c.Prompt == "" || c.ToolsTriggered == "" || c.ExpectedBehavior == "" {
			t.Errorf("positive case %q: want description, prompt, tools_triggered and expected_behavior", c.Prompt)
		}

		checkToolsRegistered(t, c.Prompt, c.ToolsTriggered, registered)
	}

	for _, c := range cases.Negative {
		if c.Description == "" || c.Prompt == "" {
			t.Errorf("negative case %q: want description and prompt", c.Prompt)
		}
	}
}

// checkToolsRegistered fails the test for each name in the comma-separated
// toolsTriggered that the server does not register.
func checkToolsRegistered[T any](t *testing.T, prompt, toolsTriggered string, registered map[string]T) {
	t.Helper()

	for name := range strings.SplitSeq(toolsTriggered, toolsTriggeredSeparator) {
		if _, ok := registered[strings.TrimSpace(name)]; !ok {
			t.Errorf("positive case %q names unknown tool %q", prompt, name)
		}
	}
}

// TestOpenAIPluginIconMatchesSiteIcon keeps the listing icon a byte-for-byte
// copy of the website icon, so a logo change cannot ship a stale icon in the
// package.
func TestOpenAIPluginIconMatchesSiteIcon(t *testing.T) {
	t.Parallel()

	pluginIcon, err := os.ReadFile(pluginIconPath)
	if err != nil {
		t.Fatalf("read %s: %v", pluginIconPath, err)
	}

	siteIcon, err := os.ReadFile(siteIconPath)
	if err != nil {
		t.Fatalf("read %s: %v", siteIconPath, err)
	}

	if !bytes.Equal(pluginIcon, siteIcon) {
		t.Errorf("%s differs from %s: copy the site icon into the package and bump its version", pluginIconPath, siteIconPath)
	}
}
