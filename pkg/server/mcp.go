package server

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/buildkite/buildkite-mcp-server/pkg/buildkite"
	"github.com/buildkite/buildkite-mcp-server/pkg/toolsets"
	"github.com/buildkite/buildkite-mcp-server/pkg/trace"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

// ToolsetOption configures toolset behavior
type ToolsetOption func(*ToolsetConfig)

// ToolsetConfig holds configuration for toolset selection and behavior
type ToolsetConfig struct {
	EnabledToolsets  []string
	DisabledToolsets []string
	ReadOnly         bool
	MinimumAccess    bool
	Replay           bool
	OnUnauthorized   func()
}

// WithToolsets enables specific toolsets
func WithToolsets(toolsets ...string) ToolsetOption {
	return func(cfg *ToolsetConfig) {
		cfg.EnabledToolsets = toolsets
	}
}

// WithDisabledToolsets excludes all members of the named toolsets, including
// tools shared with other enabled toolsets. Exclusions take precedence.
func WithDisabledToolsets(toolsets ...string) ToolsetOption {
	return func(cfg *ToolsetConfig) {
		cfg.DisabledToolsets = toolsets
	}
}

// WithReadOnly enables read-only mode which filters out write operations
func WithReadOnly(readOnly bool) ToolsetOption {
	return func(cfg *ToolsetConfig) {
		cfg.ReadOnly = readOnly
	}
}

// WithMinimumAccess restricts tools to read-only operations requiring only
// read_builds, read_pipelines and read_user (or no API scopes).
func WithMinimumAccess(minimumAccess bool) ToolsetOption {
	return func(cfg *ToolsetConfig) {
		cfg.MinimumAccess = minimumAccess
	}
}

// WithReplay excludes tools that would make live requests outside the HAR transport.
func WithReplay(replay bool) ToolsetOption {
	return func(cfg *ToolsetConfig) {
		cfg.Replay = replay
	}
}

func (cfg *ToolsetConfig) enabledTools(registry *toolsets.ToolsetRegistry) []toolsets.ToolDefinition {
	tools := registry.GetEnabledToolsWithExclusions(cfg.EnabledToolsets, cfg.ReadOnly, cfg.DisabledToolsets)
	if cfg.Replay {
		tools = slices.DeleteFunc(tools, func(tool toolsets.ToolDefinition) bool { return tool.Tool.Name == "list_hosted_agent_incidents" })
	}
	if cfg.MinimumAccess {
		tools = slices.DeleteFunc(tools, func(tool toolsets.ToolDefinition) bool { return !tool.IsMinimumAccess() })
	}
	return tools
}

// WithOnUnauthorized registers a callback that fires when the Buildkite API returns a
// 401. Library consumers use this to invalidate stored tokens and trigger reauth.
func WithOnUnauthorized(cb func()) ToolsetOption {
	return func(cfg *ToolsetConfig) {
		cfg.OnUnauthorized = cb
	}
}

// unauthorizedMiddleware intercepts ErrUnauthorized propagated from tool handlers.
// It signals the HTTP layer (if present) and calls the optional library callback.
func unauthorizedMiddleware(cb func()) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			result, err := next(ctx, method, req)
			if err != nil && errors.Is(err, buildkite.ErrUnauthorized) {
				log.Ctx(ctx).Warn().Msg("Buildkite API returned 401 unauthorized; token may be invalid or expired")
				SignalUnauthorized(ctx)
				if cb != nil {
					cb()
				}
			}
			return result, err
		}
	}
}

// instructionSection is one paragraph of the server instructions, optionally
// gated on any of its toolsets being enabled. No toolsets means always included.
// writeOnly marks a paragraph that describes a write-only operation, excluded
// whenever read-only mode is active regardless of toolset.
type instructionSection struct {
	toolsets  []string
	tools     []string
	writeOnly bool
	text      string
}

const buildFailureSummaryIntro = "Build failure investigation: start with get_build_failure_summary."

