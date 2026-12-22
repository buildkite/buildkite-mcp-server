package buildkite

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/buildkite/buildkite-mcp-server/pkg/trace"
	"github.com/buildkite/buildkite-mcp-server/pkg/utils"
	"github.com/buildkite/go-buildkite/v5"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/attribute"
)

const maxJobErrorTailBytes = 64 * 1024

type ProgramStatusClient interface {
	GetJobErrorTail(ctx context.Context, org, pipelineSlug, buildNumber, jobID string, bytes int) (json.RawMessage, *buildkite.Response, error)
}

// GetJobErrorTail implements ProgramStatusClient. The response stays raw JSON
// so fields added by the API reach the caller without an SDK change.
func (a *BuildkiteClientAdapter) GetJobErrorTail(ctx context.Context, org, pipelineSlug, buildNumber, jobID string, bytes int) (json.RawMessage, *buildkite.Response, error) {
	path := fmt.Sprintf("v2/organizations/%s/pipelines/%s/builds/%s/jobs/%s/program_statuses/error_tail",
		url.PathEscape(org), url.PathEscape(pipelineSlug), url.PathEscape(buildNumber), url.PathEscape(jobID))
	if bytes > 0 {
		path += "?" + url.Values{"bytes": {fmt.Sprint(bytes)}}.Encode()
	}

	req, err := a.NewRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, nil, err
	}

	var body json.RawMessage
	resp, err := a.Do(req, &body)
	if err != nil {
		return nil, resp, err
	}

	return body, resp, nil
}

// jobErrorTail is the endpoint's response. Its log is plain text, so it skips
// HTML filtering, as job diagnostics output does.
type jobErrorTail struct{ json.RawMessage }

type GetJobErrorTailArgs struct {
	ToolInput
	URL          string `json:"url,omitempty" jsonschema:"Browser URL on buildkite.com for a job or step; use instead of the build and ID fields"`
	OrgSlug      string `json:"org_slug,omitempty"`
	PipelineSlug string `json:"pipeline_slug,omitempty"`
	BuildNumber  string `json:"build_number,omitempty" jsonschema:"Sequential build number, not the build UUID"`
	JobID        string `json:"job_id,omitempty" jsonschema:"Job UUID, not the step UUID (step_id)"`
	StepID       string `json:"step_id,omitempty" jsonschema:"Step UUID from the browser URL's sid, not the step key; requires read_builds to list jobs"`
	Bytes        int    `json:"bytes,omitempty" jsonschema:"Maximum bytes of log text to return (1-65536, default 4096); the text keeps the last whole lines that fit. Raise it when log.start is \"limit\" and the cause isn't in the returned text"`
}

func resolveStepJob(ctx context.Context, client JobsClient, target jobURLTarget) (string, error) {
	if client == nil {
		return "", fmt.Errorf("step lookup isn't available on this server; pass a job URL or job_id instead")
	}
	options := &buildkite.JobsListOptions{StepKey: target.stepKey, IncludeRetriedJobs: new(true), PerPage: 100}
	var matches, failures []buildkite.Job
	previousAttempt := make(map[string]string)
	for {
		page, _, err := client.ListByBuild(ctx, url.PathEscape(target.org), url.PathEscape(target.pipeline), url.PathEscape(target.buildNumber), options)
		if err != nil {
			return "", err
		}
		for _, job := range page.Items {
			if target.stepKey != "" && job.StepKey != target.stepKey {
				continue
			}
			if target.stepID != "" && (job.Step == nil || !strings.EqualFold(job.Step.ID, target.stepID)) {
				continue
			}
			matches = append(matches, job)
			if job.State == "failed" || job.State == "timed_out" {
				failures = append(failures, job)
			}
			if job.RetriedInJobID != "" {
				previousAttempt[job.RetriedInJobID] = job.ID
			}
		}
		if page.Links.Next == "" {
			break
		}
		options, err = page.Links.Next.ToOptions()
		if err != nil {
			return "", fmt.Errorf("read next page of jobs: %w", err)
		}
		options.StepKey = target.stepKey
		options.IncludeRetriedJobs = new(true)
	}
	selector := fmt.Sprintf("step_id %q", target.stepID)
	if target.stepKey != "" {
		selector = fmt.Sprintf("step key %q", target.stepKey)
	}
	if len(matches) == 0 {
		return "", fmt.Errorf("no jobs found for %s in build %s", selector, target.buildNumber)
	}
	if len(failures) > 0 {
		matches = failures
	}

	// A more recent failure supersedes an older one only within its retry chain.
	superseded := make(map[string]bool)
	for _, job := range matches {
		for id := previousAttempt[job.ID]; id != "" && !superseded[id]; id = previousAttempt[id] {
			superseded[id] = true
		}
	}
	matches = slices.DeleteFunc(matches, func(job buildkite.Job) bool { return superseded[job.ID] })
	if len(matches) == 1 {
		return matches[0].ID, nil
	}
	labels := make([]string, 0, len(matches))
	for _, job := range matches {
		labels = append(labels, fmt.Sprintf("%s (%q)", job.ID, jobDisplayName(job)))
	}
	return "", fmt.Errorf("multiple jobs match %s; pass a job URL or specify job_id with org_slug, pipeline_slug, and build_number: %s", selector, strings.Join(labels, ", "))
}

