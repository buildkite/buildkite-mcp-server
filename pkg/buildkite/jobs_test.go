package buildkite

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/buildkite/go-buildkite/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// MockJobsClient for testing job functionality
type MockJobsClient struct {
	ListByBuildFunc                func(ctx context.Context, org string, pipeline string, buildNumber string, opt *buildkite.JobsListOptions) (buildkite.JobsList, *buildkite.Response, error)
	GetJobFunc                     func(ctx context.Context, org string, pipeline string, buildNumber string, jobID string) (buildkite.Job, *buildkite.Response, error)
	GetJobByOrgFunc                func(ctx context.Context, org string, jobID string) (buildkite.Job, *buildkite.Response, error)
	UnblockJobFunc                 func(ctx context.Context, org string, pipeline string, buildNumber string, jobID string, opt *buildkite.JobUnblockOptions) (buildkite.Job, *buildkite.Response, error)
	RetryJobFunc                   func(ctx context.Context, org string, pipeline string, buildNumber string, jobID string) (buildkite.Job, *buildkite.Response, error)
	GetJobEnvironmentVariablesFunc func(ctx context.Context, org string, pipeline string, buildNumber string, jobID string) (buildkite.JobEnvs, *buildkite.Response, error)
	CancelJobFunc                  func(ctx context.Context, org string, pipeline string, buildNumber string, jobID string) (buildkite.Job, *buildkite.Response, error)
	CancelJobByOrgFunc             func(ctx context.Context, org string, jobID string) (buildkite.Job, *buildkite.Response, error)
}

func (m *MockJobsClient) ListByBuild(ctx context.Context, org string, pipeline string, buildNumber string, opt *buildkite.JobsListOptions) (buildkite.JobsList, *buildkite.Response, error) {
	if m.ListByBuildFunc != nil {
		return m.ListByBuildFunc(ctx, org, pipeline, buildNumber, opt)
	}
	return buildkite.JobsList{}, &buildkite.Response{}, nil
}

func (m *MockJobsClient) GetJob(ctx context.Context, org string, pipeline string, buildNumber string, jobID string) (buildkite.Job, *buildkite.Response, error) {
	if m.GetJobFunc != nil {
		return m.GetJobFunc(ctx, org, pipeline, buildNumber, jobID)
	}
	return buildkite.Job{}, &buildkite.Response{}, nil
}

func (m *MockJobsClient) GetJobByOrg(ctx context.Context, org string, jobID string) (buildkite.Job, *buildkite.Response, error) {
	if m.GetJobByOrgFunc != nil {
		return m.GetJobByOrgFunc(ctx, org, jobID)
	}
	return buildkite.Job{}, &buildkite.Response{}, nil
}

func (m *MockJobsClient) GetJobConcurrencyByOrg(ctx context.Context, org string, jobID string) (buildkite.JobConcurrency, *buildkite.Response, error) {
	return buildkite.JobConcurrency{}, &buildkite.Response{}, nil
}

func (m *MockJobsClient) GetJobDiagnosticsByOrg(ctx context.Context, org string, jobID string, opt *buildkite.JobDiagnosticsOptions) (buildkite.JobDiagnostics, *buildkite.Response, error) {
	return buildkite.JobDiagnostics{}, &buildkite.Response{}, nil
}

func (m *MockJobsClient) UnblockJob(ctx context.Context, org string, pipeline string, buildNumber string, jobID string, opt *buildkite.JobUnblockOptions) (buildkite.Job, *buildkite.Response, error) {
	if m.UnblockJobFunc != nil {
		return m.UnblockJobFunc(ctx, org, pipeline, buildNumber, jobID, opt)
	}
	return buildkite.Job{}, &buildkite.Response{}, nil
}

func (m *MockJobsClient) RetryJob(ctx context.Context, org string, pipeline string, buildNumber string, jobID string) (buildkite.Job, *buildkite.Response, error) {
	if m.RetryJobFunc != nil {
		return m.RetryJobFunc(ctx, org, pipeline, buildNumber, jobID)
	}
	return buildkite.Job{}, &buildkite.Response{}, nil
}

func (m *MockJobsClient) GetJobEnvironmentVariables(ctx context.Context, org string, pipeline string, buildNumber string, jobID string) (buildkite.JobEnvs, *buildkite.Response, error) {
	if m.GetJobEnvironmentVariablesFunc != nil {
		return m.GetJobEnvironmentVariablesFunc(ctx, org, pipeline, buildNumber, jobID)
	}
	return buildkite.JobEnvs{}, &buildkite.Response{}, nil
}

func (m *MockJobsClient) CancelJob(ctx context.Context, org string, pipeline string, buildNumber string, jobID string) (buildkite.Job, *buildkite.Response, error) {
	if m.CancelJobFunc != nil {
		return m.CancelJobFunc(ctx, org, pipeline, buildNumber, jobID)
	}
	return buildkite.Job{}, &buildkite.Response{}, nil
}

func (m *MockJobsClient) CancelJobByOrg(ctx context.Context, org string, jobID string) (buildkite.Job, *buildkite.Response, error) {
	if m.CancelJobByOrgFunc != nil {
		return m.CancelJobByOrgFunc(ctx, org, jobID)
	}
	return buildkite.Job{}, &buildkite.Response{}, nil
}

var _ JobsClient = (*MockJobsClient)(nil)

func testJobAgent() buildkite.Agent {
	return buildkite.Agent{
		ID:       "agent-1",
		Name:     "agent-name",
		Hostname: "agent-host",
		Version:  "3.99.0",
	}
}

func intPtr(value int) *int {
	return &value
}

