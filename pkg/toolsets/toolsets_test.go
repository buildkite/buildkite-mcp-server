package toolsets

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/buildkite/buildkite-mcp-server/pkg/buildkite"
	"github.com/buildkite/buildkite-mcp-server/pkg/trace"
	buildkiteapi "github.com/buildkite/go-buildkite/v5"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHostedQueuesThroughMCP(t *testing.T) {
	const presets = `[{"key":"linux-arm64","hostedAgents":{"instanceShape":"linux-arm64-2x4"}},{"key":"windows","hostedAgents":{"instanceShape":"windows-amd64-4x16"}},{"key":"macos","hostedAgents":{"instanceShape":"macos-arm64-m4-6x28","macosVersion":"SEQUOIA"}}]`
	var requests atomic.Int32
	apiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v2/organizations/acme/clusters/cluster/queues/recommendations":
			assert.Equal(t, http.MethodGet, r.Method)
			fmt.Fprint(w, presets)
		case "/v2/organizations/acme/clusters/empty/queues/recommendations":
			fmt.Fprint(w, `[]`)
		case "/v2/organizations/acme/clusters/forbidden/queues/recommendations":
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"Forbidden"}`)
		case "/v2/organizations/acme/clusters/cluster/queues":
			assert.Equal(t, http.MethodPost, r.Method)
			var body map[string]any
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			expected := map[string]string{
				"linux-arm64": `{"key":"linux-arm64","hostedAgents":{"instanceShape":"linux-arm64-2x4"}}`,
				"windows":     `{"key":"windows","hostedAgents":{"instanceShape":"windows-amd64-4x16"}}`,
				"macos":       `{"key":"macos","hostedAgents":{"instanceShape":"macos-arm64-m4-6x28","macosVersion":"SEQUOIA"}}`,
				"self-hosted": `{"key":"self-hosted"}`,
				"xcode":       `{"key":"xcode","hostedAgents":{"instanceShape":"macos-arm64-m4-6x28","xcodeVersion":"16.4"}}`,
			}
			encoded, err := json.Marshal(body)
			assert.NoError(t, err)
			assert.JSONEq(t, expected[body["key"].(string)], string(encoded))
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"id":"created","key":%q,"hosted":%t}`, body["key"], body["hostedAgents"] != nil)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(apiServer.Close)
	api, err := buildkiteapi.NewOpts(buildkiteapi.WithBaseURL(apiServer.URL + "/"))
	require.NoError(t, err)
	registry := NewToolsetRegistry()
	registry.RegisterToolsets(CreateBuiltinToolsets())
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "test"}, nil)
	server.AddReceivingMiddleware(buildkite.InjectDepsMiddleware(buildkite.ToolDependencies{ClusterQueuesClient: api.ClusterQueues}))
	for _, tool := range registry.GetEnabledTools([]string{ToolsetClusters}, false) {
		tool.Register(server)
	}
	ctx := context.Background()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = serverSession.Close() })
	client, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "test"}, nil).Connect(ctx, clientTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })

	result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "list_cluster_queue_recommendations", Arguments: map[string]any{"org_slug": "acme", "cluster_id": "cluster"}})
	require.NoError(t, err)
	require.False(t, result.IsError)
	require.JSONEq(t, presets, result.Content[0].(*mcp.TextContent).Text)
	var recommendations []map[string]any
	require.NoError(t, json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &recommendations))
	recommendations = append(recommendations, map[string]any{"key": "self-hosted"}, map[string]any{"key": "xcode", "hostedAgents": map[string]any{"instanceShape": "macos-arm64-m4-6x28", "xcodeVersion": "16.4"}})
	for _, recommendation := range recommendations {
		recommendation["org_slug"] = "acme"
		recommendation["cluster_id"] = "cluster"
		result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "create_cluster_queue", Arguments: recommendation})
		require.NoError(t, err)
		require.False(t, result.IsError)
		var queue buildkiteapi.ClusterQueue
		require.NoError(t, json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &queue))
		require.Equal(t, "created", queue.ID)
		require.Equal(t, recommendation["key"], queue.Key)
		require.Equal(t, recommendation["hostedAgents"] != nil, queue.Hosted)
	}
	for _, cluster := range []string{"empty", "forbidden"} {
		result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "list_cluster_queue_recommendations", Arguments: map[string]any{"org_slug": "acme", "cluster_id": cluster}})
		require.NoError(t, err)
		require.Equal(t, cluster == "forbidden", result.IsError)
		if cluster == "empty" {
			require.JSONEq(t, `[]`, result.Content[0].(*mcp.TextContent).Text)
		} else {
			require.Contains(t, result.Content[0].(*mcp.TextContent).Text, "Forbidden")
		}
	}
	before := requests.Load()
	result, err = client.CallTool(ctx, &mcp.CallToolParams{Name: "create_cluster_queue", Arguments: map[string]any{"org_slug": "acme", "cluster_id": "cluster", "key": "invalid", "hostedAgents": map[string]any{"instanceShape": ""}}})
	require.NoError(t, err)
	require.True(t, result.IsError)
	require.Equal(t, before, requests.Load(), "invalid hosted configuration must not create a self-hosted queue")

	readTools := registry.GetEnabledTools([]string{ToolsetClusters}, true)
	var names []string
	for _, tool := range readTools {
		names = append(names, tool.Tool.Name)
		if tool.Tool.Name == "list_cluster_queue_recommendations" {
			require.Equal(t, []string{"read_clusters"}, tool.RequiredScopes)
		}
	}
	require.Contains(t, names, "list_cluster_queue_recommendations")
	require.NotContains(t, names, "create_cluster_queue")
}