var instructionSections = []instructionSection{
	{text: "This is the Buildkite MCP Server. It provides access to the Buildkite CI/CD API, enabling you to manage and inspect pipelines, builds, jobs, logs, clusters, tests, artifacts, and annotations."},
	{
		toolsets: []string{toolsets.ToolsetUser},
		tools:    []string{"user_token_organization"},
		text:     "Start here: Before using most tools, call user_token_organization to retrieve the organization slug. Nearly every other tool requires the org_slug parameter, and this call is the fastest way to discover it.",
	},
	{
		toolsets: []string{toolsets.ToolsetSkills},
		text:     "Skill discovery: Always call list_skills early in a session — it's cheap (names and one-line descriptions only) and surfaces guidance not visible in any tool's name or schema. When a task matches a listed skill, call load_skill for that guide — it covers parameter tuning, caching behavior, and details beyond the summaries below. Guides cover the full server; only follow steps for tools advertised in this session. Never call tools excluded by minimum-access mode or toolset settings.",
	},
	{text: "Authorization: Tools available depend on the scopes and organization access granted to the configured API token. A 401 response means authentication failed for that request; check authentication securely. It does not establish a missing scope or why authentication failed, even when other reads succeed. Repeated failures establish repetition during those requests, not that a temporary failure is ruled out. A 403 response means the credentials were accepted but access was denied, commonly because the token lacks a required scope or organization access, or the user lacks permission. Distinguish a successful empty read from a failed or unqueried read: the latter leaves data unknown, not absent."},
	{text: "Common pitfalls:\n\nbuild_number is a sequential integer string (e.g. \"42\"), not a UUID. Tools with a build_number parameter require this identifier, not the build's UUID id field. Parameters named build_uuid require the UUID instead."},
	{
		toolsets: []string{toolsets.ToolsetProgramStatus},
		tools:    []string{"get_job_error_tail"},
		text:     "Job failure investigation: for a specific job or step (a browser URL, sid, or job ID), start with get_job_error_tail. Pass the browser URL directly when you have it. If no failure record is available, fall back to the build summary or job logs.",
	},
	{
		toolsets: []string{toolsets.ToolsetInvestigations},
		tools:    []string{"get_build_failure_summary"},
		text:     buildFailureSummaryIntro + " It combines build state, blocking failed and canceled jobs, promised failures from running jobs, soft-failed jobs (listed after blocking failures and canceled jobs), bounded log tails, relevant annotations, and failed tests in one response; jobs stopped by a failed dependency (waiting_failed, blocked_failed, unblocked_failed) fill the remaining max_jobs slots unless include_never_ran_jobs is false. Use the individual build, job, log, annotation, and test tools only when the summary identifies an area that needs deeper inspection.",
	},
	{
		toolsets: []string{toolsets.ToolsetPipelines},
		text:     "Pipeline authoring: always check pipeline YAML with validate_pipeline before creating or updating a pipeline, or before committing changes to .buildkite/pipeline.yml. It validates against the official pipeline schema locally — the call itself never contacts the Buildkite API and works regardless of the configured token's scopes — and catches structural errors that would otherwise fail silently at upload time. A valid result does not guarantee runtime correctness (environment variable interpolation, plugin configuration, dynamically generated steps).",
	},
	{
		toolsets: []string{toolsets.ToolsetInvestigations},
		tools:    []string{"compare_builds"},
		text:     "Build comparison: use compare_builds when asked what changed since a build worked, or to compare two builds. Without an explicit baseline it selects an earlier successful build on the same pipeline and branch. Report the selected baseline and unmatched steps; shared failing steps do not establish a shared cause or justify a retry. Timings cover final attempts, not total retry cost or build wall-clock duration.",
	},
	{
		toolsets: []string{toolsets.ToolsetTests},
		tools:    []string{"list_test_pools"},
		text: "Scheduler pools: start scheduler planning/workload questions with list_test_pools, use get_test_pool for returned errors/policies and optional planning detail, and get_test_pool_metrics for aggregate progress. Use user-supplied UUIDs directly; from a build URL, use get_build's id and get_pipeline's id when those tools are advertised; otherwise ask for UUIDs. " +
			"Follow cursor links with unchanged filters. Even after the last page, say 'all returned pools', not 'all Scheduler work', unless independent evidence establishes coverage. The listing excludes inaccessible suites, expired pools and pools that do not match a key filter. One unfinished pool is enough to disprove all-finished. " +
			"A consumed, drained pool with no waiting or leased attempts has no outstanding Scheduler work. Report canceled attempts separately: they are terminal but did not complete. Neither drained nor zero active leases alone proves completion or success. Consumed is lifecycle state, not passed results, including for comparison pools. Say all completed attempts passed only if result counts show that; without result evidence, leave passing unknown. " +
			"Attribute each finding and timestamp to the specific completed call and returned field; a pool's metrics observed_at does not timestamp a listing or another pool's data. Keep policies and muted-test details scoped to pools whose detail reads supplied them; readable pools do not establish an inaccessible pool's settings. Report which detail and metrics calls actually completed for each pool, distinguishing successful, failed and unqueried reads; do not summarize planned calls as completed. Separate observed counts from unknown execution history/cause and proposed checks; a snapshot of unfinished work does not prove a stall. Limit conclusions to Scheduler-managed attempts at observed_at, not unique tests or the whole build. Reads require read_test_pool, not read_suites; read_builds/read_pipelines are needed only for separate discovery calls.",
	},
	{
		toolsets: []string{toolsets.ToolsetBuilds, toolsets.ToolsetRetries},
		tools:    []string{"list_jobs", "get_job"},
		text:     "Job state \"broken\" means the pipeline configuration decided, when the job was created, that it would not run: an `if` condition or `branches` filter did not match, `parallelism` was 0, or the step was marked `skip`. Broken is never caused by another job failing, never fails a build, and is normal in passing builds. Jobs stopped by a failed dependency are `waiting_failed`, `blocked_failed` or `unblocked_failed` instead; those appear only in builds that actually failed and are consequences of an upstream failure, not root causes. None of these four states ran, so they have no logs. `failed` = ran and exited non-zero; `skipped` = an external factor (e.g. a newer build superseded it). To explain a red build, investigate only `failed`, `timed_out`, `expired` jobs that are not `soft_failed`, as well as `running` jobs that have non-zero `promised_exit_status`.",
	},
	{
		toolsets: []string{toolsets.ToolsetBuilds, toolsets.ToolsetInvestigations, toolsets.ToolsetRetries},
		tools:    []string{"list_jobs", "get_build_failure_summary", "compare_builds"},
		text:     "Soft failures: a job with `soft_failed` true actually ran and exited unsuccessfully, but the step's `soft_fail` setting allowed that exit status, so the failure did not block the build. `soft_fail` may allow every non-zero exit or only listed `exit_status` values, so the same step can still fail the build with another status. Identify soft failures by the `soft_failed` field, not by step names (e.g. a security audit) or by a non-zero `exit_status` alone. Describe them as non-blocking, allowed failures, never as passing and never as proof the problem is harmless. When explaining a red build, prioritize the blocking failures; do not read logs, retry, or propose fixes for soft-failed jobs unless the user asks about them or evidence connects them to the reported problem. Non-blocking does not mean irrelevant: a soft-failed step still ran, can still be a dependency of later steps, and still contributes to build duration.",
	},
	{
		toolsets: []string{toolsets.ToolsetBuilds, toolsets.ToolsetRetries},
		tools:    []string{"list_jobs", "get_job"},
		text:     "Job output links: Job summaries expose a step ID as step_id; full job responses expose it as step.id. To link directly to that job's output, use https://buildkite.com/{org_slug}/{pipeline_slug}/builds/{build_number}/list?sid={step_id}&tab=output.",
	},
	{
		toolsets: []string{toolsets.ToolsetBuilds, toolsets.ToolsetRetries},
		tools:    []string{"get_job_concurrency"},
		text:     "Job concurrency: use get_job_concurrency for a job's concurrency group, target limit, stored state, and jobs ahead of a limited target. Read a bounded set of active jobs ahead, then leave out jobs the caller's token cannot access. Return the rest without reading further to replace omitted jobs. Preserve jobs_ahead items, order, scope, and notice. Non-limited targets retain configuration with empty items. Submission order is not execution order. This is not a complete list of jobs holding up this job because of concurrency limits; an empty list does not establish that there are no blockers. Do not infer queue position, free capacity, or a scheduling cause. First-returned-row-only current_state_since preserves UI behavior.",
	},
	{
		toolsets: []string{toolsets.ToolsetBuilds, toolsets.ToolsetRetries},
		tools:    []string{"list_builds"},
		text:     "Build selection after a push: resolve the pushed commit's full SHA and call list_builds with pipeline_slug and commit. Do not assume the newest build on the branch is for that push. Webhook-created builds may not appear immediately; if no exact commit match is returned, retry before concluding no build exists. Once found, use its build number with wait_for_build.",
	},
	{
		toolsets: []string{toolsets.ToolsetBuilds},
		tools:    []string{"list_step_uploads", "get_step_upload"},
		text:     "Dynamic pipeline uploads: steps added at runtime via `buildkite-agent pipeline upload` do not appear in the pipeline's static configuration. To inspect what was dynamically uploaded, call list_step_uploads (returns each upload's state, source_job_id, created_jobs_count, and rejection details), then get_step_upload with an upload_uuid to read its dynamic pipeline definition YAML (definition_yaml field). Large definitions are omitted from get_step_upload. Step-upload data is only available while the build is within its maximum lifetime (~30 days).",
	},
	{
		toolsets: []string{toolsets.ToolsetLogs, toolsets.ToolsetRetries},
		tools:    []string{"tail_logs", "search_logs", "read_logs"},
		text:     "Log investigation order: start with tail_logs to see recent output (cheapest, catches most failures), then search_logs with a pattern and limit for targeted investigation, and only use read_logs with seek and limit for deep sequential inspection. Avoid calling read_logs without a limit on large logs.",
	},
	{
		toolsets:  []string{toolsets.ToolsetAnnotations},
		writeOnly: true,
		text:      "Annotation scope: when creating an annotation with scope \"job\", job_id is required. If job_id is provided but scope is left as the default \"build\", the job_id is silently ignored.",
	},
}

