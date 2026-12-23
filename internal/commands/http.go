package commands

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/buildkite/buildkite-mcp-server/pkg/buildkite"
	"github.com/buildkite/buildkite-mcp-server/pkg/server"
	"github.com/buildkite/buildkite-mcp-server/pkg/toolsets"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog/log"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

type HTTPCmd struct {
	Listen                 string   `help:"The address to listen on." default:"localhost:3000" env:"HTTP_LISTEN_ADDR"`
	EnabledToolsets        []string `help:"Comma-separated list of toolsets to enable (e.g., 'pipelines,builds,clusters'). Use 'all' to enable all toolsets." default:"all" env:"BUILDKITE_TOOLSETS"`
	ReadOnly               bool     `help:"Enable read-only mode, which filters out write operations from all toolsets." default:"false" env:"BUILDKITE_READ_ONLY"`
	MinimumAccess          bool     `help:"Enable only read-only tools requiring read_builds, read_pipelines and read_user scopes (or no API scopes)." default:"false" env:"BUILDKITE_MINIMUM_ACCESS"`
	PassthroughHTTPHeaders []string `help:"Inbound HTTP header names to pass through to the Buildkite API. May be repeated." name:"passthrough-http-header" env:"BUILDKITE_PASSTHROUGH_HTTP_HEADERS"`
}

func (c *HTTPCmd) Run(ctx context.Context, globals *Globals) error {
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

	factory := server.NewPerRequestServerFactory(globals.Version, deps, c.EnabledToolsets, c.ReadOnly, server.WithMinimumAccess(c.MinimumAccess))

	listener, err := net.Listen("tcp", c.Listen)
	if err != nil {
		return fmt.Errorf("failed to listen on %s: %w", c.Listen, err)
	}

	mux := http.NewServeMux()
	srv := newServerWithTimeouts(mux, httpWriteTimeout)

	mux.HandleFunc("/health", healthHandler)

	handler := server.NewHTTPUnauthorizedHandler(
		mcp.NewStreamableHTTPHandler(factory, &mcp.StreamableHTTPOptions{
			Stateless: true,
		}),
		`Bearer realm="buildkite"`,
	)
	if globals.HeaderPassthrough != nil {
		handler = globals.HeaderPassthrough.WrapHandler(handler)
	}
	mux.Handle("/mcp", handler)

	log.Ctx(ctx).Info().
		Str("address", c.Listen).
		Str("transport", "streamable-http").
		Str("endpoint", fmt.Sprintf("http://%s/mcp", listener.Addr())).
		Msg("Starting Streamable HTTP server")

	return srv.Serve(listener)
}

// httpWriteTimeout must outlast the slowest tool call. Go applies this deadline
// to the connection from when the request headers are read, so a handler that
// runs longer never delivers its response: the client sees the connection close,
// not an error it can act on. wait_for_build polls for tens of seconds by
// design, so this is sized off buildkite.MaxWaitForBuildBudget with headroom.
// TestWriteTimeoutOutlastsSlowestTool keeps the two in step.
const httpWriteTimeout = 90 * time.Second

func newServerWithTimeouts(mux *http.ServeMux, writeTimeout time.Duration) *http.Server {
	return &http.Server{
		Handler:           otelhttp.NewHandler(mux, "mcp-server"),
		ReadHeaderTimeout: 30 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       60 * time.Second,
	}
}

func healthHandler(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
}