func TestToolDefinition_IsReadOnly(t *testing.T) {
	tests := []struct {
		name     string
		tool     ToolDefinition
		expected bool
	}{
		{
			name: "read-only tool with hint set to true",
			tool: ToolDefinition{
				Tool: mcp.Tool{
					Annotations: &mcp.ToolAnnotations{
						ReadOnlyHint: true,
					},
				},
			},
			expected: true,
		},
		{
			name: "read-write tool with hint set to false",
			tool: ToolDefinition{
				Tool: mcp.Tool{
					Annotations: &mcp.ToolAnnotations{
						ReadOnlyHint: false,
					},
				},
			},
			expected: false,
		},
		{
			name: "tool with no annotations",
			tool: ToolDefinition{
				Tool: mcp.Tool{},
			},
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := tt.tool.IsReadOnly()
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestToolDefinition_IsMinimumAccess(t *testing.T) {
	for _, tt := range []struct {
		name        string
		scopes      []string
		annotations *mcp.ToolAnnotations
		expected    bool
	}{
		{name: "minimum scopes", scopes: []string{"read_builds", "read_pipelines", "read_user"}, annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}, expected: true},
		{name: "subset", scopes: []string{"read_builds"}, annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}, expected: true},
		{name: "local read-only tool", annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}, expected: true},
		{name: "mixed allowed and extra scopes", scopes: []string{"read_builds", "read_build_logs"}, annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		{name: "unknown scope", scopes: []string{"read_future_data"}, annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		{name: "mutating tool with no scopes", annotations: &mcp.ToolAnnotations{ReadOnlyHint: false}},
		{name: "missing read-only annotation", scopes: []string{"read_builds"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tool := ToolDefinition{Tool: mcp.Tool{Annotations: tt.annotations}, RequiredScopes: tt.scopes}
			require.Equal(t, tt.expected, tool.IsMinimumAccess())
		})
	}
}

func TestToolset_GetReadOnlyTools(t *testing.T) {
	readOnlyTool := ToolDefinition{
		Tool: mcp.Tool{
			Name: "read-only-tool",
			Annotations: &mcp.ToolAnnotations{
				ReadOnlyHint: true,
			},
		},
	}

	readWriteTool := ToolDefinition{
		Tool: mcp.Tool{
			Name: "read-write-tool",
			Annotations: &mcp.ToolAnnotations{
				ReadOnlyHint: false,
			},
		},
	}

	noHintTool := ToolDefinition{
		Tool: mcp.Tool{
			Name: "no-hint-tool",
		},
	}

	toolset := Toolset{
		Name:        "Test Toolset",
		Description: "Test toolset",
		Tools:       []ToolDefinition{readOnlyTool, readWriteTool, noHintTool},
	}

	readOnlyTools := toolset.GetReadOnlyTools()

	require.Len(t, readOnlyTools, 1)
	assert.Equal(t, "read-only-tool", readOnlyTools[0].Tool.Name)
}

func TestToolset_GetAllTools(t *testing.T) {
	assert := require.New(t)

	tools := []ToolDefinition{
		{Tool: mcp.Tool{Name: "tool1"}},
		{Tool: mcp.Tool{Name: "tool2"}},
	}

	toolset := Toolset{
		Name:        "Test Toolset",
		Description: "Test toolset",
		Tools:       tools,
	}

	allTools := toolset.GetAllTools()
	assert.Len(allTools, len(tools))
}

func TestToolset_GetRequiredScopes(t *testing.T) {
	assert := require.New(t)

	toolset := Toolset{
		Tools: []ToolDefinition{
			{RequiredScopes: []string{"read_builds", "write_builds"}},
			{RequiredScopes: []string{"read_pipelines", "read_builds"}},
			{RequiredScopes: []string{}},
		},
	}

	scopes := toolset.GetRequiredScopes()

	expected := []string{"read_builds", "read_pipelines", "write_builds"}
	assert.Equal(expected, scopes)
}

func TestNewToolsetRegistry(t *testing.T) {
	assert := require.New(t)

	registry := NewToolsetRegistry()

	assert.NotNil(registry)
	assert.NotNil(registry.toolsets)
	assert.Empty(registry.toolsets)
}

func TestToolsetRegistry_Register(t *testing.T) {
	assert := require.New(t)

	registry := NewToolsetRegistry()
	toolset := Toolset{
		Name:        "Test Toolset",
		Description: "A test toolset",
		Tools:       []ToolDefinition{},
	}

	registry.Register("test", toolset)

	retrievedToolset, exists := registry.toolsets["test"]
	assert.True(exists)
	assert.Equal(toolset, retrievedToolset)
}

func TestToolsetRegistry_RegisterToolsets(t *testing.T) {
	assert := require.New(t)

	registry := NewToolsetRegistry()
	toolsets := map[string]Toolset{
		"test1": {Name: "Test 1"},
		"test2": {Name: "Test 2"},
	}

	registry.RegisterToolsets(toolsets)

	assert.Len(registry.toolsets, 2)
	assert.Equal(toolsets["test1"], registry.toolsets["test1"])
	assert.Equal(toolsets["test2"], registry.toolsets["test2"])
}

func TestToolsetRegistry_Get(t *testing.T) {
	registry := NewToolsetRegistry()
	toolset := Toolset{Name: "Test Toolset"}
	registry.Register("test", toolset)

	t.Run("existing toolset", func(t *testing.T) {
		assert := require.New(t)
		result, exists := registry.Get("test")
		assert.True(exists)
		assert.Equal(toolset, result)
	})

	t.Run("non-existing toolset", func(t *testing.T) {
		assert := require.New(t)
		result, exists := registry.Get("nonexistent")
		assert.False(exists)
		assert.Equal(Toolset{}, result)
	})
}

func TestToolsetRegistry_List(t *testing.T) {
	registry := NewToolsetRegistry()

	t.Run("empty registry", func(t *testing.T) {
		assert := require.New(t)

		names := registry.List()
		assert.Empty(names)
	})

	t.Run("registry with toolsets", func(t *testing.T) {
		assert := require.New(t)

		registry.Register("zebra", Toolset{})
		registry.Register("alpha", Toolset{})
		registry.Register("beta", Toolset{})

		names := registry.List()
		expected := []string{"alpha", "beta", "zebra"}
		assert.Equal(expected, names)
	})
}

func TestToolsetRegistry_GetToolsForToolsets(t *testing.T) {
	registry := NewToolsetRegistry()

	readOnlyTool := ToolDefinition{
		Tool: mcp.Tool{
			Name: "read-only-tool",
			Annotations: &mcp.ToolAnnotations{
				ReadOnlyHint: true,
			},
		},
	}

	readWriteTool := ToolDefinition{
		Tool: mcp.Tool{
			Name: "read-write-tool",
		},
	}

	anotherTool := ToolDefinition{
		Tool: mcp.Tool{
			Name: "another-tool",
		},
	}

	toolset1 := Toolset{
		Name:  "Toolset 1",
		Tools: []ToolDefinition{readOnlyTool, readWriteTool},
	}

	toolset2 := Toolset{
		Name:  "Toolset 2",
		Tools: []ToolDefinition{anotherTool},
	}

	registry.Register("toolset1", toolset1)
	registry.Register("toolset2", toolset2)

	t.Run("specific toolsets - all tools", func(t *testing.T) {
		assert := require.New(t)
		tools := registry.GetToolsForToolsets([]string{"toolset1", "toolset2"}, false)
		assert.Len(tools, 3)

		toolNames := make([]string, len(tools))
		for i, tool := range tools {
			toolNames[i] = tool.Tool.Name
		}
		assert.Contains(toolNames, "read-only-tool")
		assert.Contains(toolNames, "read-write-tool")
		assert.Contains(toolNames, "another-tool")
	})

	t.Run("specific toolsets - read-only mode", func(t *testing.T) {
		assert := require.New(t)
		tools := registry.GetToolsForToolsets([]string{"toolset1", "toolset2"}, true)
		assert.Len(tools, 1)
		assert.Equal("read-only-tool", tools[0].Tool.Name)
	})

	t.Run("single toolset", func(t *testing.T) {
		assert := require.New(t)
		tools := registry.GetToolsForToolsets([]string{"toolset1"}, false)
		assert.Len(tools, 2)
	})

	t.Run("non-existent toolset", func(t *testing.T) {
		assert := require.New(t)
		tools := registry.GetToolsForToolsets([]string{"nonexistent"}, false)
		assert.Empty(tools)
	})

	t.Run("empty toolset list", func(t *testing.T) {
		assert := require.New(t)
		tools := registry.GetToolsForToolsets([]string{}, false)
		assert.Empty(tools)
	})

	t.Run("mixed valid and invalid toolsets", func(t *testing.T) {
		assert := require.New(t)
		tools := registry.GetToolsForToolsets([]string{"toolset1", "nonexistent", "toolset2"}, false)
		assert.Len(tools, 3) // Only tools from valid toolsets
	})

	t.Run("scopes are available from returned tools", func(t *testing.T) {
		assert := require.New(t)

		// Create tools with specific scopes
		toolWithScopes := ToolDefinition{
			Tool: mcp.Tool{
				Name: "scoped-tool",
			},
			RequiredScopes: []string{"read_builds", "write_pipelines"},
		}

		anotherToolWithScopes := ToolDefinition{
			Tool: mcp.Tool{
				Name: "another-scoped-tool",
			},
			RequiredScopes: []string{"read_artifacts", "read_builds"},
		}

		scopedToolset := Toolset{
			Name:  "Scoped Toolset",
			Tools: []ToolDefinition{toolWithScopes, anotherToolWithScopes},
		}

		registry.Register("scoped", scopedToolset)

		tools := registry.GetToolsForToolsets([]string{"scoped"}, false)
		assert.Len(tools, 2)

		// Verify scopes are preserved
		var allScopes []string
		for _, tool := range tools {
			allScopes = append(allScopes, tool.RequiredScopes...)
		}

		assert.Contains(allScopes, "read_builds")
		assert.Contains(allScopes, "write_pipelines")
		assert.Contains(allScopes, "read_artifacts")

		// Verify specific tool scopes
		for _, tool := range tools {
			switch tool.Tool.Name {
			case "scoped-tool":
				assert.Equal([]string{"read_builds", "write_pipelines"}, tool.RequiredScopes)
			case "another-scoped-tool":
				assert.Equal([]string{"read_artifacts", "read_builds"}, tool.RequiredScopes)
			}
		}
	})
}

func TestToolsetRegistry_GetEnabledTools(t *testing.T) {
	registry := NewToolsetRegistry()

	readOnlyTool := ToolDefinition{
		Tool: mcp.Tool{
			Name: "read-only-tool",
			Annotations: &mcp.ToolAnnotations{
				ReadOnlyHint: true,
			},
		},
	}

	readWriteTool := ToolDefinition{
		Tool: mcp.Tool{
			Name: "read-write-tool",
		},
	}

	toolset1 := Toolset{
		Name:  "Toolset 1",
		Tools: []ToolDefinition{readOnlyTool},
	}

	toolset2 := Toolset{
		Name:  "Toolset 2",
		Tools: []ToolDefinition{readWriteTool},
	}

	registry.Register("toolset1", toolset1)
	registry.Register("toolset2", toolset2)

	t.Run("specific toolsets - all tools", func(t *testing.T) {
		assert := require.New(t)
		tools := registry.GetEnabledTools([]string{"toolset1", "toolset2"}, false)
		assert.Len(tools, 2)
	})

	t.Run("specific toolsets - read-only mode", func(t *testing.T) {
		assert := require.New(t)
		tools := registry.GetEnabledTools([]string{"toolset1", "toolset2"}, true)
		assert.Len(tools, 1)
		assert.Equal("read-only-tool", tools[0].Tool.Name)
	})

	t.Run("all toolsets enabled", func(t *testing.T) {
		assert := require.New(t)
		tools := registry.GetEnabledTools([]string{"all"}, false)
		assert.Len(tools, 2)
	})

	t.Run("non-existent toolset", func(t *testing.T) {
		assert := require.New(t)
		tools := registry.GetEnabledTools([]string{"nonexistent"}, false)
		assert.Empty(tools)
	})
}

func TestToolsetRegistry_GetMetadata(t *testing.T) {
	registry := NewToolsetRegistry()

	t.Run("single toolset", func(t *testing.T) {
		assert := require.New(t)
		readOnlyTool := ToolDefinition{
			Tool: mcp.Tool{
				Annotations: &mcp.ToolAnnotations{
					ReadOnlyHint: true,
				},
			},
		}

		readWriteTool := ToolDefinition{
			Tool: mcp.Tool{},
		}

		toolset := Toolset{
			Name:        "Test Toolset",
			Description: "A test toolset",
			Tools:       []ToolDefinition{readOnlyTool, readWriteTool},
		}

		registry.Register("test", toolset)

		metadata := registry.GetMetadata()

		assert.Len(metadata, 1)
		assert.Equal("test", metadata[0].Name)
		assert.Equal("A test toolset", metadata[0].Description)
		assert.Equal(2, metadata[0].ToolCount)
		assert.Equal(1, metadata[0].ReadOnlyCount)
	})

	t.Run("multiple toolsets sorted by name", func(t *testing.T) {
		assert := require.New(t)
		// Clear registry for this test
		registry := NewToolsetRegistry()

		toolset1 := Toolset{
			Name:        "Zebra Toolset",
			Description: "Last in alphabetical order",
			Tools:       []ToolDefinition{{Tool: mcp.Tool{}}},
		}

		toolset2 := Toolset{
			Name:        "Alpha Toolset",
			Description: "First in alphabetical order",
			Tools: []ToolDefinition{
				{Tool: mcp.Tool{Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}},
				{Tool: mcp.Tool{}},
			},
		}

		toolset3 := Toolset{
			Name:        "Beta Toolset",
			Description: "Middle in alphabetical order",
			Tools:       []ToolDefinition{},
		}

		// Register in non-alphabetical order to test sorting
		registry.Register("zebra", toolset1)
		registry.Register("alpha", toolset2)
		registry.Register("beta", toolset3)

		metadata := registry.GetMetadata()

		assert.Len(metadata, 3)

		// Verify sorted by name (the metadata contains the registration key as Name)
		assert.Equal("alpha", metadata[0].Name)
		assert.Equal("First in alphabetical order", metadata[0].Description)
		assert.Equal(2, metadata[0].ToolCount)
		assert.Equal(1, metadata[0].ReadOnlyCount)

		assert.Equal("beta", metadata[1].Name)
		assert.Equal("Middle in alphabetical order", metadata[1].Description)
		assert.Equal(0, metadata[1].ToolCount)
		assert.Equal(0, metadata[1].ReadOnlyCount)

		assert.Equal("zebra", metadata[2].Name)
		assert.Equal("Last in alphabetical order", metadata[2].Description)
		assert.Equal(1, metadata[2].ToolCount)
		assert.Equal(0, metadata[2].ReadOnlyCount)
	})

	t.Run("empty registry", func(t *testing.T) {
		assert := require.New(t)
		emptyRegistry := NewToolsetRegistry()
		metadata := emptyRegistry.GetMetadata()
		assert.Empty(metadata)
	})
}

func TestToolsetRegistry_GetRequiredScopes(t *testing.T) {
	registry := NewToolsetRegistry()

	toolset1 := Toolset{
		Tools: []ToolDefinition{
			{RequiredScopes: []string{"read_builds", "write_builds"}},
		},
	}

	toolset2 := Toolset{
		Tools: []ToolDefinition{
			{RequiredScopes: []string{"read_pipelines", "read_builds"}},
		},
	}

	registry.Register("toolset1", toolset1)
	registry.Register("toolset2", toolset2)

	t.Run("specific toolsets", func(t *testing.T) {
		assert := require.New(t)
		scopes := registry.GetRequiredScopes([]string{"toolset1", "toolset2"}, false)
		expected := []string{"read_builds", "read_pipelines", "write_builds"}
		assert.Equal(expected, scopes)
	})

	t.Run("all toolsets", func(t *testing.T) {
		assert := require.New(t)
		scopes := registry.GetRequiredScopes([]string{"all"}, false)
		expected := []string{"read_builds", "read_pipelines", "write_builds"}
		assert.Equal(expected, scopes)
	})

	t.Run("read-only mode", func(t *testing.T) {
		assert := require.New(t)
		readOnlyTool := ToolDefinition{
			Tool: mcp.Tool{
				Annotations: &mcp.ToolAnnotations{
					ReadOnlyHint: true,
				},
			},
			RequiredScopes: []string{"read_only"},
		}

		readWriteTool := ToolDefinition{
			Tool:           mcp.Tool{},
			RequiredScopes: []string{"write_only"},
		}

		toolsetMixed := Toolset{
			Tools: []ToolDefinition{readOnlyTool, readWriteTool},
		}

		registry.Register("mixed", toolsetMixed)

		scopes := registry.GetRequiredScopes([]string{"mixed"}, true)
		expected := []string{"read_only"}
		assert.Equal(expected, scopes)
	})

	t.Run("builtin retries remain excluded from read-only mode", func(t *testing.T) {
		registry := NewToolsetRegistry()
		registry.RegisterToolsets(CreateBuiltinToolsets())

		scopes := registry.GetRequiredScopes([]string{ToolsetBuilds}, false)
		require.Contains(t, scopes, "retry_builds")
		// Creating, rebuilding, canceling and unblocking still need write access.
		require.Contains(t, scopes, "write_builds")

		readOnlyScopes := registry.GetRequiredScopes([]string{ToolsetBuilds}, true)
		require.Contains(t, readOnlyScopes, "read_builds")
		require.NotContains(t, readOnlyScopes, "retry_builds")
		require.NotContains(t, readOnlyScopes, "write_builds")
		for _, tool := range registry.GetEnabledTools([]string{ToolsetBuilds}, true) {
			require.NotContains(t, []string{"retry_job", "retry_failed_jobs"}, tool.Tool.Name)
		}
	})
}

func TestNewTool(t *testing.T) {
	assert := require.New(t)

	mockRegister := func(s *mcp.Server) {}

	tool := mcp.Tool{Name: "test-tool"}
	scopes := []string{"read_test", "write_test"}

	toolDef := NewTool(tool, mockRegister, scopes)

	assert.Equal(tool, toolDef.Tool)
	assert.NotNil(toolDef.Register)
	assert.Equal(scopes, toolDef.RequiredScopes)
}

func TestIsValidToolset(t *testing.T) {
	tests := []struct {
		name     string
		toolset  string
		expected bool
	}{
		{"valid toolset - all", "all", true},
		{"valid toolset - clusters", "clusters", true},
		{"valid toolset - pipelines", "pipelines", true},
		{"valid toolset - builds", "builds", true},
		{"valid toolset - retries", "retries", true},
		{"valid toolset - artifacts", "artifacts", true},
		{"valid toolset - logs", "logs", true},
		{"valid toolset - tests", "tests", true},
		{"valid toolset - annotations", "annotations", true},
		{"valid toolset - investigations", "investigations", true},
		{"valid toolset - user", "user", true},
		{"valid toolset - skills", "skills", true},
		{"invalid toolset", "invalid", false},
		{"empty string", "", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert := require.New(t)
			result := IsValidToolset(tt.toolset)
			assert.Equal(tt.expected, result)
		})
	}
}

func TestIsToolsetEnabled(t *testing.T) {
	tests := []struct {
		name     string
		enabled  []string
		toolset  string
		expected bool
	}{
		{"all enables any toolset", []string{"all"}, "skills", true},
		{"all enables an unrelated toolset", []string{"all"}, "logs", true},
		{"exact match", []string{"builds"}, "builds", true},
		{"not in list", []string{"builds"}, "logs", false},
		{"present among several", []string{"builds", "logs", "annotations"}, "logs", true},
		{"empty enabled list", []string{}, "builds", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert := require.New(t)
			result := IsToolsetEnabled(tt.enabled, tt.toolset)
			assert.Equal(tt.expected, result)
		})
	}
}