// BuildkiteServerInstructions builds the instructions sent to MCP clients
// describing how to use this server's tools, including only the paragraphs
// relevant to enabledToolsets, readOnly mode and any additional options.
// Exported so other services embedding or re-implementing Buildkite MCP tools
// (e.g. custom/internal MCP servers) can reuse the same guidance.
func BuildkiteServerInstructions(enabledToolsets []string, readOnly bool, opts ...ToolsetOption) string {
	cfg := &ToolsetConfig{EnabledToolsets: enabledToolsets, ReadOnly: readOnly}
	for _, opt := range opts {
		opt(cfg)
	}
	return buildkiteServerInstructions(cfg)
}

func buildkiteServerInstructions(cfg *ToolsetConfig) string {
	var available map[string]bool
	if len(cfg.DisabledToolsets) > 0 || cfg.MinimumAccess {
		registry := toolsets.NewToolsetRegistry()
		registry.RegisterToolsets(toolsets.CreateBuiltinToolsets())
		available = make(map[string]bool)
		for _, tool := range cfg.enabledTools(registry) {
			available[tool.Tool.Name] = true
		}
	}
	enabledToolsets := withoutToolsets(cfg.EnabledToolsets, cfg.DisabledToolsets)
	jobErrorTailEnabled := !cfg.MinimumAccess && toolsets.IsToolsetEnabled(enabledToolsets, toolsets.ToolsetProgramStatus)
	parts := make([]string, 0, len(instructionSections))
	for _, s := range instructionSections {
		if s.writeOnly && (cfg.ReadOnly || cfg.MinimumAccess) {
			continue
		}
		if available != nil && len(s.tools) > 0 && !slices.ContainsFunc(s.tools, func(name string) bool { return available[name] }) {
			continue
		}
		if len(s.toolsets) == 0 || slices.ContainsFunc(s.toolsets, func(name string) bool {
			return toolsets.IsToolsetEnabled(enabledToolsets, name)
		}) {
			part := s.text
			if suffix, ok := strings.CutPrefix(part, buildFailureSummaryIntro); ok && jobErrorTailEnabled {
				part = "Build failure investigation: for a whole build, start with get_build_failure_summary." + suffix
			}
			parts = append(parts, part)
		}
	}
	return strings.Join(parts, "\n\n")
}

