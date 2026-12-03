package buildkite

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/buildkite/buildkite-mcp-server/pkg/trace"
	"github.com/buildkite/buildkite-mcp-server/pkg/utils"
	"github.com/buildkite/go-buildkite/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/attribute"
)

type JobsClient interface {
	ListByBuild(ctx context.Context, org string, pipeline string, buildNumber string, opt *buildkite.JobsListOptions) (buildkite.JobsList, *buildkite.Response, error)
	GetJob(ctx context.Context, org string, pipeline string, buildNumber string, jobID string) (buildkite.Job, *buildkite.Response, error)
	GetJobByOrg(ctx context.Context, org string, jobID string) (buildkite.Job, *buildkite.Response, error)
	GetJobConcurrencyByOrg(ctx context.Context, org string, jobID string) (buildkite.JobConcurrency, *buildkite.Response, error)
	GetJobDiagnosticsByOrg(ctx context.Context, org string, jobID string, opt *buildkite.JobDiagnosticsOptions) (buildkite.JobDiagnostics, *buildkite.Response, error)
	UnblockJob(ctx context.Context, org string, pipeline string, buildNumber string, jobID string, opt *buildkite.JobUnblockOptions) (buildkite.Job, *buildkite.Response, error)
	RetryJob(ctx context.Context, org string, pipeline string, buildNumber string, jobID string) (buildkite.Job, *buildkite.Response, error)
	GetJobEnvironmentVariables(ctx context.Context, org string, pipeline string, buildNumber string, jobID string) (buildkite.JobEnvs, *buildkite.Response, error)
	CancelJob(ctx context.Context, org string, pipeline string, buildNumber string, jobID string) (buildkite.Job, *buildkite.Response, error)
	CancelJobByOrg(ctx context.Context, org string, jobID string) (buildkite.Job, *buildkite.Response, error)
}

func redactUnusedJobFields(job *buildkite.Job) {
	job.WebURL = ""       // not useful in MCP
	job.RawLogsURL = ""   // provided by another tool
	job.ArtifactsURL = "" // provided by another tool
	job.LogsURL = ""      // deprecated
	job.GraphQLID = ""    // random id not useful in the MCP
}

// ListJobsArgs struct for typed parameters
type ListJobsArgs struct {
	ToolInput
	OrgSlug            string `json:"org_slug"`
	PipelineSlug       string `json:"pipeline_slug"`
	BuildNumber        string `json:"build_number"`
	State              string `json:"state,omitempty" jsonschema:"Filter jobs by state. Comma-separated for multiple states (e.g., 'passed,failed,running')"`
	StepKey            string `json:"step_key,omitempty" jsonschema:"Filter jobs by step key. Includes all parallel jobs for the step"`
	GroupKey           string `json:"group_key,omitempty" jsonschema:"Filter jobs by group key. Includes all jobs in the group"`
	DetailLevel        string `json:"detail_level,omitempty" jsonschema:"Response detail level: 'summary' (default), 'detailed', or 'full'"`
	IncludeRetriedJobs *bool  `json:"include_retried_jobs,omitempty" jsonschema:"Include retried jobs in the response. Defaults to true on the server when omitted"`
	PerPage            int    `json:"per_page,omitempty" jsonschema:"Results per page for cursor pagination (min 1, max 100, default 30)"`
	After              string `json:"after,omitempty" jsonschema:"Cursor for the next page. Take this from the 'links.next' URL of a previous response. Mutually exclusive with 'before'"`
	Before             string `json:"before,omitempty" jsonschema:"Cursor for the previous page. Take this from a previous response. Mutually exclusive with 'after'"`
	IncludeAgent       bool   `json:"include_agent,omitempty" jsonschema:"Include full agent details at the detailed and full levels. When false (default), detailed and full responses include only agent.id"`
}