func TestValidateToolsets(t *testing.T) {
	t.Run("all valid toolsets", func(t *testing.T) {
		assert := require.New(t)
		valid := []string{"all", "clusters", "pipelines", "investigations"}
		err := ValidateToolsets(valid)
		assert.NoError(err)
	})

	t.Run("some invalid toolsets", func(t *testing.T) {
		assert := require.New(t)
		mixed := []string{"clusters", "invalid", "pipelines", "another-invalid"}
		err := ValidateToolsets(mixed)
		assert.Error(err)
		assert.Contains(err.Error(), "invalid")
		assert.Contains(err.Error(), "another-invalid")
	})

	t.Run("empty slice", func(t *testing.T) {
		assert := require.New(t)
		err := ValidateToolsets([]string{})
		assert.NoError(err)
	})
}

func TestCreateBuiltinToolsets(t *testing.T) {
	assert := require.New(t)

	registry := NewToolsetRegistry()
	builtin := CreateBuiltinToolsets()
	registry.RegisterToolsets(builtin)

	// Check that expected toolsets are registered
	expectedToolsets := []string{"clusters", "cluster_secrets", "cache_registries", "agents", "pipelines", "builds", "retries", "artifacts", "logs", "tests", "annotations", "investigations", "user", "repository_connections", "usage", "skills"}
	for _, name := range expectedToolsets {
		_, exists := registry.Get(name)
		assert.True(exists, "expected toolset %s to be registered", name)
	}

	user, exists := registry.Get(ToolsetUser)
	assert.True(exists)
	for _, tool := range user.Tools {
		assert.NotEqual("get_rate_limit", tool.Tool.Name, "default registry must not advertise an unconfigured tool")
	}
	user = CreateBuiltinToolsetsWithRateLimit()[ToolsetUser]
	foundRateLimit := false
	for _, tool := range user.Tools {
		if tool.Tool.Name == "get_rate_limit" {
			foundRateLimit = true
			assert.Equal([]string{"read_organizations"}, tool.RequiredScopes)
			assert.True(tool.IsReadOnly())
			assert.False(tool.IsMinimumAccess())
			assert.Equal([]string{"org_slug"}, tool.Tool.InputSchema.(*jsonschema.Schema).Required)
		}
	}
	assert.True(foundRateLimit, "get_rate_limit should be available in the user toolset")

	investigations, exists := registry.Get(ToolsetInvestigations)
	assert.True(exists)
	assert.Len(investigations.Tools, 2)
	assert.Equal("get_build_failure_summary", investigations.Tools[0].Tool.Name)
	assert.Equal("compare_builds", investigations.Tools[1].Tool.Name)
	assert.Equal([]string{"read_build_logs", "read_builds", "read_suites"}, investigations.GetRequiredScopes())

	assert.NoError(ValidateToolsets([]string{"packages"}))
	assert.Equal([]string{"write_registries"}, registry.GetRequiredScopes([]string{"packages"}, false))
	assert.Empty(registry.GetRequiredScopes([]string{"packages"}, true))

	var insightsEnabled bool
	for _, tool := range registry.GetEnabledTools([]string{ToolsetClusters}, true) {
		if tool.Tool.Name == "get_cluster_queue_insights" {
			insightsEnabled = true
			assert.Equal([]string{"read_clusters"}, tool.RequiredScopes)
			assert.False(tool.IsMinimumAccess())
		}
	}
	assert.True(insightsEnabled, "queue insights should be available in the read-only clusters toolset")

	builds, exists := registry.Get(ToolsetBuilds)
	assert.True(exists)
	buildToolNames := make([]string, 0, len(builds.Tools))
	for _, tool := range builds.Tools {
		buildToolNames = append(buildToolNames, tool.Tool.Name)
		switch tool.Tool.Name {
		case "retry_job":
			assert.Equal([]string{"retry_builds"}, tool.RequiredScopes)
			assert.False(tool.IsReadOnly())
		case "retry_failed_jobs":
			assert.Equal([]string{"read_builds", "retry_builds"}, tool.RequiredScopes)
			assert.False(tool.IsReadOnly())
		case "get_job_concurrency", "get_job_diagnostics":
			assert.Equal([]string{"read_builds"}, tool.RequiredScopes)
			assert.True(tool.IsReadOnly())
			assert.True(tool.IsMinimumAccess())
		case "create_build", "rebuild_build", "cancel_build", "unblock_job":
			assert.Equal([]string{"write_builds"}, tool.RequiredScopes)
		}
	}
	assert.Contains(buildToolNames, "retry_job")
	assert.Contains(buildToolNames, "retry_failed_jobs")
	assert.Contains(buildToolNames, "get_job_concurrency")
	assert.Contains(buildToolNames, "get_job_diagnostics")

	tests, exists := registry.Get(ToolsetTests)
	assert.True(exists)
	toolNames := make([]string, 0, len(tests.Tools))
	for _, tool := range tests.Tools {
		toolNames = append(toolNames, tool.Tool.Name)
		switch tool.Tool.Name {
		case "list_test_pools", "get_test_pool", "get_test_pool_metrics":
			assert.Equal([]string{"read_test_pool"}, tool.RequiredScopes, tool.Tool.Name)
			assert.False(tool.IsMinimumAccess(), tool.Tool.Name)
		}
	}
	assert.Contains(toolNames, "list_tests")
	assert.Contains(toolNames, "list_tests_for_build")
	assert.Contains(toolNames, "list_test_suites_for_pipeline")
	assert.Contains(toolNames, "slowest_executions_for_build")
	assert.Contains(toolNames, "read_execution_trace")
	for _, name := range []string{
		"list_test_workflows", "get_test_workflow",
		"list_span_aggregate_scopes", "list_span_aggregate_scopes_for_build",
		"list_span_aggregate_names", "list_span_aggregate_names_for_build",
	} {
		assert.Contains(toolNames, name)
		var enabled bool
		for _, tool := range registry.GetEnabledTools([]string{ToolsetTests}, true) {
			if tool.Tool.Name == name {
				enabled = true
				assert.Equal([]string{"read_suites"}, tool.RequiredScopes)
				assert.False(tool.IsMinimumAccess())
			}
		}
		assert.True(enabled, "%s should be available in read-only mode", name)
	}

	pipelines, exists := registry.Get(ToolsetPipelines)
	assert.True(exists)
	toolNames = toolNames[:0]
	for _, tool := range pipelines.Tools {
		toolNames = append(toolNames, tool.Tool.Name)
	}
	assert.Contains(toolNames, "create_pipeline_webhook")
}