// NewMCPServer creates a new MCP server with the given configuration
func NewMCPServer(version string, deps buildkite.ToolDependencies, opts ...ToolsetOption) *mcp.Server {
	cfg := &ToolsetConfig{
		EnabledToolsets: []string{"all"},
		ReadOnly:        false,
	}

	for _, opt := range opts {
		opt(cfg)
	}

	s := mcp.NewServer(&mcp.Implementation{
		Name:    "buildkite-mcp-server",
		Version: version,
	}, &mcp.ServerOptions{
		Instructions: buildkiteServerInstructions(cfg),
		// A non-nil empty Capabilities stops the SDK from advertising the
		// deprecated (as of MCP 2026-07-28) logging capability by default.
		// Tool, prompt, and resource capabilities are still inferred as they
		// are registered.
		Capabilities: &mcp.ServerCapabilities{},
	})

	log.Info().Str("version", version).Msg("Starting Buildkite MCP server")

	createToolsets := toolsets.CreateBuiltinToolsets
	if deps.RateLimitClient != nil {
		createToolsets = toolsets.CreateBuiltinToolsetsWithRateLimit
	}
	deps.FailureSummary.UICapabilities = registerTools(s, cfg, createToolsets())
	deps.FailureSummary.IncludeErrorRecords = deps.FailureSummary.UICapabilities["get_job_error_tail"]

	// Add middleware
	s.AddReceivingMiddleware(
		injectLoggerMiddleware(log.Logger),
		trace.NewMiddleware(),
		buildkite.InjectDepsMiddleware(deps),
		unauthorizedMiddleware(cfg.OnUnauthorized),
	)

	// Register prompts
	if !cfg.MinimumAccess {
		s.AddPrompt(&mcp.Prompt{
			Name:        "user_token_organization_prompt",
			Description: "When asked for detail of a user's pipelines start by looking up the user's token organization",
		}, buildkite.HandleUserTokenOrganizationPrompt)
	}

	reportIssuePrompt, reportIssueHandler := buildkite.NewReportIssuePrompt(version)
	s.AddPrompt(reportIssuePrompt, reportIssueHandler)

	// Register resource
	s.AddResource(&mcp.Resource{
		URI:         "buildkite://debug-logs-guide",
		Name:        "Debug Logs Guide",
		Description: "Comprehensive guide for debugging Buildkite build failures using logs",
	}, buildkite.HandleDebugLogsGuideResource)

	return s
}

