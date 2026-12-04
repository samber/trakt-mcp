package tools

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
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
	pluginIconPath = "../../plugin/assets/icon.png"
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

const (
	// pluginRepoRoot is the repository root, relative to this package.
	pluginRepoRoot = "../.."
	// claudePluginDir is the Claude directory plugin folder, relative to this package.
	claudePluginDir = "../../plugin/claude"
	// claudeAuthMetadataPath is the RFC 8414 authorization server metadata
	// path the server serves, which the bundle's authServerMetadataUrl names.
	claudeAuthMetadataPath = "/.well-known/oauth-authorization-server"
	// openAIAuthorizePath ends the OpenAI package's authorizationUrl; trimming
	// it leaves the server's base URL.
	openAIAuthorizePath = "/oauth/authorize"
	// claudeMinReadmeWords is the README length the directory's validation
	// requires; a shorter README blocks submission.
	claudeMinReadmeWords = 40
	// claudeMaxNameLen is the directory's limit on a plugin name.
	claudeMaxNameLen = 64
)

// claudePluginNamePattern is the directory's plugin name rule: lowercase
// letters, digits and hyphens, starting and ending with a letter or digit.
var claudePluginNamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

// TestClaudePluginPackage pins the rules the Claude directory's validation
// applies to plugin/claude: manifest fields, one remote https MCP server that
// matches the OpenAI package, a README of enough words and a manifest license.
func TestClaudePluginPackage(t *testing.T) {
	t.Parallel()

	var manifest struct {
		Name        string `json:"name"`
		DisplayName string `json:"displayName"`
		Version     string `json:"version"`
		Description string `json:"description"`
		License     string `json:"license"`
		Author      struct {
			Name string `json:"name"`
		} `json:"author"`
	}

	readPluginJSON(t, filepath.Join(claudePluginDir, ".claude-plugin/plugin.json"), &manifest)

	if len(manifest.Name) > claudeMaxNameLen || !claudePluginNamePattern.MatchString(manifest.Name) {
		t.Errorf("plugin name %q breaks the directory's name rule", manifest.Name)
	}

	if manifest.DisplayName == "" || manifest.Version == "" || manifest.Description == "" || manifest.Author.Name == "" || manifest.License == "" {
		t.Errorf("displayName, version, description, author.name and license are required, got %+v", manifest)
	}

	checkClaudeMCP(t)
	checkClaudeReadme(t)
}

// checkClaudeReadme checks the README length the directory requires: it
// becomes the listing description.
func checkClaudeReadme(t *testing.T) {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join(claudePluginDir, "README.md"))
	if err != nil {
		t.Fatalf("read README: %v", err)
	}

	if words := len(strings.Fields(string(raw))); words < claudeMinReadmeWords {
		t.Errorf("README has %d words, the directory requires at least %d", words, claudeMinReadmeWords)
	}
}

// checkClaudeMCP checks the bundle's one remote server and that its URL,
// metadata URL and scope agree with the OpenAI package's.
func checkClaudeMCP(t *testing.T) {
	t.Helper()

	type server struct {
		Type  string `json:"type"`
		URL   string `json:"url"`
		OAuth struct {
			AuthServerMetadataURL string `json:"authServerMetadataUrl"`
			Scopes                string `json:"scopes"`
		} `json:"oauth"`
		Extensions struct {
			OpenAI struct {
				Auth struct {
					AuthorizationURL string   `json:"authorizationUrl"`
					BaseScopes       []string `json:"baseScopes"`
				} `json:"auth"`
			} `json:"com.openai"`
		} `json:"extensions"`
	}

	type mcpFile struct {
		MCPServers map[string]server `json:"mcpServers"`
	}

	var claudeMCP, openaiMCP mcpFile

	readPluginJSON(t, filepath.Join(claudePluginDir, ".mcp.json"), &claudeMCP)
	readPluginJSON(t, pluginMCPPath, &openaiMCP)

	if len(claudeMCP.MCPServers) != 1 {
		t.Fatalf("claude .mcp.json declares %d servers, want 1", len(claudeMCP.MCPServers))
	}

	for name, srv := range claudeMCP.MCPServers {
		if srv.Type != "http" || !strings.HasPrefix(srv.URL, "https://") {
			t.Errorf("server %q: type=%q url=%q, want type http and an https URL", name, srv.Type, srv.URL)
		}

		other := openaiMCP.MCPServers[name]

		if srv.URL != other.URL {
			t.Errorf("server %q url = %q, the OpenAI package uses %q: keep both in step", name, srv.URL, other.URL)
		}

		openaiAuth := other.Extensions.OpenAI.Auth
		wantMetadata := strings.TrimSuffix(openaiAuth.AuthorizationURL, openAIAuthorizePath) + claudeAuthMetadataPath

		if srv.OAuth.AuthServerMetadataURL != wantMetadata {
			t.Errorf("server %q authServerMetadataUrl = %q, want %q (host of the OpenAI authorizationUrl)", name, srv.OAuth.AuthServerMetadataURL, wantMetadata)
		}

		if want := strings.Join(openaiAuth.BaseScopes, " "); srv.OAuth.Scopes != want {
			t.Errorf("server %q oauth.scopes = %q, the OpenAI baseScopes are %q", name, srv.OAuth.Scopes, want)
		}
	}
}

// readPluginJSON decodes the JSON file at path into v. It reads through
// fs.ReadFile on the repository root, not os.ReadFile on a variable path
// (gosec G304): every path is repository-relative.
func readPluginJSON(t *testing.T, path string, v any) {
	t.Helper()

	raw, err := fs.ReadFile(os.DirFS(pluginRepoRoot), strings.TrimPrefix(filepath.ToSlash(path), pluginRepoRoot+"/"))
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}

	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
}
