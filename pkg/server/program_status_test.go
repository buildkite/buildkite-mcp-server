package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/buildkite/buildkite-mcp-server/pkg/buildkite"
	buildkiteapi "github.com/buildkite/go-buildkite/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestFailureSummaryAppResource(t *testing.T) {
	const uri = "ui://buildkite/failure-summary/v1.html"
	session := connectProgramStatusTest(t, NewMCPServer("test", buildkite.ToolDependencies{}, WithToolsets("investigations")))
	tools, err := session.ListTools(t.Context(), nil)
	require.NoError(t, err)
	var app any
	for _, tool := range tools.Tools {
		if tool.Name == "get_build_failure_summary" {
			app = tool.Meta["ui"]
		}
	}
	require.Equal(t, map[string]any{"resourceUri": uri}, app)
	resource, err := session.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: uri})
	require.NoError(t, err)
	require.Len(t, resource.Contents, 1)
	content := resource.Contents[0]
	require.Equal(t, uri, content.URI)
	require.Equal(t, "text/html;profile=mcp-app", content.MIMEType)
	require.Contains(t, content.Text, "<!doctype html>")
	require.Equal(t, map[string]any{"csp": map[string]any{}, "prefersBorder": true}, content.Meta["ui"])

	limited := connectProgramStatusTest(t, NewMCPServer("test", buildkite.ToolDependencies{}, WithMinimumAccess(true)))
	_, err = limited.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: uri})
	require.Error(t, err)
}

func TestFailureSummaryProgramStatus(t *testing.T) {
	const buildPath = "/v2/organizations/acme/pipelines/web/builds/19"
	records := map[string]string{
		"with-record": `{"record":{"id":"deploy/apply","app":"terraform","state":"blocked","kind":"permission","message":"Approve the plan"}}`,
		"third":       `{"record":{"id":"tests/unit","app":"test-runner","state":"error"}}`,
	}
	wantRecords := map[string]*buildkite.FailureSummaryErrorRecord{
		"with-record": {ID: "deploy/apply", App: "terraform", State: "blocked", Kind: "permission", Message: "Approve the plan"},
		"third":       {ID: "tests/unit", App: "test-runner", State: "error"},
	}
	var disabledOutput string
	for _, tt := range []struct {
		name      string
		options   []ToolsetOption
		apiStatus int
		wantCalls int32
	}{
		{name: "default all", apiStatus: http.StatusOK},
		{name: "read only", options: []ToolsetOption{WithReadOnly(true)}, apiStatus: http.StatusOK},
		{name: "summary only", options: []ToolsetOption{WithToolsets("investigations")}, apiStatus: http.StatusOK},
		{name: "explicitly disabled", options: []ToolsetOption{WithToolsets("all", "program_status"), WithDisabledToolsets("program_status")}, apiStatus: http.StatusOK},
		{name: "enabled but endpoint returns not found", options: []ToolsetOption{WithToolsets("all", "program_status")}, apiStatus: http.StatusNotFound, wantCalls: 4},
		{name: "enabled with failure record", options: []ToolsetOption{WithToolsets("all", "program_status")}, apiStatus: http.StatusOK, wantCalls: 4},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.URL.Path == buildPath:
					_, _ = io.WriteString(w, `{"number":19,"state":"failed"}`)
				case r.URL.Path == buildPath+"/jobs":
					if r.URL.Query().Get("state[]") == "failed" {
						_, _ = io.WriteString(w, `{"items":[{"id":"no-record","state":"failed"},`+
							`{"id":"with-record","state":"timed_out"},{"id":"third","state":"failed"},`+
							`{"id":"fourth","state":"failed"},{"id":"beyond-cap","state":"failed"}],"links":{}}`)
					} else {
						_, _ = io.WriteString(w, `{"items":[],"links":{}}`)
					}
				case strings.HasSuffix(r.URL.Path, "/program_statuses/error_tail"):
					calls.Add(1)
					if r.URL.Query().Get("bytes") != "1" || strings.Contains(r.URL.Path, "/beyond-cap/") {
						t.Errorf("unexpected record lookup: %s", r.URL)
					}
					w.WriteHeader(tt.apiStatus)
					jobID, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, buildPath+"/jobs/"), "/")
					if record, ok := records[jobID]; ok && tt.apiStatus == http.StatusOK {
						_, _ = io.WriteString(w, record)
					} else {
						_, _ = io.WriteString(w, `{"record":null}`)
					}
				default:
					t.Errorf("unexpected API request: %s", r.URL)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(api.Close)
			client, err := buildkiteapi.NewOpts(buildkiteapi.WithBaseURL(api.URL + "/"))
			require.NoError(t, err)
			srv := NewMCPServer("test", buildkite.ToolDependencies{
				BuildsClient: client.Builds, JobsClient: client.Jobs, ProgramStatusClient: &buildkite.BuildkiteClientAdapter{Client: client},
			}, tt.options...)
			session := connectProgramStatusTest(t, srv)
			result, err := session.CallTool(t.Context(), &mcp.CallToolParams{
				Name: "get_build_failure_summary", Arguments: json.RawMessage(`{"org_slug":"acme","pipeline_slug":"web","build_number":"19"}`),
			})
			require.NoError(t, err)
			require.False(t, result.IsError, "%v", result.Content)
			require.Equal(t, tt.wantCalls, calls.Load())
			require.Nil(t, result.StructuredContent)
			want := map[string]any{"ask_to_fix": true}
			tools, err := session.ListTools(t.Context(), nil)
			require.NoError(t, err)
			for _, tool := range tools.Tools {
				switch tool.Name {
				case "retry_job", "tail_logs", "get_job_error_tail":
					want[tool.Name] = true
				}
			}
			require.Equal(t, want, result.Meta["ui_capabilities"])
			output := result.Content[0].(*mcp.TextContent).Text
			if tt.wantCalls == 0 {
				require.NotContains(t, session.InitializeResult().Instructions, "get_job_error_tail")
				if disabledOutput == "" {
					disabledOutput = output
				}
			}
			if tt.wantCalls == 0 || tt.apiStatus == http.StatusNotFound {
				require.NotContains(t, output, "error_tail_available")
				require.Equal(t, disabledOutput, output)
				return
			}
			var summary buildkite.BuildFailureSummary
			require.NoError(t, json.Unmarshal([]byte(output), &summary))
			require.Len(t, summary.Jobs, 5)
			var raw struct {
				Jobs []struct {
					ID          string         `json:"id"`
					ErrorRecord map[string]any `json:"error_record"`
				} `json:"jobs"`
			}
			require.NoError(t, json.Unmarshal([]byte(output), &raw))
			for _, job := range raw.Jobs {
				if job.ID == "third" {
					require.NotContains(t, job.ErrorRecord, "kind")
					require.NotContains(t, job.ErrorRecord, "message")
				}
			}
			for _, job := range summary.Jobs {
				if want, ok := wantRecords[job.ID]; ok {
					require.Equal(t, want, job.ErrorRecord)
					require.True(t, job.ErrorTailAvailable)
					require.Contains(t, job.Next, "get_job_error_tail")
				} else {
					require.Nil(t, job.ErrorRecord)
					require.False(t, job.ErrorTailAvailable)
					require.Empty(t, job.Next)
				}
			}
			require.Contains(t, summary.Warnings, "Checked for error records on only the first 4 of 5 returned failed or timed-out jobs.")
		})
	}
}