// JobSummary contains the fields normally needed to identify a build failure.
type JobSummary struct {
	ID                  string                    `json:"id"`
	Name                string                    `json:"name"`
	State               string                    `json:"state"`
	Command             string                    `json:"command"`
	ExitStatus          *int                      `json:"exit_status"`
	SoftFailed          bool                      `json:"soft_failed,omitempty"`
	SignalReason        string                    `json:"signal_reason,omitempty"`
	BrokenReason        string                    `json:"broken_reason,omitempty"`
	TriggerFailedReason string                    `json:"trigger_failed_reason,omitempty"`
	StepKey             string                    `json:"step_key,omitempty"`
	StepID              string                    `json:"step_id,omitempty"`
	RetriesCount        int                       `json:"retries_count,omitempty"`
	RetrySource         *buildkite.JobRetrySource `json:"retry_source,omitempty"`
}

// JobDetail adds actionable job metadata while excluding repeated build,
// cluster, queue, and log URLs from the SDK response.
type JobDetail struct {
	JobSummary
	Type               string               `json:"type,omitempty"`
	Label              string               `json:"label,omitempty"`
	GroupKey           string               `json:"group_key,omitempty"`
	Signal             string               `json:"signal,omitempty"`
	CreatedAt          *buildkite.Timestamp `json:"created_at,omitempty"`
	StartedAt          *buildkite.Timestamp `json:"started_at,omitempty"`
	FinishedAt         *buildkite.Timestamp `json:"finished_at,omitempty"`
	Agent              *buildkite.Agent     `json:"agent,omitempty"`
	Retried            bool                 `json:"retried,omitempty"`
	RetriedInJobID     string               `json:"retried_in_job_id,omitempty"`
	Unblockable        bool                 `json:"unblockable,omitempty"`
	ParallelGroupIndex *int                 `json:"parallel_group_index,omitempty"`
	ParallelGroupTotal *int                 `json:"parallel_group_total,omitempty"`
}

type JobListResult[T any] struct {
	Items []T                     `json:"items"`
	Links buildkite.JobsListLinks `json:"links"`
}

func jobDisplayName(job buildkite.Job) string {
	if job.Name != "" {
		return job.Name
	}
	// Manual jobs expose their display name as label rather than name.
	return job.Label
}

func summarizeJob(job buildkite.Job) JobSummary {
	var stepID string
	if job.Step != nil {
		stepID = job.Step.ID
	}

	return JobSummary{
		ID:                  job.ID,
		Name:                jobDisplayName(job),
		State:               job.State,
		Command:             job.Command,
		ExitStatus:          job.ExitStatus,
		SoftFailed:          job.SoftFailed,
		SignalReason:        job.SignalReason,
		BrokenReason:        job.BrokenReason,
		TriggerFailedReason: job.TriggerFailedReason,
		StepKey:             job.StepKey,
		StepID:              stepID,
		RetriesCount:        job.RetriesCount,
		RetrySource:         job.RetrySource,
	}
}

func detailJob(job buildkite.Job) JobDetail {
	var agent *buildkite.Agent
	if job.Agent.ID != "" {
		agent = &job.Agent
	}

	return JobDetail{
		JobSummary:         summarizeJob(job),
		Type:               job.Type,
		Label:              job.Label,
		GroupKey:           job.GroupKey,
		Signal:             job.Signal,
		CreatedAt:          job.CreatedAt,
		StartedAt:          job.StartedAt,
		FinishedAt:         job.FinishedAt,
		Agent:              agent,
		Retried:            job.Retried,
		RetriedInJobID:     job.RetriedInJobID,
		Unblockable:        job.Unblockable,
		ParallelGroupIndex: job.ParallelGroupIndex,
		ParallelGroupTotal: job.ParallelGroupTotal,
	}
}

func createJobListResult[T any](jobs buildkite.JobsList, converter func(buildkite.Job) T) JobListResult[T] {
	items := make([]T, len(jobs.Items))
	for i, job := range jobs.Items {
		items[i] = converter(job)
	}

	return JobListResult[T]{Items: items, Links: jobs.Links}
}