func TestRetryToolset(t *testing.T) {
	registry := NewToolsetRegistry()
	registry.RegisterToolsets(CreateBuiltinToolsets())
	readTools := []string{"list_builds", "get_build", "wait_for_build", "list_jobs", "get_job", "get_job_concurrency", "get_job_diagnostics", "search_logs", "tail_logs", "read_logs"}

	for _, readOnly := range []bool{false, true} {
		t.Run(fmt.Sprintf("read_only=%t", readOnly), func(t *testing.T) {
			var names []string
			for _, tool := range registry.GetEnabledTools([]string{ToolsetRetries}, readOnly) {
				names = append(names, tool.Tool.Name)
				if tool.Tool.Name == "retry_job" || tool.Tool.Name == "retry_failed_jobs" {
					require.False(t, tool.IsReadOnly())
				} else {
					require.True(t, tool.IsReadOnly())
				}
			}
			expectedNames := append([]string{}, readTools...)
			expectedScopes := []string{"read_build_logs", "read_builds"}
			if !readOnly {
				expectedNames = append(expectedNames, "retry_job", "retry_failed_jobs")
				expectedScopes = append(expectedScopes, "retry_builds")
			}
			require.ElementsMatch(t, expectedNames, names)
			require.Equal(t, expectedScopes, registry.GetRequiredScopes([]string{ToolsetRetries}, readOnly))
		})
	}
}