func TestGetJobErrorTailAcceptsOnlyURL(t *testing.T) {
	const (
		buildPath = "/acme/web/builds/19"
		jobsPath  = "/v2/organizations/acme/pipelines/web/builds/19/jobs"
		stepID    = "0190f2a1-0000-4000-8000-000000000002"
		jobID     = "0190f2a1-0000-4000-8000-000000000001"
	)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case jobsPath:
			_, _ = fmt.Fprintf(w, `{"items":[{"id":%q,"state":"failed","step":{"id":%q},"step_key":"tests"}],"links":{}}`, jobID, stepID)
		case jobsPath + "/" + jobID + "/program_statuses/error_tail":
			_, _ = io.WriteString(w, `{"record":{"id":"","app":"test-runner","state":"error"},"log":{"content":"missing test dependency"}}`)
		default:
			t.Errorf("unexpected API request: %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(api.Close)
	client, err := buildkiteapi.NewOpts(buildkiteapi.WithBaseURL(api.URL + "/"))
	require.NoError(t, err)
	srv := NewMCPServer("test", buildkite.ToolDependencies{
		JobsClient: client.Jobs, ProgramStatusClient: &buildkite.BuildkiteClientAdapter{Client: client},
	}, WithToolsets("program_status"))
	session := connectProgramStatusTest(t, srv)
	for _, suffix := range []string{"/list?sid=" + stepID + "&tab=output", "/list?key=tests", "/list?jid=" + jobID} {
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{
			Name: "get_job_error_tail", Arguments: map[string]any{"url": "https://buildkite.com" + buildPath + suffix},
		})
		require.NoError(t, err)
		require.False(t, result.IsError, "%v", result.Content)
		require.Contains(t, result.Content[0].(*mcp.TextContent).Text, "missing test dependency")
	}
}

func connectProgramStatusTest(t *testing.T, srv *mcp.Server) *mcp.ClientSession {
	t.Helper()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := srv.Connect(t.Context(), serverTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = serverSession.Close() })
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "test"}, nil).Connect(t.Context(), clientTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return session
}