func TestUnblockJob(t *testing.T) {
	// Test tool definition
	t.Run("ToolDefinition", func(t *testing.T) {
		tool, _, _ := UnblockJob()
		assert.Equal(t, "unblock_job", tool.Name)
		assert.Contains(t, tool.Description, "Unblock a blocked job")
		assert.Equal(t, boolPtr(true), tool.Annotations.DestructiveHint)
	})

	// Test successful unblock
	t.Run("SuccessfulUnblock", func(t *testing.T) {
		mockJobs := &MockJobsClient{
			UnblockJobFunc: func(ctx context.Context, org string, pipeline string, buildNumber string, jobID string, opt *buildkite.JobUnblockOptions) (buildkite.Job, *buildkite.Response, error) {
				assert.Equal(t, "test-org", org)
				assert.Equal(t, "test-pipeline", pipeline)
				assert.Equal(t, "123", buildNumber)
				assert.Equal(t, "job-123", jobID)

				return buildkite.Job{
					ID:    jobID,
					State: "unblocked",
				}, &buildkite.Response{
					Response: &http.Response{
						StatusCode: 200,
					},
				}, nil
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{JobsClient: mockJobs})

		_, handler, _ := UnblockJob()

		req := createMCPRequest(t, map[string]any{})
		args := UnblockJobArgs{
			OrgSlug:      "test-org",
			PipelineSlug: "test-pipeline",
			BuildNumber:  "123",
			JobID:        "job-123",
		}

		result, _, err := handler(ctx, req, args)
		require.NoError(t, err)
		assert.NotNil(t, result)
		text := result.Content[0].(*mcp.TextContent).Text
		requireJSONPathEqual(t, text, "job-123", "id")
		requireJSONPathEqual(t, text, "unblocked", "state")
	})

	// Test with fields
	t.Run("UnblockWithFields", func(t *testing.T) {
		mockJobs := &MockJobsClient{
			UnblockJobFunc: func(ctx context.Context, org string, pipeline string, buildNumber string, jobID string, opt *buildkite.JobUnblockOptions) (buildkite.Job, *buildkite.Response, error) {
				// Verify fields were passed correctly
				require.NotNil(t, opt)
				assert.Equal(t, "v1.0.0", opt.Fields["version"])
				assert.Equal(t, "prod", opt.Fields["environment"])

				return buildkite.Job{
					ID:    jobID,
					State: "unblocked",
				}, &buildkite.Response{
					Response: &http.Response{
						StatusCode: 200,
					},
				}, nil
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{JobsClient: mockJobs})

		_, handler, _ := UnblockJob()

		req := createMCPRequest(t, map[string]any{})
		args := UnblockJobArgs{
			OrgSlug:      "test-org",
			PipelineSlug: "test-pipeline",
			BuildNumber:  "123",
			JobID:        "job-123",
			Fields:       map[string]string{"version": "v1.0.0", "environment": "prod"},
		}

		result, _, err := handler(ctx, req, args)
		require.NoError(t, err)
		assert.NotNil(t, result)
	})

	// Test client error
	t.Run("ClientError", func(t *testing.T) {
		mockJobs := &MockJobsClient{
			UnblockJobFunc: func(ctx context.Context, org string, pipeline string, buildNumber string, jobID string, opt *buildkite.JobUnblockOptions) (buildkite.Job, *buildkite.Response, error) {
				return buildkite.Job{}, nil, errors.New("API connection failed")
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{JobsClient: mockJobs})

		_, handler, _ := UnblockJob()

		req := createMCPRequest(t, map[string]any{})
		args := UnblockJobArgs{
			OrgSlug:      "test-org",
			PipelineSlug: "test-pipeline",
			BuildNumber:  "123",
			JobID:        "job-123",
		}

		result, _, err := handler(ctx, req, args)
		require.NoError(t, err)
		assert.Contains(t, result.Content[0].(*mcp.TextContent).Text, "API connection failed")
	})
}

func TestRetryJob(t *testing.T) {
	t.Run("ToolDefinition", func(t *testing.T) {
		tool, _, _ := RetryJob()
		assert.Equal(t, "retry_job", tool.Name)
		assert.Contains(t, tool.Description, "Retry")
		assert.Equal(t, boolPtr(true), tool.Annotations.DestructiveHint)
	})

	t.Run("Success", func(t *testing.T) {
		mockJobs := &MockJobsClient{
			RetryJobFunc: func(ctx context.Context, org string, pipeline string, buildNumber string, jobID string) (buildkite.Job, *buildkite.Response, error) {
				assert.Equal(t, "test-org", org)
				assert.Equal(t, "test-pipeline", pipeline)
				assert.Equal(t, "123", buildNumber)
				assert.Equal(t, "job-456", jobID)

				return buildkite.Job{
					ID:    "job-789",
					State: "scheduled",
				}, &buildkite.Response{
					Response: &http.Response{StatusCode: 200},
				}, nil
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{JobsClient: mockJobs})
		_, handler, _ := RetryJob()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), RetryJobArgs{
			OrgSlug:      "test-org",
			PipelineSlug: "test-pipeline",
			BuildNumber:  "123",
			JobID:        "job-456",
		})
		require.NoError(t, err)
		assert.NotNil(t, result)
		text := result.Content[0].(*mcp.TextContent).Text
		requireJSONPathEqual(t, text, "job-789", "id")
		requireJSONPathEqual(t, text, "scheduled", "state")
	})

	t.Run("Error", func(t *testing.T) {
		mockJobs := &MockJobsClient{
			RetryJobFunc: func(ctx context.Context, org string, pipeline string, buildNumber string, jobID string) (buildkite.Job, *buildkite.Response, error) {
				return buildkite.Job{}, nil, errors.New("job not retryable")
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{JobsClient: mockJobs})
		_, handler, _ := RetryJob()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), RetryJobArgs{
			OrgSlug:      "test-org",
			PipelineSlug: "test-pipeline",
			BuildNumber:  "123",
			JobID:        "job-456",
		})
		require.NoError(t, err)
		assert.Contains(t, result.Content[0].(*mcp.TextContent).Text, "job not retryable")
	})

	t.Run("RetryScopesForbiddenWithFeatureEnabled", func(t *testing.T) {
		const message = "Your access token needs one of these scopes: write_builds, retry_builds"
		const body = `{"message":"Your access token needs one of these scopes: write_builds, retry_builds"}`
		request, err := http.NewRequest(http.MethodPut, "https://api.buildkite.com/v2/organizations/test-org/pipelines/test-pipeline/builds/123/jobs/job-456/retry", nil)
		require.NoError(t, err)
		mockJobs := &MockJobsClient{
			RetryJobFunc: func(context.Context, string, string, string, string) (buildkite.Job, *buildkite.Response, error) {
				// With the feature enabled, either scope suffices; neither returns 403.
				return buildkite.Job{}, nil, &buildkite.ErrorResponse{
					Response: &http.Response{StatusCode: http.StatusForbidden, Request: request},
					Message:  message,
					RawBody:  []byte(body),
				}
			},
		}
		ctx := ContextWithDeps(context.Background(), ToolDependencies{JobsClient: mockJobs})
		_, handler, _ := RetryJob()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), RetryJobArgs{
			OrgSlug: "test-org", PipelineSlug: "test-pipeline", BuildNumber: "123", JobID: "job-456",
		})
		require.NoError(t, err)
		require.NotNil(t, result)
		assert.True(t, result.IsError)
		assert.JSONEq(t, body, result.Content[0].(*mcp.TextContent).Text)
	})
}

func TestGetJobEnvironmentVariables(t *testing.T) {
	t.Run("ToolDefinition", func(t *testing.T) {
		tool, _, _ := GetJobEnvironmentVariables()
		assert.Equal(t, "get_job_env", tool.Name)
		assert.Contains(t, tool.Description, "environment variables")
	})

	t.Run("Success", func(t *testing.T) {
		mockJobs := &MockJobsClient{
			GetJobEnvironmentVariablesFunc: func(ctx context.Context, org string, pipeline string, buildNumber string, jobID string) (buildkite.JobEnvs, *buildkite.Response, error) {
				assert.Equal(t, "test-org", org)
				assert.Equal(t, "test-pipeline", pipeline)
				assert.Equal(t, "123", buildNumber)
				assert.Equal(t, "job-456", jobID)

				return buildkite.JobEnvs{
					EnvironmentVariables: map[string]string{
						"BUILDKITE_BRANCH": "main",
						"CI":               "true",
					},
				}, &buildkite.Response{
					Response: &http.Response{StatusCode: 200},
				}, nil
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{JobsClient: mockJobs})
		_, handler, _ := GetJobEnvironmentVariables()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), GetJobEnvironmentVariablesArgs{
			OrgSlug:      "test-org",
			PipelineSlug: "test-pipeline",
			BuildNumber:  "123",
			JobID:        "job-456",
		})
		require.NoError(t, err)
		assert.NotNil(t, result)
		text := result.Content[0].(*mcp.TextContent).Text
		requireJSONPathEqual(t, text, "main", "env", "BUILDKITE_BRANCH")
		requireJSONPathEqual(t, text, "true", "env", "CI")
	})

	t.Run("Error", func(t *testing.T) {
		mockJobs := &MockJobsClient{
			GetJobEnvironmentVariablesFunc: func(ctx context.Context, org string, pipeline string, buildNumber string, jobID string) (buildkite.JobEnvs, *buildkite.Response, error) {
				return buildkite.JobEnvs{}, nil, errors.New("access denied")
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{JobsClient: mockJobs})
		_, handler, _ := GetJobEnvironmentVariables()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), GetJobEnvironmentVariablesArgs{
			OrgSlug:      "test-org",
			PipelineSlug: "test-pipeline",
			BuildNumber:  "123",
			JobID:        "job-456",
		})
		require.NoError(t, err)
		assert.Contains(t, result.Content[0].(*mcp.TextContent).Text, "access denied")
	})
}