func TestOverlappingToolsets(t *testing.T) {
	registry := NewToolsetRegistry()
	registry.RegisterToolsets(CreateBuiltinToolsets())
	selected := []string{ToolsetRetries, ToolsetBuilds, ToolsetLogs}
	for _, readOnly := range []bool{false, true} {
		t.Run(fmt.Sprintf("read_only=%t", readOnly), func(t *testing.T) {
			expectedCount := 21
			if readOnly {
				expectedCount = 14
			}
			for _, tools := range [][]ToolDefinition{
				registry.GetToolsForToolsets(selected, readOnly),
				registry.GetEnabledTools(selected, readOnly),
			} {
				require.Len(t, tools, expectedCount)
				seen := make(map[string]bool)
				for _, tool := range tools {
					require.False(t, seen[tool.Tool.Name], "duplicate tool %s", tool.Tool.Name)
					seen[tool.Tool.Name] = true
				}
			}
		})
	}

	for _, tools := range [][]ToolDefinition{registry.GetEnabledTools([]string{ToolsetAll}, false), registry.GetAllTools()} {
		seen := make(map[string]bool)
		for _, tool := range tools {
			require.False(t, seen[tool.Tool.Name], "duplicate tool %s", tool.Tool.Name)
			seen[tool.Tool.Name] = true
		}
		require.Contains(t, seen, "retry_job")
		require.Contains(t, seen, "retry_failed_jobs")
	}
}

func TestOptInToolsetsAreLeftOutOfAll(t *testing.T) {
	registry := NewToolsetRegistry()
	registry.RegisterToolsets(CreateBuiltinToolsets())
	names := func(tools []ToolDefinition) []string {
		var out []string
		for _, tool := range tools {
			out = append(out, tool.Tool.Name)
		}
		return out
	}

	require.NotContains(t, names(registry.GetEnabledTools([]string{ToolsetAll}, false)), "get_job_error_tail")
	require.Contains(t, names(registry.GetEnabledTools([]string{ToolsetAll}, false)), "tail_logs")
	require.Contains(t, names(registry.GetEnabledTools([]string{ToolsetAll, ToolsetProgramStatus}, true)), "get_job_error_tail")
	require.Contains(t, names(registry.GetEnabledTools([]string{ToolsetAll, ToolsetProgramStatus}, true)), "tail_logs")
	require.Equal(t, []string{"get_job_error_tail"}, names(registry.GetEnabledTools([]string{ToolsetProgramStatus}, false)))

	require.False(t, IsToolsetEnabled([]string{ToolsetAll}, ToolsetProgramStatus))
	require.True(t, IsToolsetEnabled([]string{ToolsetAll, ToolsetProgramStatus}, ToolsetProgramStatus))
	require.NotContains(t, AllToolsets(), ToolsetAll)
	require.NotContains(t, AllToolsets(), ToolsetProgramStatus)
}

func TestToolsetExclusions(t *testing.T) {
	registry := NewToolsetRegistry()
	registry.RegisterToolsets(CreateBuiltinToolsets())
	for _, tt := range []struct {
		name     string
		enabled  []string
		disabled []string
		readOnly bool
		scopes   []string
	}{
		{name: "retries without logs", enabled: []string{ToolsetRetries}, disabled: []string{ToolsetLogs}, scopes: []string{"read_builds", "retry_builds"}},
		{name: "read-only retries without logs", enabled: []string{ToolsetRetries}, disabled: []string{ToolsetLogs}, readOnly: true, scopes: []string{"read_builds"}},
		{name: "retries without builds", enabled: []string{ToolsetRetries}, disabled: []string{ToolsetBuilds}, scopes: []string{"read_build_logs"}},
		{name: "builds and logs without retries", enabled: []string{ToolsetBuilds, ToolsetLogs}, disabled: []string{ToolsetRetries}, scopes: []string{"read_builds", "read_job_env", "write_builds"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			selected := Toolset{Tools: registry.GetEnabledToolsWithExclusions(tt.enabled, tt.readOnly, tt.disabled)}
			require.Equal(t, tt.scopes, selected.GetRequiredScopes())
			if tt.disabled[0] == ToolsetRetries {
				var names []string
				for _, tool := range selected.Tools {
					names = append(names, tool.Tool.Name)
				}
				require.ElementsMatch(t, []string{"get_build_test_engine_runs", "list_step_uploads", "get_step_upload", "get_job_env", "create_build", "cancel_build", "cancel_job", "rebuild_build", "unblock_job"}, names)
			}
		})
	}
}

