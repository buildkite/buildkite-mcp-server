package buildkite

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/buildkite/go-buildkite/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

type MockTestExecutionsClient struct {
	GetFailedExecutionsFunc func(ctx context.Context, org, slug, runID string, opt *buildkite.FailedExecutionsOptions) ([]buildkite.FailedExecution, *buildkite.Response, error)
}

type MockExecutionTraceClient struct {
	GetTraceFunc func(ctx context.Context, org, slug, executionID string, opt *buildkite.ExecutionTraceOptions) (buildkite.ExecutionTrace, *buildkite.Response, error)
}

type MockSlowestExecutionsClient struct {
	ListSlowestByBuildFunc func(ctx context.Context, org, buildUUID string, opt *buildkite.SlowestExecutionsOptions) ([]buildkite.BuildExecution, *buildkite.Response, error)
}

func (m *MockTestExecutionsClient) GetFailedExecutions(ctx context.Context, org, slug, runID string, opt *buildkite.FailedExecutionsOptions) ([]buildkite.FailedExecution, *buildkite.Response, error) {
	if m.GetFailedExecutionsFunc != nil {
		return m.GetFailedExecutionsFunc(ctx, org, slug, runID, opt)
	}
	return nil, nil, nil
}

var _ TestExecutionsClient = (*MockTestExecutionsClient)(nil)

func (m *MockExecutionTraceClient) GetTrace(ctx context.Context, org, slug, executionID string, opt *buildkite.ExecutionTraceOptions) (buildkite.ExecutionTrace, *buildkite.Response, error) {
	return m.GetTraceFunc(ctx, org, slug, executionID, opt)
}

var _ ExecutionTraceClient = (*MockExecutionTraceClient)(nil)

func (m *MockSlowestExecutionsClient) ListSlowestByBuild(ctx context.Context, org, buildUUID string, opt *buildkite.SlowestExecutionsOptions) ([]buildkite.BuildExecution, *buildkite.Response, error) {
	return m.ListSlowestByBuildFunc(ctx, org, buildUUID, opt)
}

var _ SlowestExecutionsClient = (*MockSlowestExecutionsClient)(nil)

func TestSlowestExecutionsForBuild(t *testing.T) {
	client := &MockSlowestExecutionsClient{
		ListSlowestByBuildFunc: func(ctx context.Context, org, buildUUID string, opt *buildkite.SlowestExecutionsOptions) ([]buildkite.BuildExecution, *buildkite.Response, error) {
			require.Equal(t, "org", org)
			require.Equal(t, "019d66fb-e8db-47eb-866c-94b85d42b9a1", buildUUID)
			require.Equal(t, 7, opt.Limit)

			return []buildkite.BuildExecution{
				{ID: "execution-1", SuiteSlug: "suite-one", TestID: "test-1", Duration: 31.5, HasTrace: true},
				{ID: "execution-2", SuiteSlug: "suite-two", TestID: "test-2", Duration: 12.25, HasTrace: false},
			}, nil, nil
		},
	}
	ctx := ContextWithDeps(context.Background(), ToolDependencies{SlowestExecutionsClient: client})
	tool, handler, scopes := SlowestExecutionsForBuild()

	require.Equal(t, "slowest_executions_for_build", tool.Name)
	require.Equal(t, "Slowest Executions for Build", tool.Annotations.Title)
	require.True(t, tool.Annotations.ReadOnlyHint)
	require.Contains(t, tool.Description, "read_execution_trace")
	require.Equal(t, []string{"read_suites"}, scopes)

	result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), SlowestExecutionsForBuildArgs{
		OrgSlug:   "org",
		BuildUUID: "019d66fb-e8db-47eb-866c-94b85d42b9a1",
		Limit:     7,
	})
	require.NoError(t, err)
	require.False(t, result.IsError)
	text := result.Content[0].(*mcp.TextContent).Text
	requireJSONPathEqual(t, text, "execution-1", 0, "id")
	requireJSONPathEqual(t, text, "suite-one", 0, "suite_slug")
	requireJSONPathEqual(t, text, true, 0, "has_trace")
	requireJSONPathEqual(t, text, false, 1, "has_trace")
}

func TestSlowestExecutionsForBuildWithError(t *testing.T) {
	client := &MockSlowestExecutionsClient{
		ListSlowestByBuildFunc: func(context.Context, string, string, *buildkite.SlowestExecutionsOptions) ([]buildkite.BuildExecution, *buildkite.Response, error) {
			return nil, nil, fmt.Errorf("API error")
		},
	}
	ctx := ContextWithDeps(context.Background(), ToolDependencies{SlowestExecutionsClient: client})
	_, handler, _ := SlowestExecutionsForBuild()

	result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), SlowestExecutionsForBuildArgs{})
	require.NoError(t, err)
	require.True(t, result.IsError)
	require.Contains(t, result.Content[0].(*mcp.TextContent).Text, "API error")
}