func TestListJobs(t *testing.T) {
	t.Run("ToolDefinition", func(t *testing.T) {
		tool, handler, scopes := ListJobs()
		assert.Equal(t, "list_jobs", tool.Name)
		assert.Contains(t, tool.Description, "List jobs")
		assert.Contains(t, tool.Description, "state='failed,timed_out,expired'")
		assert.Contains(t, tool.Description, "soft_failed true means")
		assert.NotContains(t, tool.Description, "failed,broken")
		assert.True(t, tool.Annotations.ReadOnlyHint)
		assert.Equal(t, []string{"read_builds"}, scopes)
		assert.NotNil(t, handler)
	})

	t.Run("SuccessfulListWithFiltersAndPagination", func(t *testing.T) {
		var captured *buildkite.JobsListOptions
		mockJobs := &MockJobsClient{
			ListByBuildFunc: func(ctx context.Context, org string, pipeline string, buildNumber string, opt *buildkite.JobsListOptions) (buildkite.JobsList, *buildkite.Response, error) {
				captured = opt
				assert.Equal(t, "test-org", org)
				assert.Equal(t, "test-pipeline", pipeline)
				assert.Equal(t, "123", buildNumber)
				return buildkite.JobsList{
					Items: []buildkite.Job{{ID: "job-1", Name: "test", State: "passed", Command: "go test ./...", ExitStatus: intPtr(0)}},
					Links: buildkite.JobsListLinks{Next: "https://api.buildkite.com/v2/...?after=cursor2"},
				}, &buildkite.Response{Response: &http.Response{StatusCode: 200}}, nil
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{JobsClient: mockJobs})
		_, handler, _ := ListJobs()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), ListJobsArgs{
			OrgSlug:            "test-org",
			PipelineSlug:       "test-pipeline",
			BuildNumber:        "123",
			State:              "passed, failed",
			StepKey:            "test-step",
			GroupKey:           "test-group",
			IncludeRetriedJobs: boolPtr(false),
			PerPage:            50,
			After:              "cursor1",
		})
		require.NoError(t, err)

		text := getTextResult(t, result).Text
		requireJSONPathEqual(t, text, "test", "items", 0, "name")
		requireJSONPathEqual(t, text, "go test ./...", "items", 0, "command")
		requireJSONPathEqual(t, text, "job-1", "items", 0, "id")
		requireJSONPathEqual(t, text, "https://api.buildkite.com/v2/...?after=cursor2", "links", "next")

		require.NotNil(t, captured)
		assert.Equal(t, []string{"passed", "failed"}, captured.State)
		assert.Equal(t, "test-step", captured.StepKey)
		assert.Equal(t, "test-group", captured.GroupKey)
		require.NotNil(t, captured.IncludeRetriedJobs)
		assert.False(t, *captured.IncludeRetriedJobs)
		assert.Equal(t, 50, captured.PerPage)
		assert.Equal(t, "cursor1", captured.After)
	})

	t.Run("SummaryContainsOnlyDiagnosticFields", func(t *testing.T) {
		mockJobs := &MockJobsClient{
			ListByBuildFunc: func(ctx context.Context, org string, pipeline string, buildNumber string, opt *buildkite.JobsListOptions) (buildkite.JobsList, *buildkite.Response, error) {
				return buildkite.JobsList{Items: []buildkite.Job{{
					ID:              "job-1",
					Name:            "test",
					State:           "failed",
					Command:         "go test ./...",
					ExitStatus:      intPtr(1),
					SoftFailed:      true,
					SignalReason:    "agent_stop",
					StepKey:         "test",
					Step:            &buildkite.StepInfo{ID: "step-1"},
					RetriesCount:    1,
					RetrySource:     &buildkite.JobRetrySource{JobID: "job-0", RetryType: "manual"},
					BuildURL:        "https://api.buildkite.com/v2/builds/123",
					ClusterID:       "cluster-1",
					ClusterQueueURL: "https://api.buildkite.com/v2/queues/queue-1",
				}}}, &buildkite.Response{}, nil
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{JobsClient: mockJobs})
		_, handler, _ := ListJobs()
		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), ListJobsArgs{
			OrgSlug: "test-org", PipelineSlug: "test-pipeline", BuildNumber: "123",
		})
		require.NoError(t, err)

		var response struct {
			Items []map[string]any `json:"items"`
		}
		require.NoError(t, json.Unmarshal([]byte(getTextResult(t, result).Text), &response))
		require.Len(t, response.Items, 1)
		assert.Equal(t, map[string]any{
			"id": "job-1", "name": "test", "state": "failed", "command": "go test ./...", "exit_status": float64(1),
			"soft_failed": true, "signal_reason": "agent_stop", "step_key": "test", "step_id": "step-1",
			"retries_count": float64(1), "retry_source": map[string]any{"job_id": "job-0", "retry_type": "manual"},
		}, response.Items[0])
	})

	t.Run("TriggerFailureReasonFromWire", func(t *testing.T) {
		const payload = `{"items":[
			{"id":"missing-pipeline","type":"trigger","state":"failed","trigger_failed_reason":"Pipeline \"deploy\" does not exist"},
			{"id":"permission","type":"trigger","state":"failed","trigger_failed_reason":"Trigger permission denied"},
			{"id":"creator","type":"trigger","state":"failed","trigger_failed_reason":"Build creation failed:\ninvalid branch"},
			{"id":"no-reason","type":"trigger","state":"failed","trigger_failed_reason":null},
			{"id":"script","type":"script","state":"passed"}
		],"links":{}}`
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, http.MethodGet, r.Method)
			assert.Equal(t, "/v2/organizations/org/pipelines/pipeline/builds/123/jobs", r.URL.Path)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(payload))
		}))
		t.Cleanup(srv.Close)
		client, err := buildkite.NewOpts(buildkite.WithBaseURL(srv.URL))
		require.NoError(t, err)
		ctx := ContextWithDeps(context.Background(), ToolDependencies{JobsClient: client.Jobs})

		for _, level := range []string{"", "summary", "detailed", "full"} {
			t.Run("DetailLevel="+level, func(t *testing.T) {
				_, handler, _ := ListJobs()
				result, _, err := handler(ctx, createMCPRequest(t, nil), ListJobsArgs{
					OrgSlug: "org", PipelineSlug: "pipeline", BuildNumber: "123", DetailLevel: level,
				})
				require.NoError(t, err)
				require.False(t, result.IsError)
				text := getTextResult(t, result).Text
				requireJSONPathEqual(t, text, `Pipeline "deploy" does not exist`, "items", 0, "trigger_failed_reason")
				requireJSONPathEqual(t, text, "Trigger permission denied", "items", 1, "trigger_failed_reason")
				requireJSONPathEqual(t, text, "Build creation failed:\ninvalid branch", "items", 2, "trigger_failed_reason")
				var response struct {
					Items []map[string]any `json:"items"`
				}
				require.NoError(t, json.Unmarshal([]byte(text), &response))
				require.Len(t, response.Items, 5)
				require.NotContains(t, response.Items[3], "trigger_failed_reason")
				require.NotContains(t, response.Items[4], "trigger_failed_reason")
			})
		}
	})

	t.Run("NamesFromWire", func(t *testing.T) {
		const payload = `{"items":[
			{"id":"manual-job","type":"manual","label":"Update branch or run CI anyway","state":"blocked","step_key":"branch-freshness-override","unblockable":true},
			{"id":"command-job","type":"script","name":"Run tests","label":"Do not replace the name","command":"go test ./...","state":"passed"},
			{"id":"unnamed-job","state":"waiting"}
		]}`

		for _, level := range []string{"", "summary", "detailed", "full"} {
			t.Run("DetailLevel="+level, func(t *testing.T) {
				var list buildkite.JobsList
				require.NoError(t, json.Unmarshal([]byte(payload), &list))
				mockJobs := &MockJobsClient{
					ListByBuildFunc: func(ctx context.Context, org string, pipeline string, buildNumber string, opt *buildkite.JobsListOptions) (buildkite.JobsList, *buildkite.Response, error) {
						return list, &buildkite.Response{}, nil
					},
				}
				ctx := ContextWithDeps(context.Background(), ToolDependencies{JobsClient: mockJobs})
				_, handler, _ := ListJobs()
				result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), ListJobsArgs{
					OrgSlug: "test-org", PipelineSlug: "test-pipeline", BuildNumber: "123", DetailLevel: level,
				})
				require.NoError(t, err)

				var jobs buildkite.JobsList
				require.NoError(t, json.Unmarshal([]byte(getTextResult(t, result).Text), &jobs))
				require.Len(t, jobs.Items, 3)
				if level == "full" {
					assert.Empty(t, jobs.Items[0].Name)
					assert.Equal(t, "Update branch or run CI anyway", jobs.Items[0].Label)
				} else {
					assert.Equal(t, "Update branch or run CI anyway", jobs.Items[0].Name)
				}
				assert.Equal(t, "blocked", jobs.Items[0].State)
				assert.Equal(t, "branch-freshness-override", jobs.Items[0].StepKey)
				assert.Equal(t, "Run tests", jobs.Items[1].Name)
				assert.Equal(t, "go test ./...", jobs.Items[1].Command)
				assert.Empty(t, jobs.Items[2].Name)
			})
		}
	})

	t.Run("SummaryIncludesBrokenReasonForBrokenJobs", func(t *testing.T) {
		mockJobs := &MockJobsClient{
			ListByBuildFunc: func(ctx context.Context, org string, pipeline string, buildNumber string, opt *buildkite.JobsListOptions) (buildkite.JobsList, *buildkite.Response, error) {
				return buildkite.JobsList{Items: []buildkite.Job{{
					ID:           "job-deploy",
					Name:         ":rocket: Deploy",
					State:        "broken",
					Command:      "scripts/deploy.sh",
					BrokenReason: "conditional_failed",
					StepKey:      "deploy",
				}}}, &buildkite.Response{}, nil
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{JobsClient: mockJobs})
		_, handler, _ := ListJobs()
		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), ListJobsArgs{
			OrgSlug: "test-org", PipelineSlug: "test-pipeline", BuildNumber: "123", State: "broken",
		})
		require.NoError(t, err)

		var response struct {
			Items []map[string]any `json:"items"`
		}
		require.NoError(t, json.Unmarshal([]byte(getTextResult(t, result).Text), &response))
		require.Len(t, response.Items, 1)
		assert.Equal(t, map[string]any{
			"id": "job-deploy", "name": ":rocket: Deploy", "state": "broken", "command": "scripts/deploy.sh",
			"exit_status": nil, "broken_reason": "conditional_failed", "step_key": "deploy",
		}, response.Items[0])
	})

	t.Run("DetailedExcludesRepeatedInfrastructureFields", func(t *testing.T) {
		timestamp := buildkite.NewTimestamp(time.Date(2026, 7, 17, 6, 46, 58, 0, time.UTC))
		mockJobs := &MockJobsClient{
			ListByBuildFunc: func(ctx context.Context, org string, pipeline string, buildNumber string, opt *buildkite.JobsListOptions) (buildkite.JobsList, *buildkite.Response, error) {
				return buildkite.JobsList{
					Items: []buildkite.Job{{
						ID: "job-1", Name: "test", State: "failed", Command: "go test ./...",
						CreatedAt: timestamp, StartedAt: timestamp, FinishedAt: timestamp,
						Signal: "SIGKILL", SignalReason: "agent_stop", Retried: true,
						RetriedInJobID: "job-2", RetriesCount: 1,
						RetrySource:        &buildkite.JobRetrySource{JobID: "job-0", RetryType: "manual"},
						SoftFailed:         true,
						Unblockable:        true,
						ParallelGroupIndex: intPtr(1), ParallelGroupTotal: intPtr(3),
						BuildURL: "https://api.buildkite.com/v2/builds/123", ClusterID: "cluster-1",
						ClusterQueueURL: "https://api.buildkite.com/v2/queues/queue-1", AgentQueryRules: []string{"queue=test"},
					}},
					Links: buildkite.JobsListLinks{Next: "https://api.buildkite.com/v2/jobs?after=next"},
				}, &buildkite.Response{}, nil
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{JobsClient: mockJobs})
		_, handler, _ := ListJobs()
		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), ListJobsArgs{
			OrgSlug: "test-org", PipelineSlug: "test-pipeline", BuildNumber: "123", DetailLevel: "detailed",
		})
		require.NoError(t, err)

		text := getTextResult(t, result).Text
		var jobs JobListResult[JobDetail]
		require.NoError(t, json.Unmarshal([]byte(text), &jobs))
		require.Len(t, jobs.Items, 1)
		job := jobs.Items[0]
		assert.Equal(t, "job-1", job.ID)
		assert.Equal(t, timestamp, job.CreatedAt)
		assert.Equal(t, timestamp, job.StartedAt)
		assert.Equal(t, timestamp, job.FinishedAt)
		assert.Equal(t, "SIGKILL", job.Signal)
		assert.Equal(t, "agent_stop", job.SignalReason)
		assert.True(t, job.Retried)
		assert.Equal(t, "job-2", job.RetriedInJobID)
		assert.Equal(t, 1, job.RetriesCount)
		assert.Equal(t, &buildkite.JobRetrySource{JobID: "job-0", RetryType: "manual"}, job.RetrySource)
		assert.True(t, job.SoftFailed)
		assert.True(t, job.Unblockable)
		assert.Equal(t, intPtr(1), job.ParallelGroupIndex)
		assert.Equal(t, intPtr(3), job.ParallelGroupTotal)
		assert.Equal(t, buildkite.JobsListLink("https://api.buildkite.com/v2/jobs?after=next"), jobs.Links.Next)
		assert.NotContains(t, text, "build_url")
		assert.NotContains(t, text, "cluster_id")
		assert.NotContains(t, text, "cluster_queue_url")
		assert.NotContains(t, text, "agent_query_rules")
	})

	t.Run("DetailedAgentFields", func(t *testing.T) {
		for _, test := range []struct {
			name         string
			includeAgent bool
			want         buildkite.Agent
		}{
			{name: "IDOnlyByDefault", want: buildkite.Agent{ID: "agent-1"}},
			{name: "FullDetailsWhenRequested", includeAgent: true, want: testJobAgent()},
		} {
			t.Run(test.name, func(t *testing.T) {
				mockJobs := &MockJobsClient{
					ListByBuildFunc: func(ctx context.Context, org string, pipeline string, buildNumber string, opt *buildkite.JobsListOptions) (buildkite.JobsList, *buildkite.Response, error) {
						return buildkite.JobsList{Items: []buildkite.Job{{ID: "job-1", Agent: testJobAgent()}}}, &buildkite.Response{}, nil
					},
				}

				ctx := ContextWithDeps(context.Background(), ToolDependencies{JobsClient: mockJobs})
				_, handler, _ := ListJobs()
				result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), ListJobsArgs{
					OrgSlug: "test-org", PipelineSlug: "test-pipeline", BuildNumber: "123",
					DetailLevel: "detailed", IncludeAgent: test.includeAgent,
				})
				require.NoError(t, err)

				var jobs JobListResult[JobDetail]
				require.NoError(t, json.Unmarshal([]byte(getTextResult(t, result).Text), &jobs))
				require.Len(t, jobs.Items, 1)
				require.NotNil(t, jobs.Items[0].Agent)
				assert.Equal(t, test.want, *jobs.Items[0].Agent)
			})
		}
	})

	t.Run("RedactsUnusedJobFields", func(t *testing.T) {
		mockJobs := &MockJobsClient{
			ListByBuildFunc: func(ctx context.Context, org string, pipeline string, buildNumber string, opt *buildkite.JobsListOptions) (buildkite.JobsList, *buildkite.Response, error) {
				return buildkite.JobsList{
					Items: []buildkite.Job{{
						ID:           "job-1",
						State:        "passed",
						WebURL:       "https://buildkite.com/test-org/test-pipeline/builds/123#job-1",
						RawLogsURL:   "https://api.buildkite.com/v2/logs/raw",
						ArtifactsURL: "https://api.buildkite.com/v2/artifacts",
						LogsURL:      "https://api.buildkite.com/v2/logs",
						GraphQLID:    "graphql-job-id",
					}},
					Links: buildkite.JobsListLinks{Next: "https://api.buildkite.com/v2/...?after=cursor2"},
				}, &buildkite.Response{Response: &http.Response{StatusCode: 200}}, nil
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{JobsClient: mockJobs})
		_, handler, _ := ListJobs()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), ListJobsArgs{
			OrgSlug:      "test-org",
			PipelineSlug: "test-pipeline",
			BuildNumber:  "123",
			DetailLevel:  "full",
		})
		require.NoError(t, err)

		var jobs buildkite.JobsList
		require.NoError(t, json.Unmarshal([]byte(getTextResult(t, result).Text), &jobs))
		require.Len(t, jobs.Items, 1)
		assert.Equal(t, "job-1", jobs.Items[0].ID)
		assert.Equal(t, "passed", jobs.Items[0].State)
		assert.Equal(t, "https://api.buildkite.com/v2/...?after=cursor2", string(jobs.Links.Next))
		assert.Empty(t, jobs.Items[0].WebURL)
		assert.Empty(t, jobs.Items[0].RawLogsURL)
		assert.Empty(t, jobs.Items[0].ArtifactsURL)
		assert.Empty(t, jobs.Items[0].LogsURL)
		assert.Empty(t, jobs.Items[0].GraphQLID)
	})

	t.Run("DefaultsToAgentIDOnly", func(t *testing.T) {
		mockJobs := &MockJobsClient{
			ListByBuildFunc: func(ctx context.Context, org string, pipeline string, buildNumber string, opt *buildkite.JobsListOptions) (buildkite.JobsList, *buildkite.Response, error) {
				return buildkite.JobsList{
					Items: []buildkite.Job{{
						ID:    "job-1",
						State: "passed",
						Agent: testJobAgent(),
					}},
				}, &buildkite.Response{Response: &http.Response{StatusCode: 200}}, nil
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{JobsClient: mockJobs})
		_, handler, _ := ListJobs()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), ListJobsArgs{
			OrgSlug:      "test-org",
			PipelineSlug: "test-pipeline",
			BuildNumber:  "123",
			DetailLevel:  "full",
		})
		require.NoError(t, err)

		var jobs buildkite.JobsList
		require.NoError(t, json.Unmarshal([]byte(getTextResult(t, result).Text), &jobs))
		require.Len(t, jobs.Items, 1)
		assert.Equal(t, "agent-1", jobs.Items[0].Agent.ID)
		assert.Empty(t, jobs.Items[0].Agent.Name)
		assert.Empty(t, jobs.Items[0].Agent.Hostname)
		assert.Empty(t, jobs.Items[0].Agent.Version)
	})

	t.Run("IncludesAgentDetailsWhenRequested", func(t *testing.T) {
		mockJobs := &MockJobsClient{
			ListByBuildFunc: func(ctx context.Context, org string, pipeline string, buildNumber string, opt *buildkite.JobsListOptions) (buildkite.JobsList, *buildkite.Response, error) {
				return buildkite.JobsList{
					Items: []buildkite.Job{{
						ID:    "job-1",
						State: "passed",
						Agent: testJobAgent(),
					}},
				}, &buildkite.Response{Response: &http.Response{StatusCode: 200}}, nil
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{JobsClient: mockJobs})
		_, handler, _ := ListJobs()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), ListJobsArgs{
			OrgSlug:      "test-org",
			PipelineSlug: "test-pipeline",
			BuildNumber:  "123",
			DetailLevel:  "full",
			IncludeAgent: true,
		})
		require.NoError(t, err)

		var jobs buildkite.JobsList
		require.NoError(t, json.Unmarshal([]byte(getTextResult(t, result).Text), &jobs))
		require.Len(t, jobs.Items, 1)
		assert.Equal(t, testJobAgent(), jobs.Items[0].Agent)
	})

	t.Run("InvalidDetailLevel", func(t *testing.T) {
		ctx := ContextWithDeps(context.Background(), ToolDependencies{JobsClient: &MockJobsClient{}})
		_, handler, _ := ListJobs()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), ListJobsArgs{
			OrgSlug: "test-org", PipelineSlug: "test-pipeline", BuildNumber: "123", DetailLevel: "verbose",
		})
		require.NoError(t, err)
		assert.Contains(t, getTextResult(t, result).Text, "detail_level must be 'summary', 'detailed', or 'full'")
	})

	t.Run("AfterAndBeforeMutuallyExclusive", func(t *testing.T) {
		ctx := ContextWithDeps(context.Background(), ToolDependencies{JobsClient: &MockJobsClient{}})
		_, handler, _ := ListJobs()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), ListJobsArgs{
			OrgSlug:      "test-org",
			PipelineSlug: "test-pipeline",
			BuildNumber:  "123",
			After:        "a",
			Before:       "b",
		})
		require.NoError(t, err)
		assert.Contains(t, getTextResult(t, result).Text, "mutually exclusive")
	})
}

