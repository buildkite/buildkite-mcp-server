package buildkite

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/buildkite/go-buildkite/v5"
	"github.com/stretchr/testify/require"
)

func TestGetBuildFailureSummaryOmitsBrokenJobsAtLimit(t *testing.T) {
	buildsClient := &MockBuildsClient{
		GetFunc: func(context.Context, string, string, string, *buildkite.BuildGetOptions) (buildkite.Build, *buildkite.Response, error) {
			return buildkite.Build{Number: 1, State: "failed"}, &buildkite.Response{}, nil
		},
	}
	var calls []string
	jobsClient := &MockJobsClient{
		ListByBuildFunc: func(_ context.Context, _, _, _ string, options *buildkite.JobsListOptions) (buildkite.JobsList, *buildkite.Response, error) {
			calls = append(calls, options.State[0])
			switch options.State[0] {
			case "failed":
				require.Equal(t, 3, options.PerPage)
				return buildkite.JobsList{Items: []buildkite.Job{{ID: "failed", State: "failed"}}}, &buildkite.Response{}, nil
			case "canceled":
				require.Equal(t, 2, options.PerPage)
				return buildkite.JobsList{}, &buildkite.Response{}, nil
			case "waiting_failed":
				require.Equal(t, []string{"waiting_failed", "blocked_failed", "unblocked_failed"}, options.State)
				require.Equal(t, 2, options.PerPage)
				return buildkite.JobsList{Items: []buildkite.Job{{ID: "verify", State: "waiting_failed"}}}, &buildkite.Response{}, nil
			default:
				return buildkite.JobsList{}, nil, fmt.Errorf("unexpected job states: %v", options.State)
			}
		},
	}
	include := false
	ctx := ContextWithDeps(context.Background(), ToolDependencies{BuildsClient: buildsClient, JobsClient: jobsClient})

	_, handler, _ := GetBuildFailureSummary()
	callResult, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), GetBuildFailureSummaryArgs{
		OrgSlug: "org", PipelineSlug: "pipeline", BuildNumber: "1", MaxJobs: 2,
		IncludeLogs: &include, IncludeAnnotations: &include, IncludeFailedTests: &include,
		IncludeNeverRanJobs: new(true),
	})
	require.NoError(t, err)

	require.Equal(t, []string{"failed", "canceled", "waiting_failed"}, calls)

	text := getTextResult(t, callResult).Text
	var summary BuildFailureSummary
	require.NoError(t, json.Unmarshal([]byte(text), &summary))
	require.Equal(t, []string{"failed", "verify"}, []string{summary.Jobs[0].ID, summary.Jobs[1].ID})
	require.False(t, summary.JobsTruncated)

	require.Nil(t, summary.Jobs[0].LogTotalRows, "logs were not read, so the row count is unknown")
	require.NotNil(t, summary.Jobs[1].LogTotalRows)
	require.Zero(t, *summary.Jobs[1].LogTotalRows, "a job that never ran has an empty log")
	require.Contains(t, text, `"log_total_rows": 0`)
}
