package buildkite

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/buildkite/go-buildkite/v5"
	"github.com/stretchr/testify/require"
)

func errorTailContext(t *testing.T, handler http.HandlerFunc) context.Context {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	client, err := buildkite.NewOpts(buildkite.WithTokenAuth("fake-token"), buildkite.WithBaseURL(srv.URL+"/"))
	require.NoError(t, err)
	return ContextWithDeps(context.Background(), ToolDependencies{ProgramStatusClient: &BuildkiteClientAdapter{Client: client}})
}

func TestGetJobErrorTail(t *testing.T) {
	var gotPath string
	var gotQuery url.Values
	ctx := errorTailContext(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"record":{"id":"","state":"error","app":"lint"},` +
			`"records":[{"id":"deploy/apply","state":"blocked","app":"terraform","kind":"permission","message":"Approve <plan> for prod"},{"id":"","state":"error","app":"lint"}],` +
			`"log":{"start_byte":2082,"end_byte":3181,"start":"step","content":"--- FAIL: TestParse\nexpected Vec<u8>, got Vec<u16>\nlint: 2 problems"}}`))
	})

	tool, handler, scopes := GetJobErrorTail()
	require.Equal(t, "get_job_error_tail", tool.Name)
	require.True(t, tool.Annotations.ReadOnlyHint)
	require.Equal(t, []string{"read_build_logs"}, scopes)

	result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), GetJobErrorTailArgs{
		OrgSlug: "acme", PipelineSlug: "web", BuildNumber: "19", JobID: "0190f2a1-0000-4000-8000-000000000001", Bytes: 2048,
	})
	require.NoError(t, err)
	require.False(t, result.IsError)

	require.Equal(t, "/v2/organizations/acme/pipelines/web/builds/19/jobs/0190f2a1-0000-4000-8000-000000000001/program_statuses/error_tail", gotPath)
	require.Equal(t, url.Values{"bytes": {"2048"}}, gotQuery)

	text := getTextResult(t, result).Text
	requireJSONPathEqual(t, text, "deploy/apply", "records", 0, "id")
	requireJSONPathEqual(t, text, "permission", "records", 0, "kind")
	requireJSONPathEqual(t, text, "Approve <plan> for prod", "records", 0, "message")
	requireJSONPathEqual(t, text, "lint", "record", "app")
	requireJSONPathEqual(t, text, "step", "log", "start")
	requireJSONPathEqual(t, text, "--- FAIL: TestParse\nexpected Vec<u8>, got Vec<u16>\nlint: 2 problems", "log", "content")
}

func TestGetJobErrorTailUsesServerDefaultBytesAndPassesNoFailureThrough(t *testing.T) {
	var gotQuery url.Values
	ctx := errorTailContext(t, func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"record":null,"records":null,"log":null}`))
	})

	_, handler, _ := GetJobErrorTail()
	result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), GetJobErrorTailArgs{OrgSlug: "acme", PipelineSlug: "web", BuildNumber: "18", JobID: "job"})
	require.NoError(t, err)
	require.False(t, result.IsError)
	require.Empty(t, gotQuery)
	requireJSONPathEqual(t, getTextResult(t, result).Text, nil, "record")
}

func TestGetJobErrorTailWithoutClientReturnsToolError(t *testing.T) {
	_, handler, _ := GetJobErrorTail()
	result, _, err := handler(ContextWithDeps(context.Background(), ToolDependencies{}), createMCPRequest(t, map[string]any{}), GetJobErrorTailArgs{OrgSlug: "acme", PipelineSlug: "web", BuildNumber: "18", JobID: "job"})
	require.NoError(t, err)
	require.True(t, result.IsError)
}

