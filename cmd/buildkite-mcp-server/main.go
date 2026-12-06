package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/alecthomas/kong"
	buildkitelogs "github.com/buildkite/buildkite-logs"
	"github.com/buildkite/buildkite-logs/logparser"
	"github.com/buildkite/buildkite-mcp-server/internal/commands"
	"github.com/buildkite/buildkite-mcp-server/internal/headerpassthrough"
	mcpbuildkite "github.com/buildkite/buildkite-mcp-server/pkg/buildkite"
	"github.com/buildkite/buildkite-mcp-server/pkg/recording"
	"github.com/buildkite/buildkite-mcp-server/pkg/trace"
	gobuildkite "github.com/buildkite/go-buildkite/v5"
	"github.com/mattn/go-isatty"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"golang.org/x/net/http/httpguts"
)

var (
	version = "dev"

	cli struct {
		Stdio                 commands.StdioCmd `cmd:"" help:"stdio mcp server."`
		HTTP                  commands.HTTPCmd  `cmd:"" help:"http mcp server using streamable HTTP transport."`
		Tools                 commands.ToolsCmd `cmd:"" help:"list available tools." hidden:""`
		APIToken              string            `help:"The Buildkite API token to use." env:"BUILDKITE_API_TOKEN"`
		APITokenFrom1Password string            `help:"The 1Password item to read the Buildkite API token from. Format: 'op://vault/item/field'" env:"BUILDKITE_API_TOKEN_FROM_1PASSWORD"`
		BaseURL               string            `help:"The base URL of the Buildkite API to use." env:"BUILDKITE_BASE_URL" default:"https://api.buildkite.com/"`
		CacheURL              string            `help:"The blob storage URL for job logs cache." env:"BKLOG_CACHE_URL"`
		MaxLogBytes           int64             `help:"Maximum log size in bytes. Set to 0 to disable the limit." env:"BKLOG_MAX_LOG_BYTES" default:"104857600"`
		FailureSummaryMaxJobs int               `help:"Maximum number of problem jobs diagnosed by one failure summary request (default 10, hard max 50; the server may enforce a lower maximum)." name:"failure-summary-max-jobs" env:"BUILDKITE_FAILURE_SUMMARY_MAX_JOBS" default:"10"`
		MaxLogLineBytes       int               `help:"Maximum log line length in bytes to parse." env:"BKLOG_MAX_LOG_LINE_BYTES" default:"1048576"`
		Debug                 bool              `help:"Enable debug mode." env:"DEBUG"`
		OTELExporter          string            `help:"OpenTelemetry exporter to enable. Options are 'http/protobuf', 'grpc', or 'noop'." enum:"http/protobuf, grpc, noop" env:"OTEL_EXPORTER_OTLP_PROTOCOL" default:"noop"`
		HTTPHeaders           []string          `help:"Additional HTTP headers to send with every request. Format: 'Key: Value'" name:"http-header" env:"BUILDKITE_HTTP_HEADERS"`
		Record                string            `help:"Record API calls to this HAR file path." env:"BUILDKITE_RECORD"`
		Replay                string            `help:"Replay recorded API calls from this HAR file path." env:"BUILDKITE_REPLAY"`
		RequestLog            string            `help:"Append one JSON line per Buildkite API request (method, URL, status, duration, and the MCP tool call that made it) to this file. No headers or bodies are logged." env:"BUILDKITE_REQUEST_LOG"`
		Version               kong.VersionFlag
	}
)

func main() {
	ctx := context.Background()

	cmd := kong.Parse(&cli,
		kong.Name("buildkite-mcp-server"),
		kong.Description("A server that proxies requests to the Buildkite API."),
		kong.UsageOnError(),
		kong.Vars{
			"version": version,
		},
		kong.BindTo(ctx, (*context.Context)(nil)),
	)

	log.Logger = setupLogger(cli.Debug)

	err := run(ctx, cmd)
	cmd.FatalIfErrorf(err)
}