func TestGetJob(t *testing.T) {
	t.Run("ToolDefinition", func(t *testing.T) {
		tool, handler, scopes := GetJob()
		assert.Equal(t, "get_job", tool.Name)
		assert.Contains(t, tool.Description, "Get a single job")
		assert.True(t, tool.Annotations.ReadOnlyHint)
		assert.Equal(t, []string{"read_builds"}, scopes)
		assert.NotNil(t, handler)
	})

	t.Run("BuildScopedLookup", func(t *testing.T) {
		called := false
		mockJobs := &MockJobsClient{
			GetJobFunc: func(ctx context.Context, org string, pipeline string, buildNumber string, jobID string) (buildkite.Job, *buildkite.Response, error) {
				called = true
				assert.Equal(t, "test-org", org)
				assert.Equal(t, "test-pipeline", pipeline)
				assert.Equal(t, "123", buildNumber)
				assert.Equal(t, "job-456", jobID)
				return buildkite.Job{ID: jobID, State: "passed"}, &buildkite.Response{Response: &http.Response{StatusCode: 200}}, nil
			},
			GetJobByOrgFunc: func(ctx context.Context, org string, jobID string) (buildkite.Job, *buildkite.Response, error) {
				t.Fatal("GetJobByOrg should not be called for a build-scoped lookup")
				return buildkite.Job{}, nil, nil
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{JobsClient: mockJobs})
		_, handler, _ := GetJob()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), GetJobArgs{
			OrgSlug:      "test-org",
			PipelineSlug: "test-pipeline",
			BuildNumber:  "123",
			JobID:        "job-456",
		})
		require.NoError(t, err)
		assert.True(t, called)
		requireJSONPathEqual(t, getTextResult(t, result).Text, "job-456", "id")
	})

	t.Run("RedactsUnusedJobFields", func(t *testing.T) {
		mockJobs := &MockJobsClient{
			GetJobByOrgFunc: func(ctx context.Context, org string, jobID string) (buildkite.Job, *buildkite.Response, error) {
				assert.Equal(t, "test-org", org)
				assert.Equal(t, "job-456", jobID)
				return buildkite.Job{
					ID:           jobID,
					State:        "running",
					WebURL:       "https://buildkite.com/test-org/test-pipeline/builds/123#job-456",
					RawLogsURL:   "https://api.buildkite.com/v2/logs/raw",
					ArtifactsURL: "https://api.buildkite.com/v2/artifacts",
					LogsURL:      "https://api.buildkite.com/v2/logs",
					GraphQLID:    "graphql-job-id",
				}, &buildkite.Response{Response: &http.Response{StatusCode: 200}}, nil
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{JobsClient: mockJobs})
		_, handler, _ := GetJob()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), GetJobArgs{
			OrgSlug: "test-org",
			JobID:   "job-456",
		})
		require.NoError(t, err)

		var job buildkite.Job
		require.NoError(t, json.Unmarshal([]byte(getTextResult(t, result).Text), &job))
		assert.Equal(t, "job-456", job.ID)
		assert.Equal(t, "running", job.State)
		assert.Empty(t, job.WebURL)
		assert.Empty(t, job.RawLogsURL)
		assert.Empty(t, job.ArtifactsURL)
		assert.Empty(t, job.LogsURL)
		assert.Empty(t, job.GraphQLID)
	})

	t.Run("DefaultsToAgentIDOnly", func(t *testing.T) {
		mockJobs := &MockJobsClient{
			GetJobByOrgFunc: func(ctx context.Context, org string, jobID string) (buildkite.Job, *buildkite.Response, error) {
				return buildkite.Job{
					ID:    jobID,
					State: "running",
					Agent: testJobAgent(),
				}, &buildkite.Response{Response: &http.Response{StatusCode: 200}}, nil
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{JobsClient: mockJobs})
		_, handler, _ := GetJob()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), GetJobArgs{
			OrgSlug: "test-org",
			JobID:   "job-456",
		})
		require.NoError(t, err)

		var job buildkite.Job
		require.NoError(t, json.Unmarshal([]byte(getTextResult(t, result).Text), &job))
		assert.Equal(t, "agent-1", job.Agent.ID)
		assert.Empty(t, job.Agent.Name)
		assert.Empty(t, job.Agent.Hostname)
		assert.Empty(t, job.Agent.Version)
	})

	t.Run("IncludesAgentDetailsWhenRequested", func(t *testing.T) {
		mockJobs := &MockJobsClient{
			GetJobByOrgFunc: func(ctx context.Context, org string, jobID string) (buildkite.Job, *buildkite.Response, error) {
				return buildkite.Job{
					ID:    jobID,
					State: "running",
					Agent: testJobAgent(),
				}, &buildkite.Response{Response: &http.Response{StatusCode: 200}}, nil
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{JobsClient: mockJobs})
		_, handler, _ := GetJob()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), GetJobArgs{
			OrgSlug:      "test-org",
			JobID:        "job-456",
			IncludeAgent: true,
		})
		require.NoError(t, err)

		var job buildkite.Job
		require.NoError(t, json.Unmarshal([]byte(getTextResult(t, result).Text), &job))
		assert.Equal(t, testJobAgent(), job.Agent)
	})

	t.Run("OrgScopedLookup", func(t *testing.T) {
		called := false
		mockJobs := &MockJobsClient{
			GetJobByOrgFunc: func(ctx context.Context, org string, jobID string) (buildkite.Job, *buildkite.Response, error) {
				called = true
				assert.Equal(t, "test-org", org)
				assert.Equal(t, "job-456", jobID)
				return buildkite.Job{ID: jobID, State: "running"}, &buildkite.Response{Response: &http.Response{StatusCode: 200}}, nil
			},
			GetJobFunc: func(ctx context.Context, org string, pipeline string, buildNumber string, jobID string) (buildkite.Job, *buildkite.Response, error) {
				t.Fatal("GetJob should not be called for an org-scoped lookup")
				return buildkite.Job{}, nil, nil
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{JobsClient: mockJobs})
		_, handler, _ := GetJob()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), GetJobArgs{
			OrgSlug: "test-org",
			JobID:   "job-456",
		})
		require.NoError(t, err)
		assert.True(t, called)
		requireJSONPathEqual(t, getTextResult(t, result).Text, "running", "state")
	})

	t.Run("PartialBuildScopeIsRejected", func(t *testing.T) {
		ctx := ContextWithDeps(context.Background(), ToolDependencies{JobsClient: &MockJobsClient{}})
		_, handler, _ := GetJob()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), GetJobArgs{
			OrgSlug:      "test-org",
			JobID:        "job-456",
			PipelineSlug: "test-pipeline", // build_number missing
		})
		require.NoError(t, err)
		assert.Contains(t, getTextResult(t, result).Text, "provide both")
	})
}