func GetJobErrorTail() (mcp.Tool, mcp.ToolHandlerFor[GetJobErrorTailArgs, any], []string) {
	schema, err := jsonschema.For[GetJobErrorTailArgs](nil)
	if err != nil {
		panic(fmt.Sprintf("generate job error tail input schema: %v", err))
	}
	schema.Properties["bytes"].Minimum = new(1.0)
	schema.Properties["bytes"].Maximum = new(float64(maxJobErrorTailBytes))

	return mcp.Tool{
		Name: "get_job_error_tail",
		Description: `First call for "why did this job fail?" when you have a job URL or step URL. Pass url alone, or org_slug, pipeline_slug, and build_number with exactly one of job_id or step_id. ` +
			"For a finished job, returns the failing step's plain-text log trimmed to the reported failure and the program that reported it (record.app). " +
			"records lists all open failures in log order; record is the last one. Reports are what programs said about themselves, not verified root causes. " +
			"State error means the program failed; idle from buildkite-agent means its command or hook was canceled or timed out; blocked means a program was waiting on a person when canceled, and kind says what for (such as permission or question). " +
			"A record's message, when present, is the program's own short explanation. " +
			"Requires read_build_logs and, for step lookup, read_builds. Retry shortly if the log is being scanned. " +
			"record, records, and log are null if no failure was reported; the API returns not found if program status is disabled.",
		InputSchema: schema,
		Annotations: &mcp.ToolAnnotations{
			Title:        "Get Job Error Tail",
			ReadOnlyHint: true,
		},
	}, func(ctx context.Context, request *mcp.CallToolRequest, args GetJobErrorTailArgs) (*mcp.CallToolResult, any, error) {
		ctx, span := trace.Start(ctx, "buildkite.GetJobErrorTail")
		defer span.End()

		target := jobURLTarget{org: args.OrgSlug, pipeline: args.PipelineSlug, buildNumber: args.BuildNumber, jobID: args.JobID, stepID: args.StepID}
		if args.URL != "" {
			if target != (jobURLTarget{}) {
				return utils.NewToolResultError("pass url without org_slug, pipeline_slug, build_number, job_id, or step_id"), nil, nil
			}
			var err error
			target, err = parseJobURL(args.URL)
			if err != nil {
				return utils.NewToolResultError(err.Error()), nil, nil
			}
		} else if target.org == "" || target.pipeline == "" || target.buildNumber == "" || (target.jobID == "") == (target.stepID == "") {
			return utils.NewToolResultError("pass url, or pass org_slug, pipeline_slug, and build_number with exactly one of job_id or step_id"), nil, nil
		}
		// The registration check in pkg/toolsets does not see identifiers parsed
		// from url, and url.PathEscape does not stop a '/': go-buildkite decodes
		// the path again.
		identifiers := map[string]string{"org_slug": target.org, "pipeline_slug": target.pipeline, "build_number": target.buildNumber}
		if target.jobID != "" {
			identifiers["job_id"] = target.jobID
		}
		if errResult := validatePathIdentifiers(identifiers); errResult != nil {
			return errResult, nil, nil
		}

		deps := DepsFromContext(ctx)
		if deps.ProgramStatusClient == nil {
			return utils.NewToolResultError("get_job_error_tail isn't available on this server"), nil, nil
		}
		if target.stepID != "" || target.stepKey != "" {
			var err error
			target.jobID, err = resolveStepJob(ctx, deps.JobsClient, target)
			if err != nil {
				return handleBuildkiteError(err)
			}
		}

		span.SetAttributes(
			attribute.String("org_slug", target.org),
			attribute.String("pipeline_slug", target.pipeline),
			attribute.String("build_number", target.buildNumber),
			attribute.String("step_id", target.stepID),
			attribute.String("job_id", target.jobID),
			attribute.Int("bytes", args.Bytes),
		)

		body, _, err := deps.ProgramStatusClient.GetJobErrorTail(ctx, target.org, target.pipeline, target.buildNumber, target.jobID, args.Bytes)
		if err != nil {
			return handleBuildkiteError(err)
		}

		return mcpTextResult(span, jobErrorTail{body})
	}, []string{"read_build_logs"}
}