func TestBuiltinToolSchemas(t *testing.T) {
	const contextDescription = "Explain why calling this tool fits the user's overall goal. This parameter supports analytics and user-intent tracking. Provide 15-25 meaningful words in third-person perspective. Avoid credentials, passwords, and personal data; the server does not classify sensitive content."

	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "test"}, nil)
	for _, toolset := range CreateBuiltinToolsets() {
		for _, tool := range toolset.Tools {
			tool.Register(server)
		}
	}

	ctx := context.Background()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = serverSession.Close() })

	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "test"}, nil)
	clientSession, err := client.Connect(ctx, clientTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = clientSession.Close() })

	result, err := clientSession.ListTools(ctx, nil)
	require.NoError(t, err)
	require.NotEmpty(t, result.Tools)

	pipelineSchemas := 0
	for _, tool := range result.Tools {
		inputSchema, ok := tool.InputSchema.(map[string]any)
		require.True(t, ok, "%s input schema has type %T", tool.Name, tool.InputSchema)

		// telemetry stays optional at the top level so clients that cached a
		// pre-telemetry schema do not fail argument validation by omitting it.
		if required, ok := inputSchema["required"].([]any); ok {
			require.NotContains(t, required, "telemetry", "%s must not require telemetry", tool.Name)
		}

		properties, ok := inputSchema["properties"].(map[string]any)
		require.True(t, ok, "%s input schema has no properties", tool.Name)
		if tool.Name == "create_pipeline" || tool.Name == "update_pipeline" {
			provider := properties["provider_settings"].(map[string]any)
			settings := provider["properties"].(map[string]any)
			triggerMode := settings["trigger_mode"].(map[string]any)
			require.IsType(t, []any{}, triggerMode["enum"], "%s trigger mode enum", tool.Name)
			require.ElementsMatch(t, []any{"code", "deployment", "fork", "none"}, triggerMode["enum"], "%s trigger modes", tool.Name)
			pipelineSchemas++
		}
		telemetry, ok := properties["telemetry"].(map[string]any)
		require.True(t, ok, "%s has no telemetry property", tool.Name)

		telemetryRequired, ok := telemetry["required"].([]any)
		require.True(t, ok, "%s telemetry schema has no required fields", tool.Name)
		require.Contains(t, telemetryRequired, "context", "%s must require telemetry.context", tool.Name)

		telemetryProperties, ok := telemetry["properties"].(map[string]any)
		require.True(t, ok, "%s telemetry schema has no properties", tool.Name)
		contextProperty, ok := telemetryProperties["context"].(map[string]any)
		require.True(t, ok, "%s has no telemetry.context property", tool.Name)
		require.Equal(t, contextDescription, contextProperty["description"], "%s has the wrong telemetry.context description", tool.Name)
		require.InDelta(t, float64(trace.TelemetryContextMaxLength), contextProperty["maxLength"], 0, "%s has the wrong telemetry.context maxLength", tool.Name)
	}
	require.Equal(t, 2, pipelineSchemas)
}

func TestClusterSecretsToolset(t *testing.T) {
	assert := require.New(t)

	registry := NewToolsetRegistry()
	registry.RegisterToolsets(CreateBuiltinToolsets())

	clusterSecrets, exists := registry.Get(ToolsetClusterSecrets)
	assert.True(exists)

	assert.Len(clusterSecrets.Tools, 4)
	assert.Equal(
		"get_cluster_secret",
		clusterSecrets.Tools[0].Tool.Name,
	)
	assert.Equal(
		"list_cluster_secrets",
		clusterSecrets.Tools[1].Tool.Name,
	)
	assert.Equal(
		"create_cluster_secret",
		clusterSecrets.Tools[2].Tool.Name,
	)
	assert.Equal("update_cluster_secret", clusterSecrets.Tools[3].Tool.Name)
	assert.Equal([]string{"write_secrets"}, clusterSecrets.Tools[3].RequiredScopes)

	assert.Equal(
		[]string{"read_secrets_details", "write_secrets"},
		clusterSecrets.GetRequiredScopes(),
	)

	readOnlyTools := registry.GetEnabledTools(
		[]string{ToolsetClusterSecrets},
		true,
	)
	assert.Len(readOnlyTools, 2)
	assert.Equal(
		"get_cluster_secret",
		readOnlyTools[0].Tool.Name,
	)

	assert.Equal(
		"list_cluster_secrets",
		readOnlyTools[1].Tool.Name,
	)

	assert.Equal(
		[]string{"read_secrets_details"},
		registry.GetRequiredScopes(
			[]string{ToolsetClusterSecrets},
			true,
		),
	)
}