func TestGetJobConcurrency(t *testing.T) {
	// Exercise the real typed SDK: nulls, identity links and response metadata must
	// survive decoding and tool serialization, not just Go-to-Go mock assignment.
	const metadata = `"order":["scheduled_at","position","id"],"scope":"subset_of_active_jobs_ahead_within_callers_scope_and_internal_limit","notice":"Submission order is not execution order. This is not a complete list of jobs holding up this job because of concurrency limits; an empty list does not establish that there are no blockers."`
	const group = `{"id":"fe954d1d-cd44-4264-9d64-2d6e9c783076","key":"deploy/prod","scope":"custom","cluster_id":null}`
	const items = `[
		{"id":"019a0000-0000-7000-8000-000000000002","name":"Deploy production","state":"running","web_url":"https://buildkite.com/acme/deploy/builds/41#019a0000-0000-7000-8000-000000000002","pipeline_name":"Deploy","build_number":41,"current_state_since":"2026-11-01T13:00:26.051Z","concurrency_limit":7,"concurrency_method":"eager","priority":{"number":-4}},
		{"id":"019a0000-0000-7000-8000-000000000001","name":"Release","state":"limited","web_url":"https://buildkite.com/acme/release/builds/73#019a0000-0000-7000-8000-000000000001","pipeline_name":"Release","build_number":73,"current_state_since":null,"concurrency_limit":2,"concurrency_method":"ordered","priority":{"number":8}},
		{"id":"019a0000-0000-7000-8000-000000000004","name":"Historical deploy","state":"waiting","web_url":"https://buildkite.com/acme/deploy/builds/40#019a0000-0000-7000-8000-000000000004","pipeline_name":"Deploy","build_number":40,"current_state_since":null,"concurrency_limit":null,"concurrency_method":null,"priority":{"number":0}}
	]`
	for _, tt := range []struct{ name, payload string }{
		{"limited with visible predecessors", `{"concurrency_group":` + group + `,"concurrency_limit":3,"state":"limited","jobs_ahead":{"items":` + items + `,` + metadata + `}}`},
		{"limited with empty items", `{"concurrency_group":` + group + `,"concurrency_limit":3,"state":"limited","jobs_ahead":{"items":[],` + metadata + `}}`},
		{"non-limited retains step configuration", `{"concurrency_group":{"id":"fe954d1d-cd44-4264-9d64-2d6e9c783076","key":"step-key","scope":"step","cluster_id":"f9249739-fafe-4cde-a742-33ff8788b5ba"},"concurrency_limit":2,"state":"passed","jobs_ahead":{"items":[],` + metadata + `}}`},
		{"no concurrency", `{"concurrency_group":null,"concurrency_limit":null,"state":"scheduled","jobs_ahead":{"items":[],` + metadata + `}}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodGet, r.Method)
				assert.Equal(t, "/v2/organizations/acme/jobs/019a0000-0000-7000-8000-000000000003/concurrency", r.URL.Path)
				assert.Empty(t, r.URL.RawQuery, "this bounded read has no pagination")
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tt.payload))
			}))
			t.Cleanup(srv.Close)
			client, err := buildkite.NewOpts(buildkite.WithBaseURL(srv.URL))
			require.NoError(t, err)
			ctx := ContextWithDeps(context.Background(), ToolDependencies{JobsClient: client.Jobs})
			_, handler, _ := GetJobConcurrency()
			result, _, err := handler(ctx, createMCPRequest(t, nil), GetJobConcurrencyArgs{
				OrgSlug: "acme", JobID: "019a0000-0000-7000-8000-000000000003",
			})
			require.NoError(t, err)
			require.False(t, result.IsError)
			require.JSONEq(t, tt.payload, getTextResult(t, result).Text)
		})
	}

	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"message":"concurrency unavailable"}`))
			}))
			t.Cleanup(srv.Close)
			client, err := buildkite.NewOpts(buildkite.WithBaseURL(srv.URL))
			require.NoError(t, err)
			ctx := ContextWithDeps(context.Background(), ToolDependencies{JobsClient: client.Jobs})
			_, handler, _ := GetJobConcurrency()
			result, _, err := handler(ctx, createMCPRequest(t, nil), GetJobConcurrencyArgs{OrgSlug: "acme", JobID: "target"})
			if status == http.StatusUnauthorized {
				require.ErrorIs(t, err, ErrUnauthorized)
				require.Nil(t, result)
			} else {
				require.NoError(t, err)
				require.True(t, result.IsError)
				require.Contains(t, getTextResult(t, result).Text, "concurrency unavailable")
			}
		})
	}
}