func run(ctx context.Context, cmd *kong.Context) error {
	tp, err := trace.NewProvider(ctx, cli.OTELExporter, "buildkite-mcp-server", version)
	if err != nil {
		return fmt.Errorf("failed to create trace provider: %w", err)
	}
	defer func() {
		_ = tp.Shutdown(ctx)
	}()

	// Parse additional headers into a map
	headers := commands.ParseHeaders(cli.HTTPHeaders)

	var passthrough *headerpassthrough.Config
	if cmd.Command() == "http" && len(cli.HTTP.PassthroughHTTPHeaders) > 0 {
		passthrough, err = headerpassthrough.New(cli.HTTP.PassthroughHTTPHeaders, headers, cli.BaseURL)
		if err != nil {
			return err
		}
	}

	if cli.Record != "" && cli.Replay != "" {
		return fmt.Errorf("cannot specify both --record and --replay")
	}

	usesRequestAuthorization := passthrough != nil && passthrough.UsesAuthorization()
	apiToken, err := resolveAPITokenForMode(passthrough, cli.Replay, cli.APIToken, cli.APITokenFrom1Password)
	if err != nil {
		return err
	}

	innerTransport, err := newAPITransport(passthrough, cli.Record, cli.Replay, version)
	if err != nil {
		return err
	}
	if cli.RequestLog != "" {
		// Wrapped inside the tracing transport (below), so each request still
		// carries the context of the MCP tool call that made it.
		innerTransport, err = recording.NewRequestLogTransport(innerTransport, cli.RequestLog, cli.BaseURL)
		if err != nil {
			return err
		}
		log.Info().Str("path", cli.RequestLog).Msg("Logging API requests")
	}

	httpClient := trace.NewHTTPClientWithHeadersAndTransport(headers, innerTransport)
	clientOptions := []gobuildkite.ClientOpt{
		gobuildkite.WithUserAgent(commands.UserAgent(version)),
		gobuildkite.WithHTTPClient(httpClient),
		gobuildkite.WithBaseURL(cli.BaseURL),
		// Return 429s immediately: waiting out RateLimit-Reset (up to a minute
		// per retry) outlasts MCP client request timeouts.
		gobuildkite.WithMaxRetries(0),
	}
	if !usesRequestAuthorization {
		clientOptions = append(clientOptions, gobuildkite.WithTokenAuth(apiToken))
	}

	client, err := gobuildkite.NewOpts(clientOptions...)
	if err != nil {
		return fmt.Errorf("failed to create buildkite client: %w", err)
	}
	httpClient.Transport = &userAgentTransport{
		wrapped:   httpClient.Transport,
		userAgent: commands.UserAgent(version),
		apiURL:    client.BaseURL,
	}

	// Create ParquetClient with cache URL from flag/env (uses upstream library's high-level client)
	buildkiteLogsClient, err := buildkitelogs.NewClient(ctx, client, cli.CacheURL, buildkitelogs.WithMaxLogBytes(cli.MaxLogBytes), buildkitelogs.WithParserOptions(logparser.WithMaxLineBytes(cli.MaxLogLineBytes)))
	if err != nil {
		return fmt.Errorf("failed to create buildkite logs client: %w", err)
	}
	defer buildkiteLogsClient.Close()

	buildkiteLogsClient.Hooks().AddAfterCacheCheck(func(ctx context.Context, result *buildkitelogs.CacheCheckResult) {
		log.Ctx(ctx).Debug().Str("org", result.Org).Str("pipeline", result.Pipeline).Str("build", result.Build).Str("job", result.Job).Dur("time_taken", result.Duration).Msg("Checked job logs cache")
	})

	buildkiteLogsClient.Hooks().AddAfterLogDownload(func(ctx context.Context, result *buildkitelogs.LogDownloadResult) {
		log.Ctx(ctx).Debug().Str("org", result.Org).Str("pipeline", result.Pipeline).Str("build", result.Build).Str("job", result.Job).Dur("time_taken", result.Duration).Msg("Downloaded and cached job logs")
	})

	buildkiteLogsClient.Hooks().AddAfterLogParsing(func(ctx context.Context, result *buildkitelogs.LogParsingResult) {
		log.Ctx(ctx).Debug().Str("org", result.Org).Str("pipeline", result.Pipeline).Str("build", result.Build).Str("job", result.Job).Dur("time_taken", result.Duration).Msg("Parsed logs to Parquet")
	})

	buildkiteLogsClient.Hooks().AddAfterBlobStorage(func(ctx context.Context, result *buildkitelogs.BlobStorageResult) {
		log.Ctx(ctx).Debug().Str("org", result.Org).Str("pipeline", result.Pipeline).Str("build", result.Build).Str("job", result.Job).Dur("time_taken", result.Duration).Msg("Stored logs to blob storage")
	})

	return cmd.Run(&commands.Globals{
		Version:             version,
		Client:              client,
		HTTPClient:          httpClient,
		BuildkiteLogsClient: buildkiteLogsClient,
		FailureSummary: mcpbuildkite.FailureSummaryConfig{
			MaxJobs: cli.FailureSummaryMaxJobs,
		},
		HeaderPassthrough: passthrough,
	})
}