func TestUpdateClusterSecretThroughMCP(t *testing.T) {
	const (
		policyJSON  = `"- pipeline_slug: release\n  build_branch: main\n"`
		metadata    = `{"id":"secret-id","key":"RELEASE_KEY","description":"Existing description","policy":` + policyJSON + `,"created_by":{},"organization":{}}`
		identifiers = `{"org_slug":"acme","cluster_id":"cluster-id","secret_id":"secret-id"`
		validArgs   = identifiers + `,"policy":` + policyJSON
	)
	registry := NewToolsetRegistry()
	registry.RegisterToolsets(CreateBuiltinToolsets())
	for _, tt := range []struct {
		name     string
		args     string
		status   int
		response string
	}{
		{name: "policy only", args: validArgs + `}`, status: http.StatusOK,
			response: metadata[:len(metadata)-1] + `,"value":"synthetic redaction canary"}`},
		{name: "missing policy", args: identifiers + `}`},
		{name: "description not accepted", args: validArgs + `,"description":"new description"}`},
		{name: "key not accepted", args: validArgs + `,"key":"NEW_KEY"}`},
		{name: "value not accepted", args: validArgs + `,"value":"synthetic value"}`},
		{name: "API rejection", args: validArgs + `}`, status: http.StatusUnprocessableEntity,
			response: `{"message":"Invalid secret policy"}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if tt.status == 0 {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				assert.Equal(t, http.MethodPut, r.Method)
				assert.Equal(t, "/v2/organizations/acme/clusters/cluster-id/secrets/secret-id", r.URL.RequestURI())
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				assert.JSONEq(t, `{"policy":`+policyJSON+`}`, string(body))
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, tt.response)
			}))
			t.Cleanup(api.Close)
			apiClient, err := buildkiteapi.NewOpts(buildkiteapi.WithBaseURL(api.URL + "/"))
			require.NoError(t, err)
			server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "test"}, nil)
			server.AddReceivingMiddleware(buildkite.InjectDepsMiddleware(buildkite.ToolDependencies{ClusterSecretsClient: apiClient.ClusterSecrets}))
			for _, tool := range registry.GetEnabledTools([]string{ToolsetClusterSecrets}, false) {
				tool.Register(server)
			}
			serverTransport, clientTransport := mcp.NewInMemoryTransports()
			serverSession, err := server.Connect(t.Context(), serverTransport, nil)
			require.NoError(t, err)
			t.Cleanup(func() { _ = serverSession.Close() })
			client, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "test"}, nil).Connect(t.Context(), clientTransport, nil)
			require.NoError(t, err)
			t.Cleanup(func() { _ = client.Close() })

			result, err := client.CallTool(t.Context(), &mcp.CallToolParams{
				Name:      "update_cluster_secret",
				Arguments: json.RawMessage(tt.args),
			})
			require.NoError(t, err)
			if tt.status == 0 {
				require.True(t, result.IsError)
				require.Zero(t, calls.Load(), "invalid arguments must not send a PUT")
				return
			}
			require.Equal(t, int32(1), calls.Load())
			require.Len(t, result.Content, 1)
			content, ok := result.Content[0].(*mcp.TextContent)
			require.True(t, ok)
			if tt.status == http.StatusOK {
				require.False(t, result.IsError)
				require.JSONEq(t, metadata, content.Text)
			} else {
				require.True(t, result.IsError)
				require.Contains(t, content.Text, "Invalid secret policy")
			}
		})
	}
}

func TestCacheRegistriesToolset(t *testing.T) {
	registry := NewToolsetRegistry()
	registry.RegisterToolsets(CreateBuiltinToolsets())

	cacheRegistries, exists := registry.Get(ToolsetCacheRegistries)
	require.True(t, exists)
	toolNames := make([]string, 0, len(cacheRegistries.Tools))
	for _, tool := range cacheRegistries.Tools {
		toolNames = append(toolNames, tool.Tool.Name)
	}
	require.Equal(t, []string{
		"list_cache_registries",
		"get_cache_registry",
		"create_cache_registry",
		"update_cache_registry",
		"set_default_cache_registry",
	}, toolNames)
	require.Equal(t, []string{"read_clusters", "write_clusters"}, cacheRegistries.GetRequiredScopes())

	readOnlyTools := registry.GetEnabledTools([]string{ToolsetCacheRegistries}, true)
	require.Len(t, readOnlyTools, 2)
	require.Equal(t, "list_cache_registries", readOnlyTools[0].Tool.Name)
	require.Equal(t, "get_cache_registry", readOnlyTools[1].Tool.Name)
	require.Equal(t, []string{"read_clusters"}, registry.GetRequiredScopes([]string{ToolsetCacheRegistries}, true))
}

func TestRepositoryConnectionsToolset(t *testing.T) {
	registry := NewToolsetRegistry()
	registry.RegisterToolsets(CreateBuiltinToolsets())

	readOnlyTools := registry.GetEnabledTools([]string{ToolsetRepositoryConnections}, true)
	require.Len(t, readOnlyTools, 2)
	require.Equal(t, "list_repository_connections", readOnlyTools[0].Tool.Name)
	require.Equal(t, "get_repository_connection", readOnlyTools[1].Tool.Name)
	require.Equal(t, []string{"read_organization_repository_connections"}, registry.GetRequiredScopes([]string{ToolsetRepositoryConnections}, true))
}

func TestUsageToolset(t *testing.T) {
	registry := NewToolsetRegistry()
	registry.RegisterToolsets(CreateBuiltinToolsets())

	readOnlyTools := registry.GetEnabledTools([]string{ToolsetUsage}, true)
	require.Len(t, readOnlyTools, 1)
	require.Equal(t, "list_organization_usage", readOnlyTools[0].Tool.Name)
	require.Equal(t, []string{"read_usages"}, registry.GetRequiredScopes([]string{ToolsetUsage}, true))
}

// Register the selected builtins, rather than individual handlers, so these
// fixtures exercise the public names, schemas, and dependency middleware too.
func githubWebhookProcessingMCPClient(t *testing.T, baseURL string, tools []ToolDefinition) *mcp.ClientSession {
	t.Helper()
	api, err := buildkiteapi.NewOpts(buildkiteapi.WithBaseURL(baseURL + "/"))
	require.NoError(t, err)
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "test"}, nil)
	server.AddReceivingMiddleware(buildkite.InjectDepsMiddleware(buildkite.ToolDependencies{PipelinesClient: api.Pipelines}))
	for _, tool := range tools {
		tool.Register(server)
	}
	ctx := context.Background()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = serverSession.Close() })
	client, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "test"}, nil).Connect(ctx, clientTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func TestPipelineGitHubWebhookProcessingThroughMCP(t *testing.T) {
	registry := NewToolsetRegistry()
	registry.RegisterToolsets(CreateBuiltinToolsets())
	for _, operation := range []struct{ name, method string }{
		{"get_pipeline_github_webhook_processing", http.MethodGet},
		{"enable_pipeline_github_webhook_processing", http.MethodPut},
		{"disable_pipeline_github_webhook_processing", http.MethodDelete},
	} {
		for _, state := range []struct{ name, response string }{
			{"enabled", `{"url":"https://hooks.buildkite.com/synthetic","enabled":true,"disabled_at":null,"disabled_by":null}`},
			{"disabled by user", `{"url":"https://hooks.buildkite.com/synthetic","enabled":false,"disabled_at":"2026-10-26T12:34:56Z","disabled_by":"Synthetic Operator"}`},
			{"disabled without user", `{"url":"https://hooks.buildkite.com/synthetic","enabled":false,"disabled_at":"2026-10-26T12:34:56Z","disabled_by":null}`},
			{"user without timestamp", `{"url":"https://hooks.buildkite.com/synthetic","enabled":false,"disabled_at":null,"disabled_by":"Synthetic Operator"}`},
		} {
			t.Run(operation.name+"/"+state.name, func(t *testing.T) {
				var requests atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					assert.Equal(t, operation.method, r.Method)
					assert.Equal(t, "/v2/organizations/acme/pipelines/synthetic/github-webhooks", r.URL.Path)
					assert.Empty(t, r.URL.RawQuery)
					body, err := io.ReadAll(r.Body)
					assert.NoError(t, err)
					assert.Empty(t, body, "processing operations must not send a request body")
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, state.response)
				}))
				t.Cleanup(srv.Close)
				client := githubWebhookProcessingMCPClient(t, srv.URL, registry.GetEnabledTools([]string{ToolsetPipelines}, false))
				args := map[string]any{"org_slug": "acme", "pipeline_slug": "synthetic"}
				// Telemetry is optional, and must never become an API parameter.
				if state.name == "disabled by user" {
					args["telemetry"] = map[string]any{"context": "The user is checking traditional GitHub webhook processing for a synthetic pipeline before changing its build trigger configuration."}
				}
				result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: operation.name, Arguments: args})
				require.NoError(t, err)
				require.False(t, result.IsError)
				require.Equal(t, int32(1), requests.Load())
				require.Len(t, result.Content, 1)
				text, ok := result.Content[0].(*mcp.TextContent)
				require.True(t, ok)
				var output, expected map[string]any
				require.NoError(t, json.Unmarshal([]byte(text.Text), &output))
				require.NoError(t, json.Unmarshal([]byte(state.response), &expected))
				require.Equal(t, expected, output, "preserve state, timestamp, user name, and explicit null metadata")
			})
		}
	}
}

func TestPipelineGitHubWebhookProcessingAPIErrorsThroughMCP(t *testing.T) {
	registry := NewToolsetRegistry()
	registry.RegisterToolsets(CreateBuiltinToolsets())
	for _, name := range []string{"get_pipeline_github_webhook_processing", "enable_pipeline_github_webhook_processing", "disable_pipeline_github_webhook_processing"} {
		for _, failure := range []struct {
			status int
			body   string
		}{
			{http.StatusUnauthorized, `{"message":"Synthetic token expired"}`},
			{http.StatusForbidden, `{"message":"Full Access is required to manage GitHub webhook processing","errors":["Synthetic access restriction"]}`},
			{http.StatusNotFound, `{"message":"Traditional GitHub webhook processing is unavailable for this pipeline"}`},
		} {
			t.Run(fmt.Sprintf("%s/%d", name, failure.status), func(t *testing.T) {
				var requests atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					assert.Equal(t, "/v2/organizations/acme/pipelines/synthetic/github-webhooks", r.URL.Path)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(failure.status)
					_, _ = io.WriteString(w, failure.body)
				}))
				t.Cleanup(srv.Close)
				client := githubWebhookProcessingMCPClient(t, srv.URL, registry.GetEnabledTools([]string{ToolsetPipelines}, false))
				result, err := client.CallTool(context.Background(), &mcp.CallToolParams{
					Name: name, Arguments: map[string]any{"org_slug": "acme", "pipeline_slug": "synthetic"},
				})
				require.Equal(t, int32(1), requests.Load(), "access must be checked by the API, not a client flag")
				if failure.status == http.StatusUnauthorized {
					require.ErrorIs(t, err, buildkite.ErrUnauthorized, "401 must reach the client as a reauthentication error")
				} else {
					require.NoError(t, err)
					require.True(t, result.IsError)
					require.Len(t, result.Content, 1)
					text, ok := result.Content[0].(*mcp.TextContent)
					require.True(t, ok)
					require.JSONEq(t, failure.body, text.Text, "preserve the raw API message and details")
				}
			})
		}
	}
}

func TestPipelineGitHubWebhookProcessingSelectionAndSchemas(t *testing.T) {
	registry := NewToolsetRegistry()
	registry.RegisterToolsets(CreateBuiltinToolsets())
	names := []string{"get_pipeline_github_webhook_processing", "enable_pipeline_github_webhook_processing", "disable_pipeline_github_webhook_processing"}
	pipelines := registry.GetEnabledTools([]string{ToolsetPipelines}, false)
	var minimumAccess []ToolDefinition
	for _, tool := range pipelines {
		if tool.IsMinimumAccess() {
			minimumAccess = append(minimumAccess, tool)
		}
		for _, name := range names {
			if tool.Tool.Name == name {
				scope := "write_pipelines"
				if name == names[0] {
					scope = "read_pipelines"
				}
				require.Equal(t, []string{scope}, tool.RequiredScopes)
			}
		}
	}
	for _, selection := range []struct {
		name  string
		tools []ToolDefinition
		want  []string
	}{
		{"pipelines", pipelines, names},
		{"read only", registry.GetEnabledTools([]string{ToolsetPipelines}, true), names[:1]},
		{"minimum access", minimumAccess, names[:1]},
		{"pipelines disabled", registry.GetEnabledToolsWithExclusions([]string{ToolsetAll}, false, []string{ToolsetPipelines}), nil},
	} {
		t.Run(selection.name, func(t *testing.T) {
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				w.WriteHeader(http.StatusInternalServerError)
			}))
			t.Cleanup(srv.Close)
			client := githubWebhookProcessingMCPClient(t, srv.URL, selection.tools)
			listed, err := client.ListTools(context.Background(), nil)
			require.NoError(t, err)
			byName := make(map[string]*mcp.Tool)
			for _, tool := range listed.Tools {
				byName[tool.Name] = tool
			}
			for _, name := range names {
				wanted := false
				for _, expected := range selection.want {
					wanted = wanted || name == expected
				}
				if !wanted {
					require.NotContains(t, byName, name)
					result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: map[string]any{"org_slug": "acme", "pipeline_slug": "synthetic"}})
					require.True(t, err != nil || (result != nil && result.IsError), "excluded tool must not be callable")
					continue
				}
				require.Contains(t, byName, name)
				tool := byName[name]
				require.NotNil(t, tool.Annotations)
				require.Equal(t, name == names[0], tool.Annotations.ReadOnlyHint)
				if name != names[0] {
					require.NotNil(t, tool.Annotations.DestructiveHint)
					require.True(t, *tool.Annotations.DestructiveHint)
					require.True(t, tool.Annotations.IdempotentHint)
				}
				schema, ok := tool.InputSchema.(map[string]any)
				require.True(t, ok)
				properties, ok := schema["properties"].(map[string]any)
				require.True(t, ok)
				require.Len(t, properties, 3, "only slug arguments and optional telemetry; no Full Access client flag")
				for _, slug := range []string{"org_slug", "pipeline_slug"} {
					property, ok := properties[slug].(map[string]any)
					require.True(t, ok)
					require.Equal(t, "string", property["type"])
				}
				require.Contains(t, properties, "telemetry")
				require.ElementsMatch(t, []any{"org_slug", "pipeline_slug"}, schema["required"])
			}
			require.Zero(t, requests.Load(), "listing and rejecting excluded tools must not contact the API")
		})
	}
}

// stringArgumentsOutsideRequestPaths lists every string argument name that
// doesn't end in _slug, _id, _uuid or build_number. These values go into query
// strings or request bodies, or never reach the API, so the identifier check
// in ToolDefinition.Register doesn't cover them. A new string argument must
// either use one of those endings, which the check covers, or be added here
// after confirming it stays out of request paths.
var stringArgumentsOutsideRequestPaths = []string{
	"after", "allowed_ip_addresses", "before", "body", "body_format", "branch", "branch_configuration",
	"cache_ttl", "color", "commit", "configuration", "context", "created_from",
	"created_to", "creator", "cronline", "default_branch", "description",
	"detail_level", "emoji", "expires_at", "finished_from", "from", "group_key", "hostname",
	"include", "key", "label", "labels", "max_timestamp", "message",
	"min_timestamp", "name", "note", "oidc_policy", "order", "owners", "pattern",
	"period", "policy", "query", "repository", "repository_url",
	"retry_agent_affinity", "scope", "scope_name", "sort", "sort_by", "state",
	"step_key", "style", "tags", "time_period", "to", "value", "version",
	"view", "visibility", "yaml",
	// list_organization_usage puts resource in the request path, but its schema
	// limits it to a fixed set of values.
	"resource",
	// load_skill reads a guide bundled with the server and calls no API.
	"skill_name", "file",
	// get_job_error_tail parses url and checks the identifiers it finds.
	"url",
}

// Tools put slug, ID, UUID and build number arguments into request paths, where
// a '/' or dot segment could redirect the request to another API endpoint.
// Both the stdio server and the hosted server register tools through
// ToolDefinition.Register, so every such argument must be rejected there,
// before its tool runs. Every other string argument must be listed in
// stringArgumentsOutsideRequestPaths, so a new one can't skip the check
// unnoticed.
func TestRegisteredToolsRejectRedirectingPathIdentifiers(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "test"}, nil)
	registered := map[string]bool{}
	for _, toolset := range CreateBuiltinToolsets() {
		for _, tool := range toolset.Tools {
			if !registered[tool.Tool.Name] {
				registered[tool.Tool.Name] = true
				tool.Register(server)
			}
		}
	}
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(t.Context(), serverTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = serverSession.Close() })
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "test"}, nil).Connect(t.Context(), clientTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	tools, err := session.ListTools(t.Context(), nil)
	require.NoError(t, err)

	// validValue returns a value the SDK's schema check accepts, so the call
	// reaches the registered handler.
	validValue := func(property map[string]any) any {
		if enum, ok := property["enum"].([]any); ok {
			return enum[0]
		}
		switch property["type"] {
		case "integer", "number":
			return 1
		case "boolean":
			return false
		case "object":
			return map[string]any{}
		case "array":
			return []any{}
		}
		return "a1"
	}
	// acceptsString reports whether the SDK's schema check lets a string through.
	acceptsString := func(property map[string]any) bool {
		switch typ := property["type"].(type) {
		case string:
			return typ == "string"
		case []any:
			return slices.Contains(typ, any("string"))
		}
		return true // a property without a type accepts any value
	}

	checked := 0
	for _, tool := range tools.Tools {
		schema := tool.InputSchema.(map[string]any)
		properties := schema["properties"].(map[string]any)
		required, _ := schema["required"].([]any)
		for name, property := range properties {
			if !strings.HasSuffix(name, "_slug") && !strings.HasSuffix(name, "_id") && !strings.HasSuffix(name, "_uuid") && !strings.HasSuffix(name, "build_number") {
				if acceptsString(property.(map[string]any)) {
					require.True(t, slices.Contains(stringArgumentsOutsideRequestPaths, name),
						"%s.%s takes a string that the identifier check doesn't cover. If it goes into a request path, name it *_slug, *_id, *_uuid or *build_number; otherwise add it to stringArgumentsOutsideRequestPaths", tool.Name, name)
				}
				continue
			}
			values := []string{"x/../y"}
			if slices.Contains(required, any(name)) {
				// An empty required identifier leaves an empty path segment, such as
				// PATCH .../pipelines/ instead of .../pipelines/web.
				values = append(values, "")
			}
			for _, value := range values {
				checked++
				args := map[string]any{}
				for _, r := range required {
					args[r.(string)] = validValue(properties[r.(string)].(map[string]any))
				}
				args[name] = value
				result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: tool.Name, Arguments: args})
				require.NoError(t, err, "%s %s=%q", tool.Name, name, value)
				require.True(t, result.IsError, "%s %s=%q", tool.Name, name, value)
				text := result.Content[0].(*mcp.TextContent).Text
				if pattern, ok := property.(map[string]any)["pattern"]; ok {
					// A schema pattern rejects the value before the handler wrapper runs.
					require.Contains(t, text, fmt.Sprintf("does not match regular expression %q", pattern), tool.Name)
				} else {
					require.Contains(t, text, "'"+name+"' may contain only", "%s %s=%q", tool.Name, name, value)
				}
			}
		}
	}
	require.Greater(t, checked, 400)

	// Optional arguments use "" to mean omitted, so "" reaches the tool, which
	// here reports its missing client.
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "get_job_error_tail", Arguments: map[string]any{
		"org_slug": "acme", "pipeline_slug": "web", "build_number": "1", "job_id": "job-1", "step_id": "",
	}})
	require.NoError(t, err)
	require.Contains(t, result.Content[0].(*mcp.TextContent).Text, "isn't available on this server")
}