func ListJobs() (mcp.Tool, mcp.ToolHandlerFor[ListJobsArgs, any], []string) {
	return mcp.Tool{
			Name:        "list_jobs",
			Description: "List jobs for a Buildkite build, returning an actionable summary by default. For CI failure diagnosis, use state='failed,timed_out,expired' to avoid returning successful jobs, and investigate jobs without soft_failed first: soft_failed true means the job ran and failed but soft_fail allowed its exit status, so it did not block the build. Broken jobs never ran because pipeline configuration excluded them; they are not failures. Use detail_level='detailed' for execution metadata or 'full' for the existing full MCP job response. Returns 'items' and cursor pagination 'links'",
			Annotations: &mcp.ToolAnnotations{
				Title:        "List Jobs",
				ReadOnlyHint: true,
			},
		},
		func(ctx context.Context, request *mcp.CallToolRequest, args ListJobsArgs) (*mcp.CallToolResult, any, error) {
			ctx, span := trace.Start(ctx, "buildkite.ListJobs")
			defer span.End()

			if args.DetailLevel == "" {
				args.DetailLevel = "summary"
			}
			switch args.DetailLevel {
			case "summary", "detailed", "full":
			default:
				return utils.NewToolResultError("detail_level must be 'summary', 'detailed', or 'full'"), nil, nil
			}

			span.SetAttributes(
				attribute.String("org_slug", args.OrgSlug),
				attribute.String("pipeline_slug", args.PipelineSlug),
				attribute.String("build_number", args.BuildNumber),
				attribute.String("state", args.State),
				attribute.String("step_key", args.StepKey),
				attribute.String("group_key", args.GroupKey),
				attribute.String("detail_level", args.DetailLevel),
				attribute.Int("per_page", args.PerPage),
			)

			if args.After != "" && args.Before != "" {
				return utils.NewToolResultError("'after' and 'before' are mutually exclusive; provide at most one"), nil, nil
			}
			if errResult := validateJobIdentifiers(map[string]string{"org_slug": args.OrgSlug, "pipeline_slug": args.PipelineSlug, "build_number": args.BuildNumber}); errResult != nil {
				return errResult, nil, nil
			}

			options := &buildkite.JobsListOptions{
				IncludeRetriedJobs: args.IncludeRetriedJobs,
				StepKey:            args.StepKey,
				GroupKey:           args.GroupKey,
				PerPage:            args.PerPage,
				After:              args.After,
				Before:             args.Before,
			}

			if args.State != "" {
				states := strings.Split(args.State, ",")
				jobStates := make([]string, len(states))
				for i, state := range states {
					jobStates[i] = strings.TrimSpace(state)
				}
				options.State = jobStates
			}

			deps := DepsFromContext(ctx)
			jobs, _, err := deps.JobsClient.ListByBuild(ctx, args.OrgSlug, args.PipelineSlug, args.BuildNumber, options)
			if err != nil {
				return handleBuildkiteError(err)
			}

			if args.DetailLevel != "summary" && !args.IncludeAgent && len(jobs.Items) > 0 {
				for i := range jobs.Items {
					jobs.Items[i].Agent = buildkite.Agent{
						ID: jobs.Items[i].Agent.ID,
					}
				}
			}

			var result any
			switch args.DetailLevel {
			case "summary":
				result = createJobListResult(jobs, summarizeJob)
			case "detailed":
				result = createJobListResult(jobs, detailJob)
			default: // full
				for i := range jobs.Items {
					redactUnusedJobFields(&jobs.Items[i])
				}
				result = jobs
			}

			span.SetAttributes(attribute.Int("item_count", len(jobs.Items)))

			return mcpTextResult(span, &result)
		}, []string{"read_builds"}
}

// GetJobArgs struct for typed parameters
type GetJobArgs struct {
	ToolInput
	OrgSlug      string `json:"org_slug"`
	JobID        string `json:"job_id"`
	PipelineSlug string `json:"pipeline_slug,omitempty" jsonschema:"Pipeline slug. Provide together with 'build_number' for a build-scoped lookup. Omit both to look up the job by organization and job ID alone"`
	BuildNumber  string `json:"build_number,omitempty" jsonschema:"Build number. Provide together with 'pipeline_slug' for a build-scoped lookup. Omit both to look up the job by organization and job ID alone"`
	IncludeAgent bool   `json:"include_agent,omitempty" jsonschema:"Include full agent details in job objects. When false (default), only agent.id is included"`
}