// TestJobSignalDecodesFromWire guards against the Signal field drifting back to a
// numeric type. The REST API sends the symbolic signal name (the agent sets it via
// process.SignalString), so a *int typed field fails the whole response with
// "cannot unmarshal string into Go struct field Job.items.signal of type int" —
// one signal-killed job in a large build takes out every other job with it.
//
// The other tests in this file build buildkite.Job values directly through the
// mock, which never exercises JSON decoding; this one starts from wire bytes.
func TestJobSignalDecodesFromWire(t *testing.T) {
	t.Parallel()

	const payload = `{"items":[
		{"id":"job-1","state":"timed_out","signal":"SIGKILL","signal_reason":"timed_out"},
		{"id":"job-2","state":"failed","signal":"SIGTERM","signal_reason":"agent_stop"},
		{"id":"job-3","state":"passed","signal":null},
		{"id":"job-4","state":"passed"}
	]}`

	var list buildkite.JobsList
	require.NoError(t, json.Unmarshal([]byte(payload), &list))
	require.Len(t, list.Items, 4)
	assert.Equal(t, "SIGKILL", list.Items[0].Signal)
	assert.Equal(t, "SIGTERM", list.Items[1].Signal)
	assert.Empty(t, list.Items[2].Signal, "explicit null should decode to the zero value")
	assert.Empty(t, list.Items[3].Signal, "absent signal should decode to the zero value")

	// And that the decoded name survives the passthrough into the tool response.
	mockJobs := &MockJobsClient{
		ListByBuildFunc: func(ctx context.Context, org string, pipeline string, buildNumber string, opt *buildkite.JobsListOptions) (buildkite.JobsList, *buildkite.Response, error) {
			return list, &buildkite.Response{}, nil
		},
	}

	ctx := ContextWithDeps(context.Background(), ToolDependencies{JobsClient: mockJobs})
	_, handler, _ := ListJobs()
	result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), ListJobsArgs{
		OrgSlug: "test-org", PipelineSlug: "test-pipeline", BuildNumber: "123", DetailLevel: "detailed",
	})
	require.NoError(t, err)

	var jobs JobListResult[JobDetail]
	require.NoError(t, json.Unmarshal([]byte(getTextResult(t, result).Text), &jobs))
	require.Len(t, jobs.Items, 4)
	assert.Equal(t, "SIGKILL", jobs.Items[0].Signal)
	assert.Equal(t, "SIGTERM", jobs.Items[1].Signal)
	assert.Empty(t, jobs.Items[2].Signal)
}