func TestReadExecutionTrace(t *testing.T) {
	client := &MockExecutionTraceClient{
		GetTraceFunc: func(ctx context.Context, org, slug, executionID string, opt *buildkite.ExecutionTraceOptions) (buildkite.ExecutionTrace, *buildkite.Response, error) {
			require.Equal(t, "org", org)
			require.Equal(t, "suite", slug)
			require.Equal(t, "execution", executionID)
			require.Equal(t, buildkite.TraceViewSummary, opt.View)

			return buildkite.ExecutionTrace{
				ExecutionID: "execution",
				TraceID:     "trace",
				TraceStatus: buildkite.TraceStatusOK,
				View:        buildkite.TraceViewSummary,
				SpanCount:   2,
				SlowestSpans: []buildkite.TraceSpan{
					{Name: "SELECT users", Category: buildkite.TraceCategorySQL},
				},
			}, nil, nil
		},
	}
	ctx := ContextWithDeps(context.Background(), ToolDependencies{ExecutionTraceClient: client})
	tool, handler, scopes := ReadExecutionTrace()

	require.Equal(t, "read_execution_trace", tool.Name)
	require.True(t, tool.Annotations.ReadOnlyHint)
	require.Equal(t, []string{"read_suites"}, scopes)

	result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), ReadExecutionTraceArgs{
		OrgSlug:       "org",
		TestSuiteSlug: "suite",
		ExecutionID:   "execution",
	})
	require.NoError(t, err)
	require.False(t, result.IsError)
	text := result.Content[0].(*mcp.TextContent).Text
	requireJSONPathEqual(t, text, "execution", "execution_id")
	requireJSONPathEqual(t, text, string(buildkite.TraceViewSummary), "view")
	requireJSONPathEqual(t, text, string(buildkite.TraceStatusOK), "trace_status")
	require.NotContains(t, text, `"guidance"`)
	require.Contains(t, text, "SELECT users")
}

func TestReadExecutionTraceWithoutSpans(t *testing.T) {
	cases := []struct {
		status   buildkite.TraceStatus
		guidance string
	}{
		{buildkite.TraceStatusMissing, "The collector recorded a trace but the spans never arrived. Check the job log for Could not export, or retry in a minute if the test just finished."},
		{buildkite.TraceStatusExpired, "This trace is older than a month and has been deleted. The test result is still here."},
		{buildkite.TraceStatusNone, "This test wasn't traced."},
	}

	for _, tc := range cases {
		t.Run(string(tc.status), func(t *testing.T) {
			client := &MockExecutionTraceClient{
				GetTraceFunc: func(context.Context, string, string, string, *buildkite.ExecutionTraceOptions) (buildkite.ExecutionTrace, *buildkite.Response, error) {
					return buildkite.ExecutionTrace{ExecutionID: "execution", TraceStatus: tc.status}, nil, nil
				},
			}
			ctx := ContextWithDeps(context.Background(), ToolDependencies{ExecutionTraceClient: client})
			_, handler, _ := ReadExecutionTrace()

			result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), ReadExecutionTraceArgs{})
			require.NoError(t, err)
			require.False(t, result.IsError)
			text := result.Content[0].(*mcp.TextContent).Text
			requireJSONPathEqual(t, text, "execution", "execution_id")
			requireJSONPathEqual(t, text, string(tc.status), "trace_status")
			requireJSONPathEqual(t, text, tc.guidance, "guidance")
		})
	}
}

func TestReadExecutionTraceWithError(t *testing.T) {
	client := &MockExecutionTraceClient{
		GetTraceFunc: func(ctx context.Context, org, slug, executionID string, opt *buildkite.ExecutionTraceOptions) (buildkite.ExecutionTrace, *buildkite.Response, error) {
			return buildkite.ExecutionTrace{}, nil, fmt.Errorf("API error")
		},
	}
	ctx := ContextWithDeps(context.Background(), ToolDependencies{ExecutionTraceClient: client})
	_, handler, _ := ReadExecutionTrace()

	result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), ReadExecutionTraceArgs{})
	require.NoError(t, err)
	require.True(t, result.IsError)
	require.Contains(t, result.Content[0].(*mcp.TextContent).Text, "API error")
}