func GetJob() (mcp.Tool, mcp.ToolHandlerFor[GetJobArgs, any], []string) {
	return mcp.Tool{
			Name:        "get_job",
			Description: "Get a single job by its UUID. Provide 'pipeline_slug' and 'build_number' for a build-scoped lookup, or omit both to look the job up by organization and job ID alone",
			Annotations: &mcp.ToolAnnotations{
				Title:        "Get Job",
				ReadOnlyHint: true,
			},
		},
		func(ctx context.Context, request *mcp.CallToolRequest, args GetJobArgs) (*mcp.CallToolResult, any, error) {
			ctx, span := trace.Start(ctx, "buildkite.GetJob")
			defer span.End()

			span.SetAttributes(
				attribute.String("org_slug", args.OrgSlug),
				attribute.String("pipeline_slug", args.PipelineSlug),
				attribute.String("build_number", args.BuildNumber),
				attribute.String("job_id", args.JobID),
			)

			// Require both build-scoping fields together, or neither.
			if (args.PipelineSlug == "") != (args.BuildNumber == "") {
				return utils.NewToolResultError("provide both 'pipeline_slug' and 'build_number' for a build-scoped lookup, or omit both"), nil, nil
			}
			identifiers := map[string]string{"org_slug": args.OrgSlug, "job_id": args.JobID}
			if args.PipelineSlug != "" {
				identifiers["pipeline_slug"] = args.PipelineSlug
				identifiers["build_number"] = args.BuildNumber
			}
			if errResult := validateJobIdentifiers(identifiers); errResult != nil {
				return errResult, nil, nil
			}

			deps := DepsFromContext(ctx)
			var job buildkite.Job
			var err error
			if args.PipelineSlug != "" {
				job, _, err = deps.JobsClient.GetJob(ctx, args.OrgSlug, args.PipelineSlug, args.BuildNumber, args.JobID)
			} else {
				job, _, err = deps.JobsClient.GetJobByOrg(ctx, args.OrgSlug, args.JobID)
			}
			if err != nil {
				return handleBuildkiteError(err)
			}

			redactUnusedJobFields(&job)

			if !args.IncludeAgent {
				job.Agent = buildkite.Agent{
					ID: job.Agent.ID,
				}
			}

			return mcpTextResult(span, &job)
		}, []string{"read_builds"}
}

type GetJobConcurrencyArgs struct {
	ToolInput
	OrgSlug string `json:"org_slug"`
	JobID   string `json:"job_id"`
}

func GetJobConcurrency() (mcp.Tool, mcp.ToolHandlerFor[GetJobConcurrencyArgs, any], []string) {
	return mcp.Tool{
			Name:        "get_job_concurrency",
			Description: "Get concurrency configuration and stored state for a job UUID, plus visible jobs from a bounded set of active predecessors of a limited target in submission order. Not a complete blocker list or an execution-order guarantee; empty items do not establish that there are no blockers",
			Annotations: &mcp.ToolAnnotations{
				Title:        "Get Job Concurrency",
				ReadOnlyHint: true,
			},
		},
		func(ctx context.Context, request *mcp.CallToolRequest, args GetJobConcurrencyArgs) (*mcp.CallToolResult, any, error) {
			ctx, span := trace.Start(ctx, "buildkite.GetJobConcurrency")
			defer span.End()

			span.SetAttributes(
				attribute.String("org_slug", args.OrgSlug),
				attribute.String("job_id", args.JobID),
			)
			if errResult := validateJobIdentifiers(map[string]string{"org_slug": args.OrgSlug, "job_id": args.JobID}); errResult != nil {
				return errResult, nil, nil
			}

			deps := DepsFromContext(ctx)
			concurrency, _, err := deps.JobsClient.GetJobConcurrencyByOrg(ctx, args.OrgSlug, args.JobID)
			if err != nil {
				return handleBuildkiteError(err)
			}

			return mcpTextResult(span, &concurrency)
		}, []string{"read_builds"}
}

