package commands

import (
	"context"

	"github.com/buildkite/buildkite-mcp-server/pkg/buildkite"
	"github.com/buildkite/buildkite-mcp-server/pkg/server"
	"github.com/buildkite/buildkite-mcp-server/pkg/toolsets"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog/log"
)

type StdioCmd struct {
	EnabledToolsets []string `help:"Comma-separated list of toolsets to enable (e.g., 'pipelines,builds,clusters'). Use 'all' to enable all toolsets." default:"all" env:"BUILDKITE_TOOLSETS"`
	ReadOnly        bool     `help:"Enable read-only mode, which filters out write operations from all toolsets." default:"false" env:"BUILDKITE_READ_ONLY"`
	MinimumAccess   bool     `help:"Enable only read-only tools requiring read_builds, read_pipelines and read_user scopes (or no API scopes)." default:"false" env:"BUILDKITE_MINIMUM_ACCESS"`
}

func (c *StdioCmd) Run(ctx context.Context, globals *Globals) error {
	if err := toolsets.ValidateToolsets(c.EnabledToolsets); err != nil {
		return err
	}

	deps := buildkite.ToolDependencies{
		BuildsClient:                globals.Client.Builds,
		PipelinesClient:             globals.Client.Pipelines,
		PipelineSchedulesClient:     globals.Client.PipelineSchedules,
		ClustersClient:              globals.Client.Clusters,
		ClusterTokensClient:         globals.Client.ClusterTokens,
		ClusterSecretsClient:        globals.Client.ClusterSecrets,
		CacheRegistriesClient:       globals.Client.CacheRegistries,
		PackageRegistriesClient:     globals.Client.PackageRegistriesService,
		ClusterQueuesClient:         globals.Client.ClusterQueues,
		AgentsClient:                globals.Client.Agents,
		ArtifactsClient:             &buildkite.BuildkiteClientAdapter{Client: globals.Client, HTTPClient: globals.HTTPClient},
		ReleasesClient:              globals.Client,
		AnnotationsClient:           globals.Client.Annotations,
		OrganizationsClient:         globals.Client.Organizations,
		RateLimitClient:             &buildkite.BuildkiteClientAdapter{Client: globals.Client},
		RepositoryConnectionsClient: globals.Client.RepositoryConnections,
		UserClient:                  globals.Client.User,
		AccessTokensClient:          globals.Client.AccessTokens,
		JobsClient:                  globals.Client.Jobs,
		StepUploadsClient:           globals.Client.StepUploads,
		TestRunsClient:              globals.Client.TestRuns,
		TestSuitesClient:            globals.Client.TestSuites,
		TestWorkflowsClient:         globals.Client.TestWorkflows,
		TestPoolsClient:             globals.Client.TestPools,
		TestExecutionsClient:        globals.Client.TestRuns,
		ExecutionTraceClient:        globals.Client.Executions,
		SlowestExecutionsClient:     globals.Client.Executions,
		SpanAggregatesClient:        globals.Client.SpanAggregates,
		TestsClient:                 globals.Client.Tests,
		BuildTestsClient:            globals.Client.BuildTests,
		BuildkiteLogsClient:         globals.BuildkiteLogsClient,
		UsagesClient:                &buildkite.BuildkiteClientAdapter{Client: globals.Client, HTTPClient: globals.HTTPClient},
		ProgramStatusClient:         &buildkite.BuildkiteClientAdapter{Client: globals.Client, HTTPClient: globals.HTTPClient},
		FailureSummary:              globals.FailureSummary,
	}

	log.Info().Msg("Starting MCP server over stdio")
	ctx = log.Logger.WithContext(ctx)

	s := server.NewMCPServer(globals.Version, deps,
		server.WithReadOnly(c.ReadOnly),
		server.WithMinimumAccess(c.MinimumAccess),
		server.WithToolsets(c.EnabledToolsets...))

	return s.Run(ctx, &mcp.StdioTransport{})
}
