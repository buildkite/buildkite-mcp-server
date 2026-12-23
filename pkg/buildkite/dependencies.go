package buildkite

import (
	"context"

	"github.com/buildkite/go-buildkite/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// FailureSummaryConfig controls server-side limits and optional lookups for failure summaries.
type FailureSummaryConfig struct {
	MaxJobs        int
	UICapabilities map[string]bool
	// IncludeErrorRecords should be set only when get_job_error_tail is advertised.
	IncludeErrorRecords bool
}

// ToolDependencies holds all client interfaces needed by tool handlers.
type ToolDependencies struct {
	BuildsClient                BuildsClient
	PipelinesClient             PipelinesClient
	PipelineSchedulesClient     PipelineSchedulesClient
	ClustersClient              ClustersClient
	ClusterTokensClient         ClusterTokensClient
	ClusterSecretsClient        ClusterSecretsClient
	CacheRegistriesClient       CacheRegistriesClient
	PackageRegistriesClient     PackageRegistriesClient
	ClusterQueuesClient         ClusterQueuesClient
	AgentsClient                AgentsClient
	ArtifactsClient             ArtifactsClient
	ReleasesClient              *buildkite.Client
	AnnotationsClient           AnnotationsClient
	OrganizationsClient         OrganizationsClient
	RateLimitClient             RateLimitClient
	RepositoryConnectionsClient RepositoryConnectionsClient
	UserClient                  UserClient
	AccessTokensClient          AccessTokenClient
	JobsClient                  JobsClient
	StepUploadsClient           StepUploadsClient
	TestRunsClient              TestRunsClient
	TestSuitesClient            TestSuitesClient
	TestWorkflowsClient         TestWorkflowsClient
	TestPoolsClient             TestPoolsClient
	TestExecutionsClient        TestExecutionsClient
	ExecutionTraceClient        ExecutionTraceClient
	SlowestExecutionsClient     SlowestExecutionsClient
	SpanAggregatesClient        SpanAggregatesClient
	TestsClient                 TestsClient
	BuildTestsClient            BuildTestsClient
	BuildkiteLogsClient         BuildkiteLogsClient
	UsagesClient                UsagesClient
	ProgramStatusClient         ProgramStatusClient
	FailureSummary              FailureSummaryConfig
}

type contextKey struct{}

// ContextWithDeps returns a context with the given ToolDependencies stored.
func ContextWithDeps(ctx context.Context, deps ToolDependencies) context.Context {
	return context.WithValue(ctx, contextKey{}, deps)
}

// DepsFromContext retrieves ToolDependencies from the context.
func DepsFromContext(ctx context.Context) ToolDependencies {
	deps, _ := ctx.Value(contextKey{}).(ToolDependencies)
	return deps
}

// InjectDepsMiddleware returns an mcp.Middleware that injects ToolDependencies into the context.
func InjectDepsMiddleware(deps ToolDependencies) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			ctx = ContextWithDeps(ctx, deps)
			return next(ctx, method, req)
		}
	}
}