func TestGetFailedExecutions(t *testing.T) {
	assert := require.New(t)

	failedExecutions := []buildkite.FailedExecution{
		{
			ExecutionID:   "exec-1",
			RunID:         "run-123",
			TestID:        "test-456",
			TestName:      "Test Case 1",
			FailureReason: "Assertion failed",
			Duration:      1.5,
		},
		{
			ExecutionID:   "exec-2",
			RunID:         "run-123",
			TestID:        "test-789",
			TestName:      "Test Case 2",
			FailureReason: "Timeout",
			Duration:      30.0,
		},
	}

	mockClient := &MockTestExecutionsClient{
		GetFailedExecutionsFunc: func(ctx context.Context, org, slug, runID string, opt *buildkite.FailedExecutionsOptions) ([]buildkite.FailedExecution, *buildkite.Response, error) {
			assert.True(opt.IncludeFailureExpanded)
			assert.Equal(0, opt.Page)
			assert.Equal(0, opt.PerPage)

			return failedExecutions, &buildkite.Response{
				Response: &http.Response{
					StatusCode: http.StatusOK,
					Header: http.Header{
						"Link": []string{`<https://api.buildkite.com/v2/analytics/organizations/org/suites/suite1/runs/run1/failed_executions?page=2>; rel="next"`},
					},
				},
			}, nil
		},
	}

	ctx := ContextWithDeps(context.Background(), ToolDependencies{TestExecutionsClient: mockClient})

	tool, handler, _ := GetFailedTestExecutions()

	// Test tool properties
	assert.Equal("get_failed_executions", tool.Name)
	assert.Equal("Get failed test executions for a specific test run in Buildkite Test Engine. Optionally get the expanded failure details such as full error messages and stack traces.", tool.Description)
	assert.True(tool.Annotations.ReadOnlyHint)

	// Test successful request
	request := createMCPRequest(t, map[string]any{})
	result, _, err := handler(ctx, request, GetFailedTestExecutionsArgs{
		OrgSlug:                "org",
		TestSuiteSlug:          "suite1",
		RunID:                  "run1",
		IncludeFailureExpanded: true,
	})
	assert.NoError(err)
	assert.NotNil(result)

	// Check the result contains failed execution data
	textContent := result.Content[0].(*mcp.TextContent)
	assert.Contains(textContent.Text, "exec-1")
	assert.Contains(textContent.Text, "exec-2")
	assert.Contains(textContent.Text, "Test Case 1")
	assert.Contains(textContent.Text, "Assertion failed")
	assert.Contains(textContent.Text, "Timeout")
	requireJSONPathEqual(t, textContent.Text, `<https://api.buildkite.com/v2/analytics/organizations/org/suites/suite1/runs/run1/failed_executions?page=2>; rel="next"`, "headers", "Link")
}

func TestGetFailedExecutionsKeepsPlainText(t *testing.T) {
	client := &MockTestExecutionsClient{
		GetFailedExecutionsFunc: func(context.Context, string, string, string, *buildkite.FailedExecutionsOptions) ([]buildkite.FailedExecution, *buildkite.Response, error) {
			return []buildkite.FailedExecution{{
				TestName:      "Array<String> isn't empty",
				FailureReason: "\x1b[31mundefined method 'foo' for #<User id: 1>\x1b[0m\u200b",
				FailureExpanded: []buildkite.FailureExpanded{{
					Expanded:  []string{"\x1b[32m- it's <b>bold</b>\x1b[0m"},
					Backtrace: []string{"a_spec.rb:1:in <top (required)>"},
				}},
			}}, &buildkite.Response{Response: &http.Response{Header: http.Header{}}}, nil
		},
	}
	ctx := ContextWithDeps(context.Background(), ToolDependencies{TestExecutionsClient: client})
	_, handler, _ := GetFailedTestExecutions()
	result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), GetFailedTestExecutionsArgs{})
	require.NoError(t, err)
	require.False(t, result.IsError)

	var page PaginatedResult[buildkite.FailedExecution]
	require.NoError(t, json.Unmarshal([]byte(getTextResult(t, result).Text), &page))
	require.Len(t, page.Items, 1)
	execution := page.Items[0]
	require.Equal(t, "Array<String> isn't empty", execution.TestName)
	require.Equal(t, "undefined method 'foo' for #<User id: 1>", execution.FailureReason)
	require.Equal(t, []buildkite.FailureExpanded{{
		Expanded:  []string{"- it's <b>bold</b>"},
		Backtrace: []string{"a_spec.rb:1:in <top (required)>"},
	}}, execution.FailureExpanded)
}

