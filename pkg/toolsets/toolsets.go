package toolsets

import (
	"context"
	"fmt"
	"slices"

	"github.com/buildkite/buildkite-mcp-server/pkg/buildkite"
	"github.com/buildkite/buildkite-mcp-server/pkg/trace"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ToolDefinition wraps an MCP tool with additional metadata
type ToolDefinition struct {
	Tool           mcp.Tool
	Register       func(s *mcp.Server) // registers this tool on the server
	RequiredScopes []string            // Buildkite API token scopes required for this tool
}

// IsReadOnly returns true if the tool is read-only
func (td ToolDefinition) IsReadOnly() bool {
	if td.Tool.Annotations == nil {
		return false
	}
	return td.Tool.Annotations.ReadOnlyHint
}

// IsMinimumAccess reports whether a read-only tool needs only the documented
// minimum token scopes. Read-only tools requiring no API scopes are included.
func (td ToolDefinition) IsMinimumAccess() bool {
	return td.IsReadOnly() && !slices.ContainsFunc(td.RequiredScopes, func(scope string) bool {
		return scope != "read_builds" && scope != "read_pipelines" && scope != "read_user"
	})
}

// Toolset represents a logical grouping of related tools
type Toolset struct {
	Name        string
	Description string
	Tools       []ToolDefinition
}

// GetReadOnlyTools returns only the read-only tools from this toolset
func (ts Toolset) GetReadOnlyTools() []ToolDefinition {
	var readOnlyTools []ToolDefinition
	for _, tool := range ts.Tools {
		if tool.IsReadOnly() {
			readOnlyTools = append(readOnlyTools, tool)
		}
	}
	return readOnlyTools
}

// GetAllTools returns all tools from this toolset
func (ts Toolset) GetAllTools() []ToolDefinition {
	return ts.Tools
}

// GetRequiredScopes returns all unique scopes required by tools in this toolset
func (ts Toolset) GetRequiredScopes() []string {
	scopeMap := make(map[string]bool)
	for _, tool := range ts.Tools {
		for _, scope := range tool.RequiredScopes {
			scopeMap[scope] = true
		}
	}

	scopes := make([]string, 0, len(scopeMap))
	for scope := range scopeMap {
		scopes = append(scopes, scope)
	}
	slices.Sort(scopes)
	return scopes
}

// ToolsetRegistry manages the registration and discovery of toolsets.
// It is safe for concurrent reads after initialization, but concurrent
// writes are not supported. In typical usage, the registry is populated
// once at server startup via RegisterToolsets and then only read.
type ToolsetRegistry struct {
	toolsets map[string]Toolset
}

// NewToolsetRegistry creates a new toolset registry
func NewToolsetRegistry() *ToolsetRegistry {
	return &ToolsetRegistry{
		toolsets: make(map[string]Toolset),
	}
}

// Register adds a toolset to the registry
func (tr *ToolsetRegistry) Register(name string, toolset Toolset) {
	tr.toolsets[name] = toolset
}

func (tr *ToolsetRegistry) RegisterToolsets(toolsets map[string]Toolset) {
	for name, toolset := range toolsets {
		tr.Register(name, toolset)
	}
}

// Get retrieves a toolset by name
func (tr *ToolsetRegistry) Get(name string) (Toolset, bool) {
	toolset, exists := tr.toolsets[name]
	return toolset, exists
}

// GetToolsForToolsets returns unique tools from specified toolset names, optionally filtering for read-only
func (tr *ToolsetRegistry) GetToolsForToolsets(toolsetNames []string, readOnlyMode bool) []ToolDefinition {
	var tools []ToolDefinition
	seen := make(map[string]bool)

	for _, name := range toolsetNames {
		if toolset, exists := tr.toolsets[name]; exists {
			for _, tool := range toolset.Tools {
				if (readOnlyMode && !tool.IsReadOnly()) || seen[tool.Tool.Name] {
					continue
				}
				seen[tool.Tool.Name] = true
				tools = append(tools, tool)
			}
		}
	}

	return tools
}

// List returns all registered toolset names
func (tr *ToolsetRegistry) List() []string {
	names := make([]string, 0, len(tr.toolsets))
	for name := range tr.toolsets {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// expandAllToolsets replaces the "all" sentinel with every registered toolset
// except the opt-in ones, keeping any opt-in toolset that is also named.
func (tr *ToolsetRegistry) expandAllToolsets(enabled []string) []string {
	if slices.Contains(enabled, ToolsetAll) {
		return slices.DeleteFunc(tr.List(), func(name string) bool {
			return slices.Contains(OptInToolsets, name) && !slices.Contains(enabled, name)
		})
	}
	return enabled
}

// GetEnabledTools returns tools from enabled toolsets, optionally filtering for read-only
func (tr *ToolsetRegistry) GetEnabledTools(enabledToolsets []string, readOnlyMode bool) []ToolDefinition {
	return tr.GetToolsForToolsets(tr.expandAllToolsets(enabledToolsets), readOnlyMode)
}

// GetEnabledToolsWithExclusions excludes every tool belonging to disabled
// toolsets, even when another enabled toolset contains the same tool.
func (tr *ToolsetRegistry) GetEnabledToolsWithExclusions(enabledToolsets []string, readOnlyMode bool, disabledToolsets []string) []ToolDefinition {
	// Disabling all also disables opt-in toolsets, which expanding it leaves out.
	if slices.Contains(disabledToolsets, ToolsetAll) {
		return nil
	}
	blocked := make(map[string]bool)
	for _, tool := range tr.GetToolsForToolsets(tr.expandAllToolsets(disabledToolsets), false) {
		blocked[tool.Tool.Name] = true
	}
	return slices.DeleteFunc(tr.GetEnabledTools(enabledToolsets, readOnlyMode), func(tool ToolDefinition) bool {
		return blocked[tool.Tool.Name]
	})
}

// GetAllTools returns all tools across all toolsets
func (tr *ToolsetRegistry) GetAllTools() []ToolDefinition {
	return tr.GetToolsForToolsets(tr.List(), false)
}

// ToolsetMetadata provides information about a toolset for introspection
type ToolsetMetadata struct {
	Name          string `json:"name"`
	Description   string `json:"description"`
	ToolCount     int    `json:"tool_count"`
	ReadOnlyCount int    `json:"read_only_count"`
}

// GetMetadata returns metadata for all registered toolsets
func (tr *ToolsetRegistry) GetMetadata() []ToolsetMetadata {
	metadata := make([]ToolsetMetadata, 0, len(tr.toolsets))

	for name, toolset := range tr.toolsets {
		readOnlyCount := len(toolset.GetReadOnlyTools())
		metadata = append(metadata, ToolsetMetadata{
			Name:          name,
			Description:   toolset.Description,
			ToolCount:     len(toolset.Tools),
			ReadOnlyCount: readOnlyCount,
		})
	}

	// Sort by name for consistency
	slices.SortFunc(metadata, func(a, b ToolsetMetadata) int {
		if a.Name < b.Name {
			return -1
		} else if a.Name > b.Name {
			return 1
		}
		return 0
	})

	return metadata
}

// GetRequiredScopes returns all unique scopes required by enabled toolsets
func (tr *ToolsetRegistry) GetRequiredScopes(enabledToolsets []string, readOnlyMode bool) []string {
	scopeMap := make(map[string]bool)

	enabledToolsets = tr.expandAllToolsets(enabledToolsets)

	for _, toolsetName := range enabledToolsets {
		if toolset, exists := tr.toolsets[toolsetName]; exists {
			var tools []ToolDefinition
			if readOnlyMode {
				tools = toolset.GetReadOnlyTools()
			} else {
				tools = toolset.GetAllTools()
			}

			for _, tool := range tools {
				for _, scope := range tool.RequiredScopes {
					scopeMap[scope] = true
				}
			}
		}
	}

	scopes := make([]string, 0, len(scopeMap))
	for scope := range scopeMap {
		scopes = append(scopes, scope)
	}
	slices.Sort(scopes)
	return scopes
}

// NewTool creates a new tool definition
func NewTool(tool mcp.Tool, register func(s *mcp.Server), scopes []string) ToolDefinition {
	return ToolDefinition{
		Tool:           tool,
		Register:       register,
		RequiredScopes: scopes,
	}
}

const (
	ToolsetAll                   = "all" // Special name to enable all toolsets
	ToolsetClusters              = "clusters"
	ToolsetClusterSecrets        = "cluster_secrets"
	ToolsetCacheRegistries       = "cache_registries"
	ToolsetPackages              = "packages"
	ToolsetAgents                = "agents"
	ToolsetPipelines             = "pipelines"
	ToolsetBuilds                = "builds"
	ToolsetRetries               = "retries"
	ToolsetArtifacts             = "artifacts"
	ToolsetReleases              = "releases"
	ToolsetLogs                  = "logs"
	ToolsetTests                 = "tests"
	ToolsetAnnotations           = "annotations"
	ToolsetInvestigations        = "investigations"
	ToolsetUser                  = "user"
	ToolsetRepositoryConnections = "repository_connections"
	ToolsetUsage                 = "usage"
	ToolsetProgramStatus         = "program_status"
	ToolsetSkills                = "skills"
)

var ValidToolsets = []string{
	ToolsetAll,
	ToolsetClusters,
	ToolsetClusterSecrets,
	ToolsetCacheRegistries,
	ToolsetPackages,
	ToolsetAgents,
	ToolsetPipelines,
	ToolsetBuilds,
	ToolsetRetries,
	ToolsetArtifacts,
	ToolsetReleases,
	ToolsetLogs,
	ToolsetTests,
	ToolsetAnnotations,
	ToolsetInvestigations,
	ToolsetUser,
	ToolsetRepositoryConnections,
	ToolsetUsage,
	ToolsetProgramStatus,
	ToolsetSkills,
}

// OptInToolsets are left out of ToolsetAll and must be named to be enabled,
// such as toolsets whose API is only enabled for some organizations.
var OptInToolsets = []string{
	ToolsetProgramStatus,
}

// AllToolsets returns the toolsets ToolsetAll enables: every valid toolset
// except ToolsetAll itself and the opt-in toolsets.
func AllToolsets() []string {
	return slices.DeleteFunc(slices.Clone(ValidToolsets), func(name string) bool {
		return name == ToolsetAll || slices.Contains(OptInToolsets, name)
	})
}

// IsValidToolset checks if a toolset name is valid
func IsValidToolset(name string) bool {
	return slices.Contains(ValidToolsets, name)
}

// IsToolsetEnabled reports whether name is enabled, treating ToolsetAll as a
// wildcard that enables every toolset except the opt-in ones.
func IsToolsetEnabled(enabled []string, name string) bool {
	return slices.Contains(enabled, name) || (slices.Contains(enabled, ToolsetAll) && slices.Contains(AllToolsets(), name))
}

// ValidateToolsets checks if all toolset names are valid
func ValidateToolsets(names []string) error {
	invalidToolsets := []string{}

	for _, name := range names {
		if !IsValidToolset(name) {
			invalidToolsets = append(invalidToolsets, name)
		}
	}
	if len(invalidToolsets) > 0 {
		return fmt.Errorf("invalid toolset names: %v", invalidToolsets)
	}
	return nil
}

// newToolDef creates a ToolDefinition from a zero-arg function returning (tool, handler, scopes).
// The generic parameters In and Out match the typed handler signature.
func newToolDef[In, Out any](toolFunc func() (mcp.Tool, mcp.ToolHandlerFor[In, Out], []string)) ToolDefinition {
	tool, handler, scopes := toolFunc()
	var inputSchema *jsonschema.Schema
	if tool.InputSchema != nil {
		inputSchema = tool.InputSchema.(*jsonschema.Schema)
	} else {
		var err error
		inputSchema, err = jsonschema.For[In](nil)
		if err != nil {
			panic(fmt.Sprintf("generate input schema for tool %q: %v", tool.Name, err))
		}
	}
	telemetrySchema, ok := inputSchema.Properties["telemetry"]
	if !ok {
		panic(fmt.Sprintf("tool %q input schema is missing telemetry", tool.Name))
	}
	contextSchema, ok := telemetrySchema.Properties["context"]
	if !ok {
		panic(fmt.Sprintf("tool %q input schema is missing telemetry.context", tool.Name))
	}
	contextSchema.MaxLength = jsonschema.Ptr(trace.TelemetryContextMaxLength)
	tool.InputSchema = inputSchema

	return ToolDefinition{
		Tool: tool,
		Register: func(s *mcp.Server) {
			// Every server registers its tools here, so this check covers them all.
			mcp.AddTool(s, &tool, func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
				if errResult := buildkite.ValidatePathIdentifierArguments(req.Params.Arguments, inputSchema.Required); errResult != nil {
					var zero Out
					return errResult, zero, nil
				}
				return handler(ctx, req, in)
			})
		},
		RequiredScopes: scopes,
	}
}

// withApp registers the HTML resource only on servers that enable this tool.
func (td ToolDefinition) withApp(uri, name, html string) ToolDefinition {
	register := td.Register
	td.Register = func(s *mcp.Server) {
		register(s)
		const mime = "text/html;profile=mcp-app"
		s.AddResource(&mcp.Resource{URI: uri, Name: name, MIMEType: mime}, func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{
				URI: uri, MIMEType: mime, Text: html,
				Meta: mcp.Meta{"ui": map[string]any{"csp": map[string]any{}, "prefersBorder": true}},
			}}}, nil
		})
	}
	return td
}