type GetJobDiagnosticsArgs struct {
	ToolInput
	OrgSlug string `json:"org_slug"`
	JobID   string `json:"job_id" jsonschema:"Job UUID, available from list_jobs or get_job"`
	Include string `json:"include,omitempty" jsonschema:"Comma-separated: auto, dependencies, events, insights, guidance. Omit to leave optional reads and guidance off. auto selects evidence based on the job and availability; explicit evidence includes can extend it. guidance adds findings from returned evidence without extra reads. Availability depends on permissions and feature flags."`
}

func GetJobDiagnostics() (mcp.Tool, mcp.ToolHandlerFor[GetJobDiagnosticsArgs, any], []string) {
	return mcp.Tool{
			Name:        "get_job_diagnostics",
			Description: "Get diagnostic evidence for a job UUID: lifecycle, timings, retry policy, concurrency and capacity requirements, with optional dependency expansion, recorded events, queue insights and server-provided findings and leads. Read each section's limitations and each finding's evidence, limits and next_check. Empty findings do not establish that the job is healthy. Null means evidence was not obtained, not an empty result. Context is current, not historical; queue insights do not establish why this job waited. Requires the Job Diagnostics feature enabled for the organization.",
			Annotations: &mcp.ToolAnnotations{
				Title:        "Get Job Diagnostics",
				ReadOnlyHint: true,
			},
		},
		func(ctx context.Context, request *mcp.CallToolRequest, args GetJobDiagnosticsArgs) (*mcp.CallToolResult, any, error) {
			ctx, span := trace.Start(ctx, "buildkite.GetJobDiagnostics")
			defer span.End()

			span.SetAttributes(
				attribute.String("org_slug", args.OrgSlug),
				attribute.String("job_id", args.JobID),
				attribute.String("include", args.Include),
			)
			if errResult := validateJobIdentifiers(map[string]string{"org_slug": args.OrgSlug, "job_id": args.JobID}); errResult != nil {
				return errResult, nil, nil
			}

			deps := DepsFromContext(ctx)
			diagnostics, _, err := deps.JobsClient.GetJobDiagnosticsByOrg(ctx, args.OrgSlug, args.JobID, &buildkite.JobDiagnosticsOptions{
				Include: args.Include,
			})
			if err != nil {
				return handleBuildkiteError(err)
			}

			return mcpTextResult(span, &diagnostics)
		}, []string{"read_builds"}
}

// GetJobLogsArgs struct for typed parameters
type GetJobLogsArgs struct {
	OrgSlug      string `json:"org_slug"`
	PipelineSlug string `json:"pipeline_slug"`
	BuildNumber  string `json:"build_number"`
	JobUUID      string `json:"job_uuid"`
}

// UnblockJobArgs struct for typed parameters
type UnblockJobArgs struct {
	ToolInput
	OrgSlug      string            `json:"org_slug"`
	PipelineSlug string            `json:"pipeline_slug"`
	BuildNumber  string            `json:"build_number"`
	JobID        string            `json:"job_id"`
	Fields       map[string]string `json:"fields,omitempty" jsonschema:"JSON object containing string values for block step fields"`
}

func UnblockJob() (mcp.Tool, mcp.ToolHandlerFor[UnblockJobArgs, any], []string) {
	return mcp.Tool{
			Name:        "unblock_job",
			Description: "Unblock a blocked job in a Buildkite build to allow it to continue execution",
			Annotations: &mcp.ToolAnnotations{
				Title:           "Unblock Job",
				DestructiveHint: boolPtr(true),
			},
		},
		func(ctx context.Context, request *mcp.CallToolRequest, args UnblockJobArgs) (*mcp.CallToolResult, any, error) {
			ctx, span := trace.Start(ctx, "buildkite.UnblockJob")
			defer span.End()

			span.SetAttributes(
				attribute.String("org_slug", args.OrgSlug),
				attribute.String("pipeline_slug", args.PipelineSlug),
				attribute.String("build_number", args.BuildNumber),
				attribute.String("job_id", args.JobID),
			)
			if errResult := validateJobIdentifiers(map[string]string{"org_slug": args.OrgSlug, "pipeline_slug": args.PipelineSlug, "build_number": args.BuildNumber, "job_id": args.JobID}); errResult != nil {
				return errResult, nil, nil
			}

			// Prepare unblock options
			unblockOptions := buildkite.JobUnblockOptions{}
			if len(args.Fields) > 0 {
				unblockOptions.Fields = args.Fields
			}

			// Unblock the job
			deps := DepsFromContext(ctx)
			job, _, err := deps.JobsClient.UnblockJob(ctx, args.OrgSlug, args.PipelineSlug, args.BuildNumber, args.JobID, &unblockOptions)
			if err != nil {
				return handleBuildkiteError(err)
			}

			return mcpTextResult(span, &job)
		}, []string{"write_builds"}
}