func TestGetFailedExecutionsWithError(t *testing.T) {
	assert := require.New(t)

	mockClient := &MockTestExecutionsClient{
		GetFailedExecutionsFunc: func(ctx context.Context, org, slug, runID string, opt *buildkite.FailedExecutionsOptions) ([]buildkite.FailedExecution, *buildkite.Response, error) {
			return []buildkite.FailedExecution{}, &buildkite.Response{}, fmt.Errorf("API error")
		},
	}

	ctx := ContextWithDeps(context.Background(), ToolDependencies{TestExecutionsClient: mockClient})

	_, handler, _ := GetFailedTestExecutions()

	request := createMCPRequest(t, map[string]any{})
	result, _, err := handler(ctx, request, GetFailedTestExecutionsArgs{
		OrgSlug:       "org",
		TestSuiteSlug: "suite1",
		RunID:         "run1",
	})
	assert.NoError(err)
	assert.True(result.IsError)
	assert.Contains(result.Content[0].(*mcp.TextContent).Text, "API error")
}

func TestGetFailedExecutionsHTTPError(t *testing.T) {
	assert := require.New(t)

	mockClient := &MockTestExecutionsClient{
		GetFailedExecutionsFunc: func(ctx context.Context, org, slug, runID string, opt *buildkite.FailedExecutionsOptions) ([]buildkite.FailedExecution, *buildkite.Response, error) {
			resp := &http.Response{
				Request: &http.Request{
					Method: "GET",
					URL:    nil,
				},
				StatusCode: http.StatusNotFound,
				Body:       io.NopCloser(strings.NewReader("Failed executions not found")),
			}

			return []buildkite.FailedExecution{}, &buildkite.Response{
				Response: resp,
			}, &buildkite.ErrorResponse{Response: resp, Message: "Failed executions not found"}
		},
	}

	ctx := ContextWithDeps(context.Background(), ToolDependencies{TestExecutionsClient: mockClient})

	_, handler, _ := GetFailedTestExecutions()

	request := createMCPRequest(t, map[string]any{})
	result, _, err := handler(ctx, request, GetFailedTestExecutionsArgs{
		OrgSlug:       "org",
		TestSuiteSlug: "suite1",
		RunID:         "run1",
	})
	assert.NoError(err)
	assert.True(result.IsError)
	assert.Contains(result.Content[0].(*mcp.TextContent).Text, "Failed executions not found")
}

func TestGetFailedExecutionsPagination(t *testing.T) {
	assert := require.New(t)

	failedExecutions := []buildkite.FailedExecution{
		{
			ExecutionID:   "exec-1",
			RunID:         "run-123",
			TestID:        "test-456",
			TestName:      "Test Case 1",
			FailureReason: "Assertion failed",
			Duration:      1.5,
		},
	}

	var gotOptions *buildkite.FailedExecutionsOptions
	mockClient := &MockTestExecutionsClient{
		GetFailedExecutionsFunc: func(ctx context.Context, org, slug, runID string, opt *buildkite.FailedExecutionsOptions) ([]buildkite.FailedExecution, *buildkite.Response, error) {
			gotOptions = opt

			return failedExecutions, &buildkite.Response{
				Response: &http.Response{
					StatusCode: http.StatusOK,
					Header: http.Header{
						"Link": []string{`<https://api.buildkite.com/v2/analytics/organizations/org/suites/suite1/runs/run1/failed_executions?page=3>; rel="next"`},
					},
				},
			}, nil
		},
	}

	ctx := ContextWithDeps(context.Background(), ToolDependencies{TestExecutionsClient: mockClient})

	tool, handler, _ := GetFailedTestExecutions()
	assert.NotNil(tool)
	assert.NotNil(handler)

	result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), GetFailedTestExecutionsArgs{
		OrgSlug:       "org",
		TestSuiteSlug: "suite1",
		RunID:         "run1",
		Page:          2,
		PerPage:       50,
	})
	assert.NoError(err)

	assert.Equal(&buildkite.FailedExecutionsOptions{
		Page:    2,
		PerPage: 50,
	}, gotOptions)

	textContent := result.Content[0].(*mcp.TextContent)
	assert.Contains(textContent.Text, "exec-1")
	requireJSONPathEqual(t, textContent.Text, `<https://api.buildkite.com/v2/analytics/organizations/org/suites/suite1/runs/run1/failed_executions?page=3>; rel="next"`, "headers", "Link")
	assert.NotContains(textContent.Text, `"page":`)
	assert.NotContains(textContent.Text, `"per_page":`)
}