func newAPITransport(passthrough *headerpassthrough.Config, recordPath, replayPath, version string) (http.RoundTripper, error) {
	if replayPath != "" {
		transport, err := recording.NewReplayTransport(replayPath)
		if err != nil {
			return nil, fmt.Errorf("failed to load replay HAR file: %w", err)
		}
		log.Info().Str("path", replayPath).Msg("Replaying API calls from HAR file")
		return transport, nil
	}

	transport := http.RoundTripper(http.DefaultTransport)
	if passthrough != nil {
		transport = passthrough.WrapTransport(transport)
	}
	if recordPath != "" {
		recorder, err := recording.NewRecordingTransport(transport, recordPath, version)
		if err != nil {
			return nil, fmt.Errorf("failed to create recording transport: %w", err)
		}
		log.Info().Str("path", recordPath).Msg("Recording API calls to HAR file")
		return recorder, nil
	}

	return transport, nil
}

type userAgentTransport struct {
	wrapped   http.RoundTripper
	userAgent string
	apiURL    *url.URL
}

func (t *userAgentTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	userAgent := t.userAgent
	info := trace.ClientInfoFromContext(req.Context())
	isAPIRequest := strings.EqualFold(req.URL.Scheme, t.apiURL.Scheme) && strings.EqualFold(req.URL.Host, t.apiURL.Host)
	if isAPIRequest && info.Name != "" && httpguts.ValidHeaderFieldValue(info.Name) && httpguts.ValidHeaderFieldValue(info.Version) {
		userAgent += " " + info.Name
		if info.Version != "" {
			userAgent += "/" + info.Version
		}
	}
	// Limit the generated User-Agent to 1,024 bytes.
	userAgent = userAgent[:min(len(userAgent), 1024)]
	cloned := req.Clone(req.Context())
	cloned.Header.Set("User-Agent", userAgent)
	return t.wrapped.RoundTrip(cloned)
}

func resolveAPITokenForMode(passthrough *headerpassthrough.Config, replay, token, tokenFrom1Password string) (string, error) {
	if passthrough != nil && passthrough.UsesAuthorization() {
		if token != "" || tokenFrom1Password != "" {
			return "", fmt.Errorf("cannot configure a fixed Buildkite API token when passing through Authorization")
		}
		return "", nil
	}

	// The HAR file is self-contained, so replay preserves the existing
	// behavior of not requiring a token.
	if replay != "" {
		return "", nil
	}

	apiToken, err := commands.ResolveAPIToken(token, tokenFrom1Password)
	if err != nil {
		return "", fmt.Errorf("failed to resolve Buildkite API token: %w", err)
	}
	return apiToken, nil
}

func setupLogger(debug bool) zerolog.Logger {
	var logger zerolog.Logger
	level := zerolog.InfoLevel
	if debug {
		level = zerolog.DebugLevel
	}

	logger = zerolog.New(os.Stderr).Level(level).With().Timestamp().Stack().Logger()

	// are we in an interactive terminal use a console writer
	if isatty.IsTerminal(os.Stdout.Fd()) {
		logger = logger.Output(zerolog.ConsoleWriter{Out: os.Stderr, FormatTimestamp: func(i any) string {
			return time.Now().Format(time.Stamp)
		}}).Level(level).With().Stack().Logger()
	}

	return logger
}