// RetryJobArgs struct for typed parameters
type RetryJobArgs struct {
	ToolInput
	OrgSlug      string `json:"org_slug"`
	PipelineSlug string `json:"pipeline_slug"`
	BuildNumber  string `json:"build_number"`
	JobID        string `json:"job_id"`
}

func RetryJob() (mcp.Tool, mcp.ToolHandlerFor[RetryJobArgs, any], []string) {
	return mcp.Tool{
			Name:        "retry_job",
			Description: "Retry a specific failed or timed out job in a Buildkite build",
			Annotations: &mcp.ToolAnnotations{
				Title:           "Retry Job",
				DestructiveHint: boolPtr(true),
			},
		},
		func(ctx context.Context, request *mcp.CallToolRequest, args RetryJobArgs) (*mcp.CallToolResult, any, error) {
			ctx, span := trace.Start(ctx, "buildkite.RetryJob")
			defer span.End()

			span.SetAttributes(
				attribute.String("org_slug", args.OrgSlug),
				attribute.String("pipeline_slug", args.PipelineSlug),
				attribute.String("build_number", args.BuildNumber),
				attribute.String("job_id", args.JobID),
			)
			if errResult := validateJobIdentifiers(map[string]string{"org_slug": args.OrgSlug, "pipeline_slug": args.PipelineSlug, "build_number": args.BuildNumber, "job_id": args.JobID}); errResult != nil {
				return errResult, nil, nil
			}

			deps := DepsFromContext(ctx)
			job, _, err := deps.JobsClient.RetryJob(ctx, args.OrgSlug, args.PipelineSlug, args.BuildNumber, args.JobID)
			if err != nil {
				return handleBuildkiteError(err)
			}

			return mcpTextResult(span, &job)
		}, []string{"retry_builds"}
}

var jobIdentifierPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// validateJobIdentifiers checks path identifiers keyed by argument name, such
// as "org_slug". go-buildkite parses formatted paths as URLs, so delimiters
// and dot segments in an identifier can redirect a job request to another API
// endpoint.
func validateJobIdentifiers(identifiers map[string]string) *mcp.CallToolResult {
	// Sort so the error names the same argument on every call.
	for _, name := range slices.Sorted(maps.Keys(identifiers)) {
		value := identifiers[name]
		if !jobIdentifierPattern.MatchString(value) || value == "." || value == ".." {
			return utils.NewToolResultError(fmt.Sprintf("'%s' may contain only letters, digits, '-', '_' and '.', and must not be '.' or '..'; got %q", name, value))
		}
	}
	return nil
}

// CancelJobArgs struct for typed parameters
type CancelJobArgs struct {
	ToolInput
	OrgSlug      string `json:"org_slug"`
	JobID        string `json:"job_id"`
	PipelineSlug string `json:"pipeline_slug,omitempty" jsonschema:"Pipeline slug. Provide together with 'build_number' to cancel through the build-scoped endpoint. Omit both to cancel by organization and job ID alone"`
	BuildNumber  string `json:"build_number,omitempty" jsonschema:"Build number. Provide together with 'pipeline_slug' to cancel through the build-scoped endpoint. Omit both to cancel by organization and job ID alone"`
}