func TestCancelJob(t *testing.T) {
	t.Run("ToolDefinition", func(t *testing.T) {
		tool, _, scopes := CancelJob()
		assert.Equal(t, "cancel_job", tool.Name)
		assert.Contains(t, tool.Description, "cancel_build")
		assert.False(t, tool.Annotations.ReadOnlyHint)
		assert.Equal(t, boolPtr(true), tool.Annotations.DestructiveHint)
		assert.Equal(t, []string{"write_builds"}, scopes)
	})

	// cancelJobServer serves the Buildkite REST API through the real SDK client so
	// the tests cover the method and path sent for each endpoint form.
	cancelJobServer := func(t *testing.T, status int, body string) (context.Context, *[]string) {
		t.Helper()
		var requests []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests = append(requests, r.Method+" "+r.URL.EscapedPath())
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}))
		t.Cleanup(srv.Close)

		client, err := buildkite.NewOpts(buildkite.WithTokenAuth("fake-token"), buildkite.WithBaseURL(srv.URL))
		require.NoError(t, err)

		return ContextWithDeps(context.Background(), ToolDependencies{JobsClient: client.Jobs}), &requests
	}

	tests := []struct {
		name        string
		args        CancelJobArgs
		wantRequest string
	}{
		{
			name:        "build scoped",
			args:        CancelJobArgs{OrgSlug: "test-org", PipelineSlug: "test-pipeline", BuildNumber: "123", JobID: "job-456"},
			wantRequest: "PUT /v2/organizations/test-org/pipelines/test-pipeline/builds/123/jobs/job-456/cancel",
		},
		{
			name:        "organization scoped",
			args:        CancelJobArgs{OrgSlug: "test-org", JobID: "job-456"},
			wantRequest: "PUT /v2/organizations/test-org/jobs/job-456/cancel",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, requests := cancelJobServer(t, http.StatusOK, `{"id":"job-456","type":"script","state":"canceling","agent":{"id":"agent-1","name":"agent-name"},"web_url":"https://buildkite.com/x"}`)
			_, handler, _ := CancelJob()

			result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), tt.args)
			require.NoError(t, err)
			require.False(t, result.IsError, getTextResult(t, result).Text)
			assert.Equal(t, []string{tt.wantRequest}, *requests)

			var job buildkite.Job
			require.NoError(t, json.Unmarshal([]byte(getTextResult(t, result).Text), &job))
			assert.Equal(t, "canceling", job.State)
			assert.Equal(t, buildkite.Agent{ID: "agent-1"}, job.Agent)
			assert.Empty(t, job.WebURL)
		})
	}

	t.Run("SurfacesAPIError", func(t *testing.T) {
		ctx, _ := cancelJobServer(t, http.StatusUnprocessableEntity, `{"message":"This job is already being canceled"}`)
		_, handler, _ := CancelJob()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), CancelJobArgs{OrgSlug: "test-org", JobID: "job-456"})
		require.NoError(t, err)
		assert.True(t, result.IsError)
		assert.Contains(t, getTextResult(t, result).Text, "This job is already being canceled")
	})

	for name, args := range map[string]CancelJobArgs{
		"RequiresPipelineAndBuildTogether": {OrgSlug: "test-org", PipelineSlug: "test-pipeline", JobID: "job-456"},
		// Without this check, PUT .../builds/123/jobs/../../124/cancel would cancel build 124.
		"RejectsPathSeparatorInJobID": {OrgSlug: "test-org", PipelineSlug: "test-pipeline", BuildNumber: "123", JobID: "../../124"},
		// Without this check, PUT .../builds/123/jobs/../cancel would cancel build 123.
		"RejectsDotSegmentJobID": {OrgSlug: "test-org", PipelineSlug: "test-pipeline", BuildNumber: "123", JobID: ".."},
		// Without this check, the SDK decodes %2f and splits at '?', sending PUT .../builds/123/cancel?ignored=/jobs/job-456/cancel.
		"RejectsEncodedSeparatorInBuildNumber": {OrgSlug: "test-org", PipelineSlug: "test-pipeline", BuildNumber: "123%2fcancel?ignored=", JobID: "job-456"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, requests := cancelJobServer(t, http.StatusOK, `{}`)
			_, handler, _ := CancelJob()

			result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), args)
			require.NoError(t, err)
			assert.True(t, result.IsError)
			assert.Empty(t, *requests)
		})
	}
}