// injectLoggerMiddleware returns middleware that injects a zerolog logger into the request context.
func injectLoggerMiddleware(logger zerolog.Logger) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			ctx = logger.WithContext(ctx)
			return next(ctx, method, req)
		}
	}
}

// RegisterTools registers tools from enabled toolsets onto the server
func RegisterTools(s *mcp.Server, cfg *ToolsetConfig) {
	registerTools(s, cfg, toolsets.CreateBuiltinToolsets())
}

func registerTools(s *mcp.Server, cfg *ToolsetConfig, sets map[string]toolsets.Toolset) map[string]bool {
	registry := toolsets.NewToolsetRegistry()
	registry.RegisterToolsets(sets)

	enabledTools := cfg.enabledTools(registry)

	capabilities := map[string]bool{"ask_to_fix": true}
	for _, toolDef := range enabledTools {
		toolDef.Register(s)
		switch toolDef.Tool.Name {
		case "retry_job", "tail_logs", "get_job_error_tail":
			capabilities[toolDef.Tool.Name] = true
		}
	}

	if len(cfg.DisabledToolsets) > 0 {
		// Ignore tools removed by disabling their own toolset; warn only when
		// exclusions also remove tools from other enabled toolsets.
		blocked := make(map[string]bool)
		for _, tool := range registry.GetEnabledTools(cfg.DisabledToolsets, false) {
			blocked[tool.Tool.Name] = true
		}
		var removedTools []string
		for _, tool := range registry.GetEnabledTools(withoutToolsets(cfg.EnabledToolsets, cfg.DisabledToolsets), cfg.ReadOnly) {
			if blocked[tool.Tool.Name] {
				removedTools = append(removedTools, tool.Tool.Name)
			}
		}
		if len(removedTools) > 0 {
			slices.Sort(removedTools)
			log.Warn().
				Strs("enabled_toolsets", cfg.EnabledToolsets).
				Strs("disabled_toolsets", cfg.DisabledToolsets).
				Strs("removed_tools", removedTools).
				Msg("Disabled toolsets removed tools from other enabled toolsets")
		}
	}

	if cfg.MinimumAccess {
		var removedTools []string
		removedScopes := make(map[string][]string)
		for _, tool := range registry.GetEnabledToolsWithExclusions(cfg.EnabledToolsets, cfg.ReadOnly, cfg.DisabledToolsets) {
			if !tool.IsMinimumAccess() {
				removedTools = append(removedTools, tool.Tool.Name)
				removedScopes[tool.Tool.Name] = tool.RequiredScopes
			}
		}
		if len(removedTools) > 0 {
			slices.Sort(removedTools)
			log.Warn().
				Strs("enabled_toolsets", cfg.EnabledToolsets).
				Bool("minimum_access", true).
				Bool("read_only", cfg.ReadOnly).
				Strs("removed_tools", removedTools).
				Interface("removed_tool_scopes", removedScopes).
				Msg("Minimum access removed tools requiring additional scopes or write access; exclusions take precedence")
		}
	}

	scopes := (toolsets.Toolset{Tools: enabledTools}).GetRequiredScopes()

	log.Info().
		Strs("enabled_toolsets", cfg.EnabledToolsets).
		Bool("read_only", cfg.ReadOnly).
		Bool("minimum_access", cfg.MinimumAccess).
		Int("tool_count", len(enabledTools)).
		Strs("required_scopes", scopes).
		Msg("Registered tools from toolsets")
	return capabilities
}