func TestGetJobErrorTailReturnsAPIErrorsAsToolErrors(t *testing.T) {
	ctx := errorTailContext(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "5")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"message":"The job log is being scanned; retry shortly"}`))
	})

	_, handler, _ := GetJobErrorTail()
	result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), GetJobErrorTailArgs{OrgSlug: "acme", PipelineSlug: "web", BuildNumber: "18", JobID: "job"})
	require.NoError(t, err)
	require.True(t, result.IsError)
	require.Contains(t, getTextResult(t, result).Text, "retry shortly")
}

func TestResolveStepJob(t *testing.T) {
	step := &buildkite.StepInfo{ID: "step"}
	old := buildkite.Job{ID: "old", Step: step, State: "failed", RetriedInJobID: "latest"}
	latest := buildkite.Job{ID: "latest", Step: step, State: "timed_out", Name: "Shard 1"}
	parallel := buildkite.Job{ID: "parallel", Step: step, State: "failed", Name: "Shard 2"}
	passing := buildkite.Job{ID: "passing", Step: step, State: "passed"}
	otherStep := buildkite.Job{ID: "unrelated", Step: &buildkite.StepInfo{ID: "other"}, State: "failed"}
	for _, tt := range []struct {
		name    string
		pages   [][]buildkite.Job
		wantID  string
		wantErr []string
	}{
		{name: "one matching job", pages: [][]buildkite.Job{{otherStep, latest}}, wantID: "latest"},
		{name: "retry chain spans pages", pages: [][]buildkite.Job{{old}, {passing, latest}}, wantID: "latest"},
		{name: "later passing retry does not hide failure", pages: [][]buildkite.Job{{old, {ID: "latest", Step: step, State: "passed"}}}, wantID: "old"},
		{name: "parallel failures stay ambiguous", pages: [][]buildkite.Job{{old, parallel, latest}}, wantErr: []string{`latest ("Shard 1")`, `parallel ("Shard 2")`}},
		{name: "step not found", pages: [][]buildkite.Job{{otherStep}}, wantErr: []string{`no jobs found for step_id "step"`}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := &MockJobsClient{ListByBuildFunc: func(_ context.Context, _, _, _ string, opt *buildkite.JobsListOptions) (buildkite.JobsList, *buildkite.Response, error) {
				require.True(t, *opt.IncludeRetriedJobs)
				if opt.After == "next" {
					return buildkite.JobsList{Items: tt.pages[1]}, nil, nil
				}
				page := buildkite.JobsList{Items: tt.pages[0]}
				if len(tt.pages) > 1 {
					page.Links.Next = "https://api.buildkite.com/v2/jobs?after=next"
				}
				return page, nil, nil
			}}
			id, err := resolveStepJob(t.Context(), client, jobURLTarget{stepID: "step"})
			if len(tt.wantErr) > 0 {
				for _, want := range tt.wantErr {
					require.ErrorContains(t, err, want)
				}
				require.NotContains(t, err.Error(), "old")
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.wantID, id)
		})
	}
}

func TestGetJobErrorTailRejectsInvalidArgumentCombinations(t *testing.T) {
	_, handler, _ := GetJobErrorTail()
	for _, tt := range []struct {
		name string
		args GetJobErrorTailArgs
		want string
	}{
		{name: "missing build fields", args: GetJobErrorTailArgs{JobID: "job"}, want: "pass url, or pass org_slug"},
		{name: "missing IDs", args: GetJobErrorTailArgs{OrgSlug: "acme", PipelineSlug: "web", BuildNumber: "19"}, want: "exactly one of job_id or step_id"},
		{name: "both IDs", args: GetJobErrorTailArgs{OrgSlug: "acme", PipelineSlug: "web", BuildNumber: "19", JobID: "job", StepID: "step"}, want: "exactly one of job_id or step_id"},
		{name: "url and ID", args: GetJobErrorTailArgs{URL: "https://buildkite.com/acme/web/builds/19", JobID: "job"}, want: "pass url without"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			result, _, err := handler(t.Context(), nil, tt.args)
			require.NoError(t, err)
			require.True(t, result.IsError)
			require.Contains(t, getTextResult(t, result).Text, tt.want)
		})
	}
}