func CancelJob() (mcp.Tool, mcp.ToolHandlerFor[CancelJobArgs, any], []string) {
	return mcp.Tool{
			Name:        "cancel_job",
			Description: "Cancel a single command job without canceling the rest of its build; use cancel_build to cancel a whole build. Only command jobs that are scheduled, reserved, assigned, accepted, or running can be canceled. A job that has not started becomes 'canceled'; a running job becomes 'canceling' until its agent stops it. Returns the updated job",
			Annotations: &mcp.ToolAnnotations{
				Title:           "Cancel Job",
				DestructiveHint: boolPtr(true),
			},
		},
		func(ctx context.Context, request *mcp.CallToolRequest, args CancelJobArgs) (*mcp.CallToolResult, any, error) {
			ctx, span := trace.Start(ctx, "buildkite.CancelJob")
			defer span.End()

			span.SetAttributes(
				attribute.String("org_slug", args.OrgSlug),
				attribute.String("pipeline_slug", args.PipelineSlug),
				attribute.String("build_number", args.BuildNumber),
				attribute.String("job_id", args.JobID),
			)

			if (args.PipelineSlug == "") != (args.BuildNumber == "") {
				return utils.NewToolResultError("provide both 'pipeline_slug' and 'build_number' for a build-scoped cancel, or omit both"), nil, nil
			}
			identifiers := map[string]string{"org_slug": args.OrgSlug, "job_id": args.JobID}
			if args.PipelineSlug != "" {
				identifiers["pipeline_slug"] = args.PipelineSlug
				identifiers["build_number"] = args.BuildNumber
			}
			if errResult := validateJobIdentifiers(identifiers); errResult != nil {
				return errResult, nil, nil
			}

			deps := DepsFromContext(ctx)
			var job buildkite.Job
			var err error
			if args.PipelineSlug != "" {
				job, _, err = deps.JobsClient.CancelJob(ctx, args.OrgSlug, args.PipelineSlug, args.BuildNumber, args.JobID)
			} else {
				job, _, err = deps.JobsClient.CancelJobByOrg(ctx, args.OrgSlug, args.JobID)
			}
			if err != nil {
				return handleBuildkiteError(err)
			}

			redactUnusedJobFields(&job)
			job.Agent = buildkite.Agent{ID: job.Agent.ID}

			return mcpTextResult(span, &job)
		}, []string{"write_builds"}
}

// GetJobEnvironmentVariablesArgs struct for typed parameters
type GetJobEnvironmentVariablesArgs struct {
	ToolInput
	OrgSlug      string `json:"org_slug"`
	PipelineSlug string `json:"pipeline_slug"`
	BuildNumber  string `json:"build_number"`
	JobID        string `json:"job_id"`
}

func GetJobEnvironmentVariables() (mcp.Tool, mcp.ToolHandlerFor[GetJobEnvironmentVariablesArgs, any], []string) {
	return mcp.Tool{
			Name:        "get_job_env",
			Description: "Get the environment variables for a specific job in a Buildkite build",
			Annotations: &mcp.ToolAnnotations{
				Title:        "Get Job Environment Variables",
				ReadOnlyHint: true,
			},
		},
		func(ctx context.Context, request *mcp.CallToolRequest, args GetJobEnvironmentVariablesArgs) (*mcp.CallToolResult, any, error) {
			ctx, span := trace.Start(ctx, "buildkite.GetJobEnvironmentVariables")
			defer span.End()

			span.SetAttributes(
				attribute.String("org_slug", args.OrgSlug),
				attribute.String("pipeline_slug", args.PipelineSlug),
				attribute.String("build_number", args.BuildNumber),
				attribute.String("job_id", args.JobID),
			)
			if errResult := validateJobIdentifiers(map[string]string{"org_slug": args.OrgSlug, "pipeline_slug": args.PipelineSlug, "build_number": args.BuildNumber, "job_id": args.JobID}); errResult != nil {
				return errResult, nil, nil
			}

			deps := DepsFromContext(ctx)
			jobEnvs, _, err := deps.JobsClient.GetJobEnvironmentVariables(ctx, args.OrgSlug, args.PipelineSlug, args.BuildNumber, args.JobID)
			if err != nil {
				return handleBuildkiteError(err)
			}

			return mcpTextResult(span, &jobEnvs)
		}, []string{"read_job_env"}
}