// CreateBuiltinToolsets creates the default toolsets for embedders.
// Tool functions retrieve their dependencies from the request context at call time.
func CreateBuiltinToolsets() map[string]Toolset {
	return map[string]Toolset{
		ToolsetClusters: {
			Name:        "Cluster Management",
			Description: "Tools for managing Buildkite clusters, cluster queues, and agent tokens",
			Tools: []ToolDefinition{
				newToolDef(buildkite.GetCluster),
				newToolDef(buildkite.ListClusters),
				newToolDef(buildkite.CreateCluster),
				newToolDef(buildkite.UpdateCluster),
				newToolDef(buildkite.ListClusterTokens),
				newToolDef(buildkite.GetClusterToken),
				newToolDef(buildkite.CreateClusterToken),
				newToolDef(buildkite.UpdateClusterToken),
				newToolDef(buildkite.GetClusterQueue),
				newToolDef(buildkite.GetClusterQueueInsights).withApp(buildkite.QueueInsightsAppURI, "Queue Insights", buildkite.QueueInsightsHTML),
				newToolDef(buildkite.ListClusterQueues),
				newToolDef(buildkite.CreateClusterQueue),
				newToolDef(buildkite.UpdateClusterQueue),
				newToolDef(buildkite.PauseClusterQueueDispatch),
				newToolDef(buildkite.ResumeClusterQueueDispatch),
			},
		},
		ToolsetClusterSecrets: {
			Name:        "Cluster Secret Management",
			Description: "Tools for managing Buildkite cluster secrets",
			Tools: []ToolDefinition{
				newToolDef(buildkite.GetClusterSecret),
				newToolDef(buildkite.ListClusterSecrets),
				newToolDef(buildkite.CreateClusterSecret),
				newToolDef(buildkite.UpdateClusterSecret),
			},
		},
		ToolsetCacheRegistries: {
			Name:        "Cache Registry Management",
			Description: "Tools for managing Buildkite cache registries",
			Tools: []ToolDefinition{
				newToolDef(buildkite.ListCacheRegistries),
				newToolDef(buildkite.GetCacheRegistry),
				newToolDef(buildkite.CreateCacheRegistry),
				newToolDef(buildkite.UpdateCacheRegistry),
				newToolDef(buildkite.SetDefaultCacheRegistry),
			},
		},
		ToolsetPackages: {
			Name:        "Package Registry Management",
			Description: "Tools for managing Buildkite Packages registries",
			Tools: []ToolDefinition{
				newToolDef(buildkite.UpdatePackageRegistry),
			},
		},
		ToolsetAgents: {
			Name:        "Agent Operations",
			Description: "Tools for inspecting Buildkite agents",
			Tools: []ToolDefinition{
				newToolDef(buildkite.ListAgents),
				newToolDef(buildkite.GetAgent),
			},
		},
		ToolsetPipelines: {
			Name:        "Pipeline Management",
			Description: "Tools for managing Buildkite pipelines and pipeline schedules",
			Tools: []ToolDefinition{
				newToolDef(buildkite.GetPipeline),
				newToolDef(buildkite.ListPipelines),
				newToolDef(buildkite.ValidatePipeline),
				newToolDef(buildkite.CreatePipeline),
				newToolDef(buildkite.CreatePipelineWebhook),
				newToolDef(buildkite.UpdatePipeline),
				newToolDef(buildkite.GetPipelineGitHubWebhookProcessing),
				newToolDef(buildkite.EnablePipelineGitHubWebhookProcessing),
				newToolDef(buildkite.DisablePipelineGitHubWebhookProcessing),
				newToolDef(buildkite.ListPipelineSchedules),
				newToolDef(buildkite.GetPipelineSchedule),
				newToolDef(buildkite.CreatePipelineSchedule),
				newToolDef(buildkite.UpdatePipelineSchedule),
			},
		},
		ToolsetBuilds: {
			Name:        "Build Operations",
			Description: "Tools for managing builds and jobs",
			Tools: []ToolDefinition{
				newToolDef(buildkite.ListBuilds),
				newToolDef(buildkite.GetBuild),
				newToolDef(buildkite.GetBuildTestEngineRuns),
				newToolDef(buildkite.ListStepUploads),
				newToolDef(buildkite.GetStepUpload),
				newToolDef(buildkite.WaitForBuild),
				newToolDef(buildkite.CreateBuild),
				newToolDef(buildkite.CancelBuild),
				newToolDef(buildkite.RebuildBuild),
				newToolDef(buildkite.ListJobs),
				newToolDef(buildkite.GetJob),
				newToolDef(buildkite.GetJobConcurrency),
				newToolDef(buildkite.GetJobDiagnostics),
				newToolDef(buildkite.UnblockJob),
				newToolDef(buildkite.RetryJob),
				newToolDef(buildkite.RetryFailedJobs),
				newToolDef(buildkite.CancelJob),
				newToolDef(buildkite.GetJobEnvironmentVariables),
			},
		},
		ToolsetRetries: {
			Name:        "Build Retries",
			Description: "Tools for inspecting builds, jobs and logs and retrying jobs without broader build write access",
			Tools: []ToolDefinition{
				newToolDef(buildkite.ListBuilds),
				newToolDef(buildkite.GetBuild),
				newToolDef(buildkite.WaitForBuild),
				newToolDef(buildkite.ListJobs),
				newToolDef(buildkite.GetJob),
				newToolDef(buildkite.GetJobConcurrency),
				newToolDef(buildkite.GetJobDiagnostics),
				newToolDef(buildkite.SearchLogs),
				newToolDef(buildkite.TailLogs),
				newToolDef(buildkite.ReadLogs),
				newToolDef(buildkite.RetryJob),
				newToolDef(buildkite.RetryFailedJobs),
			},
		},
		ToolsetArtifacts: {
			Name:        "Artifact Management",
			Description: "Tools for managing build artifacts",
			Tools: []ToolDefinition{
				newToolDef(buildkite.ListArtifactsForBuild),
				newToolDef(buildkite.ListArtifactsForJob),
				newToolDef(buildkite.GetArtifact),
			},
		},
		ToolsetReleases: {
			Name:        "Releases",
			Description: "Read resources, observations, the grid, deployables, versions, labels and dashboards",
			Tools: []ToolDefinition{
				newToolDef(buildkite.ListReleaseResources),
				newToolDef(buildkite.GetReleaseResource),
				newToolDef(buildkite.GetReleaseResourceStatus),
				newToolDef(buildkite.ListReleaseObservations),
				newToolDef(buildkite.GetReleaseGrid),
				newToolDef(buildkite.ListReleaseDeployables),
				newToolDef(buildkite.GetReleaseDeployable),
				newToolDef(buildkite.ListReleaseDeployableVersions),
				newToolDef(buildkite.GetReleaseDeployableVersion),
				newToolDef(buildkite.ListReleaseLabels),
				newToolDef(buildkite.GetReleaseLabel),
				newToolDef(buildkite.ListReleaseDashboards),
				newToolDef(buildkite.GetReleaseDashboard),
			},
		},
		ToolsetTests: {
			Name:        "Test Engine",
			Description: "Tools for managing test runs and test results",
			Tools: []ToolDefinition{
				newToolDef(buildkite.ListTests),
				newToolDef(buildkite.ListTestsForBuild),
				newToolDef(buildkite.ListTestRuns),
				newToolDef(buildkite.GetTestRun),
				newToolDef(buildkite.GetFailedTestExecutions),
				newToolDef(buildkite.SlowestExecutionsForBuild),
				newToolDef(buildkite.ReadExecutionTrace),
				newToolDef(buildkite.ListSpanAggregateScopes),
				newToolDef(buildkite.ListSpanAggregateScopesForBuild),
				newToolDef(buildkite.ListSpanAggregateNames),
				newToolDef(buildkite.ListSpanAggregateNamesForBuild),
				newToolDef(buildkite.GetTest),
				newToolDef(buildkite.ListTestSuitesForPipeline),
				newToolDef(buildkite.ListTestWorkflows),
				newToolDef(buildkite.GetTestWorkflow),
				newToolDef(buildkite.ListTestPools),
				newToolDef(buildkite.GetTestPool),
				newToolDef(buildkite.GetTestPoolMetrics),
			},
		},
		ToolsetLogs: {
			Name:        "Log Management",
			Description: "Tools for searching, reading, and analyzing job logs",
			Tools: []ToolDefinition{
				newToolDef(buildkite.SearchLogs),
				newToolDef(buildkite.TailLogs),
				newToolDef(buildkite.ReadLogs),
			},
		},
		ToolsetAnnotations: {
			Name:        "Annotation Management",
			Description: "Tools for managing build and job annotations",
			Tools: []ToolDefinition{
				newToolDef(buildkite.ListAnnotations),
				newToolDef(buildkite.CreateAnnotation),
			},
		},
		ToolsetInvestigations: {
			Name:        "Build Investigations",
			Description: "Cross-domain tools for diagnosing failures and comparing builds",
			Tools: []ToolDefinition{
				newToolDef(buildkite.GetBuildFailureSummary).withApp(buildkite.FailureSummaryAppURI, "Build Failure Summary", buildkite.FailureSummaryHTML),
				newToolDef(buildkite.CompareBuilds),
			},
		},
		ToolsetUser: {
			Name:        "User & Organization",
			Description: "Tools for user and organization information",
			Tools: []ToolDefinition{
				newToolDef(buildkite.CurrentUser),
				newToolDef(buildkite.UserTokenOrganization),
				newToolDef(buildkite.AccessToken),
			},
		},
		ToolsetRepositoryConnections: {
			Name:        "Repository Connections",
			Description: "Tools for inspecting source control repository connections and their GitHub provider rate limits",
			Tools: []ToolDefinition{
				newToolDef(buildkite.ListRepositoryConnections),
				newToolDef(buildkite.GetRepositoryConnection),
			},
		},
		ToolsetUsage: {
			Name:        "Organization Usage",
			Description: "Tools for reading an organization's raw daily usage",
			Tools: []ToolDefinition{
				newToolDef(buildkite.ListOrganizationUsage),
			},
		},
		ToolsetProgramStatus: {
			Name:        "Program Status",
			Description: "Tools for reading where a job failed from the program status reports in its log",
			Tools: []ToolDefinition{
				newToolDef(buildkite.GetJobErrorTail),
			},
		},
		ToolsetSkills: {
			Name:        "Skill Guides",
			Description: "Discover and load usage guides for Buildkite MCP tools",
			Tools: []ToolDefinition{
				newToolDef(buildkite.ListSkills),
				newToolDef(buildkite.LoadSkill),
			},
		},
	}
}

// CreateBuiltinToolsetsWithRateLimit includes get_rate_limit for servers that
// configure a RateLimitClient, or tooling that describes those servers.
func CreateBuiltinToolsetsWithRateLimit() map[string]Toolset {
	sets := CreateBuiltinToolsets()
	user := sets[ToolsetUser]
	user.Tools = append(user.Tools, newToolDef(buildkite.GetRateLimit))
	sets[ToolsetUser] = user
	return sets
}