// No job tool should let a URL delimiter in a path identifier change the API
// endpoint. Test through the real SDK, which parses and decodes the path.
func TestJobHandlersRejectRedirectingIdentifiers(t *testing.T) {
	tests := []struct {
		name  string
		field string
		call  func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, any, error)
	}{
		{"list_jobs", "build_number", func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, any, error) {
			_, handler, _ := ListJobs()
			return handler(ctx, req, ListJobsArgs{OrgSlug: "acme", PipelineSlug: "web", BuildNumber: "123%2fcancel?x="})
		}},
		{"get_job_by_org", "job_id", func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, any, error) {
			_, handler, _ := GetJob()
			return handler(ctx, req, GetJobArgs{OrgSlug: "acme", JobID: "../other"})
		}},
		{"get_job_by_build", "pipeline_slug", func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, any, error) {
			_, handler, _ := GetJob()
			return handler(ctx, req, GetJobArgs{OrgSlug: "acme", PipelineSlug: "web%2fother", BuildNumber: "123", JobID: "job-1"})
		}},
		{"get_job_concurrency", "job_id", func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, any, error) {
			_, handler, _ := GetJobConcurrency()
			return handler(ctx, req, GetJobConcurrencyArgs{OrgSlug: "acme", JobID: ".."})
		}},
		{"get_job_diagnostics", "org_slug", func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, any, error) {
			_, handler, _ := GetJobDiagnostics()
			return handler(ctx, req, GetJobDiagnosticsArgs{OrgSlug: "acme/other", JobID: "job-1"})
		}},
		{"unblock_job", "build_number", func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, any, error) {
			_, handler, _ := UnblockJob()
			return handler(ctx, req, UnblockJobArgs{OrgSlug: "acme", PipelineSlug: "web", BuildNumber: "123%2fcancel?x=", JobID: "job-1"})
		}},
		{"retry_job", "build_number", func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, any, error) {
			_, handler, _ := RetryJob()
			return handler(ctx, req, RetryJobArgs{OrgSlug: "acme", PipelineSlug: "web", BuildNumber: "123%2frebuild?x=", JobID: "job-1"})
		}},
		{"get_job_env", "job_id", func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, any, error) {
			_, handler, _ := GetJobEnvironmentVariables()
			return handler(ctx, req, GetJobEnvironmentVariablesArgs{OrgSlug: "acme", PipelineSlug: "web", BuildNumber: "123", JobID: "job-1?x="})
		}},
		{"retry_failed_jobs", "build_number", func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, any, error) {
			_, handler, _ := RetryFailedJobs()
			return handler(ctx, req, RetryFailedJobsArgs{OrgSlug: "acme", PipelineSlug: "web", BuildNumber: "123%2fcancel?x="})
		}},
		// The request path is escaped with url.PathEscape, but go-buildkite decodes
		// it again, so this would send GET .../jobs/job-1/../../../../other/....
		{"get_job_error_tail", "job_id", func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, any, error) {
			_, handler, _ := GetJobErrorTail()
			return handler(ctx, req, GetJobErrorTailArgs{OrgSlug: "acme", PipelineSlug: "web", BuildNumber: "123", JobID: "job-1/../../../../other"})
		}},
		// Identifiers parsed from a URL are checked before the step lookup lists jobs.
		{"get_job_error_tail_url", "pipeline_slug", func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, any, error) {
			_, handler, _ := GetJobErrorTail()
			return handler(ctx, req, GetJobErrorTailArgs{URL: "https://buildkite.com/acme/%2E%2E/builds/123?sid=0190f2a1-0000-4000-8000-000000000001"})
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{}`))
			}))
			t.Cleanup(srv.Close)
			client, err := buildkite.NewOpts(buildkite.WithTokenAuth("fake-token"), buildkite.WithBaseURL(srv.URL))
			require.NoError(t, err)
			ctx := ContextWithDeps(context.Background(), ToolDependencies{
				JobsClient:          client.Jobs,
				ProgramStatusClient: &BuildkiteClientAdapter{Client: client},
			})

			result, _, err := tt.call(ctx, createMCPRequest(t, nil))
			require.NoError(t, err)
			require.True(t, result.IsError)
			require.Contains(t, getTextResult(t, result).Text, "'"+tt.field+"' may contain only")
			require.Zero(t, requests.Load(), "a rejected identifier must not make an API request")
		})
	}
}
