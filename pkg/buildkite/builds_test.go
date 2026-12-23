package buildkite

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/buildkite/go-buildkite/v5"
	"github.com/stretchr/testify/require"
)

type MockBuildsClient struct {
	ListByOrgFunc      func(ctx context.Context, org string, opt *buildkite.BuildsListOptions) ([]buildkite.Build, *buildkite.Response, error)
	ListByPipelineFunc func(ctx context.Context, org string, pipeline string, opt *buildkite.BuildsListOptions) ([]buildkite.Build, *buildkite.Response, error)
	GetFunc            func(ctx context.Context, org string, pipeline string, id string, opt *buildkite.BuildGetOptions) (buildkite.Build, *buildkite.Response, error)
	CreateFunc         func(ctx context.Context, org string, pipeline string, b buildkite.CreateBuild) (buildkite.Build, *buildkite.Response, error)
	CancelFunc         func(ctx context.Context, org, pipeline, buildNumber string) (buildkite.Build, error)
	RebuildFunc        func(ctx context.Context, org, pipeline, buildNumber string) (buildkite.Build, error)
}

func (m *MockBuildsClient) Get(ctx context.Context, org string, pipeline string, id string, opt *buildkite.BuildGetOptions) (buildkite.Build, *buildkite.Response, error) {
	if m.GetFunc != nil {
		return m.GetFunc(ctx, org, pipeline, id, opt)
	}
	return buildkite.Build{}, nil, nil
}

func (m *MockBuildsClient) ListByOrg(ctx context.Context, org string, opt *buildkite.BuildsListOptions) ([]buildkite.Build, *buildkite.Response, error) {
	if m.ListByOrgFunc != nil {
		return m.ListByOrgFunc(ctx, org, opt)
	}
	return nil, nil, nil
}

func (m *MockBuildsClient) ListByPipeline(ctx context.Context, org string, pipeline string, opt *buildkite.BuildsListOptions) ([]buildkite.Build, *buildkite.Response, error) {
	if m.ListByPipelineFunc != nil {
		return m.ListByPipelineFunc(ctx, org, pipeline, opt)
	}
	return nil, nil, nil
}

func (m *MockBuildsClient) Create(ctx context.Context, org string, pipeline string, b buildkite.CreateBuild) (buildkite.Build, *buildkite.Response, error) {
	if m.CreateFunc != nil {
		return m.CreateFunc(ctx, org, pipeline, b)
	}
	return buildkite.Build{}, nil, nil
}

func (m *MockBuildsClient) Cancel(ctx context.Context, org, pipeline, buildNumber string) (buildkite.Build, error) {
	if m.CancelFunc != nil {
		return m.CancelFunc(ctx, org, pipeline, buildNumber)
	}
	return buildkite.Build{}, nil
}

func (m *MockBuildsClient) Rebuild(ctx context.Context, org, pipeline, buildNumber string) (buildkite.Build, error) {
	if m.RebuildFunc != nil {
		return m.RebuildFunc(ctx, org, pipeline, buildNumber)
	}
	return buildkite.Build{}, nil
}

var _ BuildsClient = (*MockBuildsClient)(nil)

func TestGetBuild(t *testing.T) {
	t.Run("ToolDefinition", func(t *testing.T) {
		tool, handler, scopes := GetBuild()
		require.Equal(t, "get_build", tool.Name)
		require.True(t, tool.Annotations.ReadOnlyHint)
		require.Equal(t, []string{"read_builds"}, scopes)
		require.NotNil(t, handler)
	})

	t.Run("ReturnsBuildAndExcludesJobs", func(t *testing.T) {
		assert := require.New(t)

		var capturedOptions *buildkite.BuildGetOptions
		var capturedAnnotationOptions *buildkite.AnnotationListOptions
		client := &MockBuildsClient{
			GetFunc: func(ctx context.Context, org string, pipeline string, id string, opt *buildkite.BuildGetOptions) (buildkite.Build, *buildkite.Response, error) {
				capturedOptions = opt
				assert.Equal("org", org)
				assert.Equal("pipeline", pipeline)
				assert.Equal("1", id)
				return buildkite.Build{
					ID:           "123",
					Number:       1,
					State:        "canceled",
					Branch:       "gh-readonly-queue/main/pr-42-abcdef",
					MergeQueue:   &buildkite.MergeQueue{BaseBranch: "main"},
					CancelReason: stringPtr("merge_group_destroyed"),
					Env: map[string]any{
						"SECRET_TOKEN": "redacted",
					},
					Jobs: []buildkite.Job{{
						ID: "job-1",
					}},
					Pipeline: &buildkite.Pipeline{
						ID:            "pipeline-1",
						Configuration: "steps:\n  - command: echo secret",
						Env:           map[string]any{"PIPELINE_SECRET": "redacted"},
					},
					CreatedAt: &buildkite.Timestamp{},
					Creator:   buildkite.Creator{ID: "user-uuid", Name: "Jane", AvatarURL: "https://example.com/a.png"},
				}, &buildkite.Response{
					Response: &http.Response{StatusCode: 200},
				}, nil
			},
		}

		annotationsClient := &MockAnnotationsClient{
			ListByBuildFunc: func(ctx context.Context, org, pipelineSlug, buildNumber string, opts *buildkite.AnnotationListOptions) ([]buildkite.Annotation, *buildkite.Response, error) {
				capturedAnnotationOptions = opts
				assert.Equal("org", org)
				assert.Equal("pipeline", pipelineSlug)
				assert.Equal("1", buildNumber)
				return []buildkite.Annotation{
					{ID: "annotation-1", Context: "test-results", Style: "error", Scope: "build", Priority: 5, Body: "large body", BodyHTML: "<p>large body</p>"},
					{ID: "annotation-2", Context: "lint", Style: "warning", Scope: "job", JobID: "job-2", Priority: 3, Body: "another large body", BodyHTML: "<p>another large body</p>"},
				}, &buildkite.Response{
					Response: &http.Response{StatusCode: 200},
					NextPage: 2,
				}, nil
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{BuildsClient: client, AnnotationsClient: annotationsClient})
		_, handler, _ := GetBuild()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), GetBuildArgs{
			OrgSlug:      "org",
			PipelineSlug: "pipeline",
			BuildNumber:  "1",
		})
		assert.NoError(err)

		text := getTextResult(t, result).Text
		requireJSONPathEqual(t, text, "123", "id")
		requireJSONPathEqual(t, text, 1, "number")
		requireJSONPathEqual(t, text, "canceled", "state")
		requireJSONPathEqual(t, text, "gh-readonly-queue/main/pr-42-abcdef", "branch")
		requireJSONPathEqual(t, text, "main", "merge_queue", "base_branch")
		requireJSONPathEqual(t, text, "merge_group_destroyed", "cancel_reason")
		// Build detail keeps the full creator, unlike list summaries.
		requireJSONPathEqual(t, text, "user-uuid", "creator", "id")
		requireJSONPathEqual(t, text, "https://example.com/a.png", "creator", "avatar_url")
		// Job detail lives in list_jobs/get_job, not here.
		assert.NotContains(text, `"jobs":`)
		// Build env and pipeline config are intentionally omitted from read_builds.
		assert.NotContains(text, `"env":`)
		assert.NotContains(text, `"pipeline":`)
		assert.NotContains(text, "SECRET_TOKEN")
		assert.NotContains(text, "PIPELINE_SECRET")
		assert.NotContains(text, "steps:")
		requireJSONPathEqual(t, text, "test-results", "annotations", 0, "context")
		requireJSONPathEqual(t, text, "lint", "annotations", 1, "context")
		requireJSONPathEqual(t, text, "job-2", "annotations", 1, "job_id")
		requireJSONPathEqual(t, text, true, "annotations_truncated")
		assert.NotContains(text, "large body")
		assert.NotContains(text, "body_html")
		assert.NotContains(text, `"body"`)

		// The handler must exclude jobs and pipeline detail from the API request.
		require.NotNil(t, capturedOptions)
		assert.True(capturedOptions.ExcludeJobs)
		assert.True(capturedOptions.ExcludePipeline)
		assert.True(capturedOptions.IncludeTestEngine)

		require.NotNil(t, capturedAnnotationOptions)
		assert.Equal(1, capturedAnnotationOptions.Page)
		assert.Equal(100, capturedAnnotationOptions.PerPage)
		assert.Equal("all", capturedAnnotationOptions.Scope)
		require.NotNil(t, capturedAnnotationOptions.OmitBody)
		assert.True(*capturedAnnotationOptions.OmitBody)
	})

	t.Run("ReturnsEmptyAnnotationList", func(t *testing.T) {
		assert := require.New(t)

		buildsClient := &MockBuildsClient{
			GetFunc: func(ctx context.Context, org string, pipeline string, id string, opt *buildkite.BuildGetOptions) (buildkite.Build, *buildkite.Response, error) {
				return buildkite.Build{
					ID:       "123",
					Number:   1,
					MetaData: map[string]string{"body": "<script>evil()</script>metadata"},
				}, &buildkite.Response{Response: &http.Response{StatusCode: 200}}, nil
			},
		}
		annotationsClient := &MockAnnotationsClient{
			ListByBuildFunc: func(ctx context.Context, org, pipelineSlug, buildNumber string, opts *buildkite.AnnotationListOptions) ([]buildkite.Annotation, *buildkite.Response, error) {
				return nil, &buildkite.Response{Response: &http.Response{StatusCode: 200}}, nil
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{BuildsClient: buildsClient, AnnotationsClient: annotationsClient})
		_, handler, _ := GetBuild()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), GetBuildArgs{
			OrgSlug:      "org",
			PipelineSlug: "pipeline",
			BuildNumber:  "1",
		})
		assert.NoError(err)
		requireJSONPathEqual(t, getTextResult(t, result).Text, []any{}, "annotations")
		requireJSONPathEqual(t, getTextResult(t, result).Text, "metadata", "meta_data", "body")
		assert.NotContains(getTextResult(t, result).Text, `"annotations_truncated"`)
		assert.NotContains(getTextResult(t, result).Text, `"merge_queue"`)
		assert.NotContains(getTextResult(t, result).Text, `"cancel_reason"`)
	})

	t.Run("AnnotationAPIError", func(t *testing.T) {
		assert := require.New(t)

		buildsClient := &MockBuildsClient{
			GetFunc: func(ctx context.Context, org string, pipeline string, id string, opt *buildkite.BuildGetOptions) (buildkite.Build, *buildkite.Response, error) {
				return buildkite.Build{ID: "123", Number: 1}, &buildkite.Response{Response: &http.Response{StatusCode: 200}}, nil
			},
		}
		annotationsClient := &MockAnnotationsClient{
			ListByBuildFunc: func(ctx context.Context, org, pipelineSlug, buildNumber string, opts *buildkite.AnnotationListOptions) ([]buildkite.Annotation, *buildkite.Response, error) {
				return nil, nil, &buildkite.ErrorResponse{
					RawBody:  []byte("annotations unavailable"),
					Response: &http.Response{StatusCode: 503},
				}
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{BuildsClient: buildsClient, AnnotationsClient: annotationsClient})
		_, handler, _ := GetBuild()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), GetBuildArgs{
			OrgSlug:      "org",
			PipelineSlug: "pipeline",
			BuildNumber:  "1",
		})
		assert.NoError(err)
		assert.True(result.IsError)
		assert.Contains(getTextResult(t, result).Text, "annotations unavailable")
	})

	t.Run("APIError", func(t *testing.T) {
		assert := require.New(t)

		client := &MockBuildsClient{
			GetFunc: func(ctx context.Context, org string, pipeline string, id string, opt *buildkite.BuildGetOptions) (buildkite.Build, *buildkite.Response, error) {
				return buildkite.Build{}, nil, &buildkite.ErrorResponse{
					RawBody:  []byte("build not found"),
					Response: &http.Response{StatusCode: 404},
				}
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{BuildsClient: client})
		_, handler, _ := GetBuild()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), GetBuildArgs{
			OrgSlug:      "org",
			PipelineSlug: "pipeline",
			BuildNumber:  "1",
		})
		assert.NoError(err)
		assert.True(result.IsError)
		assert.Contains(getTextResult(t, result).Text, "build not found")
	})
}

func TestListBuilds(t *testing.T) {
	t.Run("ToolDefinition", func(t *testing.T) {
		tool, handler, scopes := ListBuilds()
		require.Equal(t, "list_builds", tool.Name)
		require.True(t, tool.Annotations.ReadOnlyHint)
		require.Equal(t, []string{"read_builds"}, scopes)
		require.NotNil(t, handler)
	})

	t.Run("DefaultsAndSummaryOutput", func(t *testing.T) {
		assert := require.New(t)

		var capturedOptions *buildkite.BuildsListOptions
		client := &MockBuildsClient{
			ListByPipelineFunc: func(ctx context.Context, org string, pipeline string, opt *buildkite.BuildsListOptions) ([]buildkite.Build, *buildkite.Response, error) {
				capturedOptions = opt
				return []buildkite.Build{
					{
						ID: "123", Number: 1, State: "canceled", CreatedAt: &buildkite.Timestamp{},
						Branch:       "gh-readonly-queue/main/pr-42-abcdef",
						MergeQueue:   &buildkite.MergeQueue{BaseBranch: "main"},
						CancelReason: stringPtr("merge_group_destroyed"),
					},
				}, &buildkite.Response{
					Response: &http.Response{StatusCode: 200},
				}, nil
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{BuildsClient: client})
		_, handler, _ := ListBuilds()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), ListBuildsArgs{
			OrgSlug:      "org",
			PipelineSlug: "pipeline",
		})
		assert.NoError(err)

		text := getTextResult(t, result).Text
		requireJSONPathEqual(t, text, "", "headers", "Link")
		requireJSONPathEqual(t, text, "123", "items", 0, "id")
		requireJSONPathEqual(t, text, "canceled", "items", 0, "state")
		requireJSONPathEqual(t, text, "main", "items", 0, "merge_queue", "base_branch")
		requireJSONPathEqual(t, text, "merge_group_destroyed", "items", 0, "cancel_reason")
		assert.NotContains(text, `"job_summary"`)
		assert.NotContains(text, `"jobs":`)

		require.NotNil(t, capturedOptions)
		assert.Equal(1, capturedOptions.Page)
		assert.Equal(30, capturedOptions.PerPage)
		assert.True(capturedOptions.ExcludeJobs)
		assert.True(capturedOptions.ExcludePipeline)
		assert.Nil(capturedOptions.Branch)
	})

	t.Run("CustomPaginationAndFilters", func(t *testing.T) {
		assert := require.New(t)

		var capturedOptions *buildkite.BuildsListOptions
		client := &MockBuildsClient{
			ListByPipelineFunc: func(ctx context.Context, org string, pipeline string, opt *buildkite.BuildsListOptions) ([]buildkite.Build, *buildkite.Response, error) {
				capturedOptions = opt
				return []buildkite.Build{}, &buildkite.Response{
					Response: &http.Response{StatusCode: 200},
				}, nil
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{BuildsClient: client})
		_, handler, _ := ListBuilds()

		_, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), ListBuildsArgs{
			OrgSlug:      "org",
			PipelineSlug: "pipeline",
			Branch:       "feature",
			State:        "failed",
			Commit:       "abc123",
			Creator:      "user-1",
			CreatedFrom:  "2026-10-01",
			CreatedTo:    "2026-10-08T09:30:00+09:00",
			FinishedFrom: "2026-10-02T00:00:00Z",
			Page:         3,
			PerPage:      50,
		})
		assert.NoError(err)

		require.NotNil(t, capturedOptions)
		assert.Equal(3, capturedOptions.Page)
		assert.Equal(50, capturedOptions.PerPage)
		assert.Equal([]string{"feature"}, capturedOptions.Branch)
		assert.Equal([]string{"failed"}, capturedOptions.State)
		assert.Equal("abc123", capturedOptions.Commit)
		assert.Equal("user-1", capturedOptions.Creator)
		assert.True(time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC).Equal(capturedOptions.CreatedFrom))
		assert.True(time.Date(2026, 10, 8, 0, 30, 0, 0, time.UTC).Equal(capturedOptions.CreatedTo))
		assert.True(time.Date(2026, 10, 2, 0, 0, 0, 0, time.UTC).Equal(capturedOptions.FinishedFrom))

		// A date-only created_to covers that whole day, as it does in the API.
		_, _, err = handler(ctx, createMCPRequest(t, map[string]any{}), ListBuildsArgs{
			OrgSlug:      "org",
			PipelineSlug: "pipeline",
			CreatedFrom:  "2026-10-13",
			CreatedTo:    "2026-10-13",
		})
		assert.NoError(err)
		assert.True(time.Date(2026, 10, 13, 0, 0, 0, 0, time.UTC).Equal(capturedOptions.CreatedFrom))
		assert.True(time.Date(2026, 10, 14, 0, 0, 0, 0, time.UTC).Equal(capturedOptions.CreatedTo))
	})

	t.Run("InvalidTimeFilter", func(t *testing.T) {
		assert := require.New(t)

		client := &MockBuildsClient{
			ListByOrgFunc: func(ctx context.Context, org string, opt *buildkite.BuildsListOptions) ([]buildkite.Build, *buildkite.Response, error) {
				t.Fatal("API should not be called with an invalid time filter")
				return nil, nil, nil
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{BuildsClient: client})
		_, handler, _ := ListBuilds()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), ListBuildsArgs{
			OrgSlug:     "org",
			CreatedFrom: "7 days ago",
		})
		assert.NoError(err)
		assert.True(result.IsError)
		assert.Contains(getTextResult(t, result).Text, `invalid created_from "7 days ago"`)
	})

	t.Run("OrgScopedWhenPipelineOmitted", func(t *testing.T) {
		assert := require.New(t)

		called := false
		client := &MockBuildsClient{
			ListByOrgFunc: func(ctx context.Context, org string, opt *buildkite.BuildsListOptions) ([]buildkite.Build, *buildkite.Response, error) {
				called = true
				assert.Equal("org", org)
				assert.Equal([]string{"passed", "running"}, opt.State)
				return []buildkite.Build{
					{
						ID: "123", Number: 1, State: "canceled", CreatedAt: &buildkite.Timestamp{},
						URL:          "https://api.buildkite.com/v2/organizations/pipelines/pipelines/web-app/builds/1",
						Creator:      buildkite.Creator{ID: "user-uuid", Name: "Jane", Email: "jane@example.com", AvatarURL: "https://example.com/a.png"},
						FinishedAt:   buildkite.NewTimestamp(time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)),
						MergeQueue:   &buildkite.MergeQueue{BaseBranch: "release"},
						CancelReason: stringPtr("user_canceled_via_api"),
					},
					{ID: "456", Number: 2, State: "running", Branch: "gh-readonly-queue/release/pr-43-fedcba", CreatedAt: &buildkite.Timestamp{}},
				}, &buildkite.Response{
					Response: &http.Response{StatusCode: 200},
				}, nil
			},
			ListByPipelineFunc: func(ctx context.Context, org string, pipeline string, opt *buildkite.BuildsListOptions) ([]buildkite.Build, *buildkite.Response, error) {
				t.Fatal("ListByPipeline should not be called when pipeline_slug is omitted")
				return nil, nil, nil
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{BuildsClient: client})
		_, handler, _ := ListBuilds()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), ListBuildsArgs{
			OrgSlug: "org",
			State:   "passed, running",
		})
		assert.NoError(err)
		assert.True(called)
		text := getTextResult(t, result).Text
		requireJSONPathEqual(t, text, "123", "items", 0, "id")
		requireJSONPathEqual(t, text, "web-app", "items", 0, "pipeline_slug")
		requireJSONPathEqual(t, text, "user-uuid", "items", 0, "creator", "id")
		requireJSONPathEqual(t, text, "jane@example.com", "items", 0, "creator", "email")
		requireJSONPathEqual(t, text, "2026-10-01T12:00:00Z", "items", 0, "finished_at")
		requireJSONPathEqual(t, text, "release", "items", 0, "merge_queue", "base_branch")
		requireJSONPathEqual(t, text, "user_canceled_via_api", "items", 0, "cancel_reason")
		assert.NotContains(text, "avatar_url")

		// A build with no creator or finish time omits them rather than
		// returning empty values.
		var parsed struct {
			Items []map[string]any `json:"items"`
		}
		assert.NoError(json.Unmarshal([]byte(text), &parsed))
		assert.Len(parsed.Items, 2)
		assert.NotContains(parsed.Items[1], "creator")
		assert.NotContains(parsed.Items[1], "finished_at")
		assert.NotContains(parsed.Items[1], "merge_queue")
		assert.NotContains(parsed.Items[1], "cancel_reason")
	})

	t.Run("APIError", func(t *testing.T) {
		assert := require.New(t)

		client := &MockBuildsClient{
			ListByOrgFunc: func(ctx context.Context, org string, opt *buildkite.BuildsListOptions) ([]buildkite.Build, *buildkite.Response, error) {
				return nil, nil, &buildkite.ErrorResponse{
					RawBody:  []byte("organization not found"),
					Response: &http.Response{StatusCode: 404},
				}
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{BuildsClient: client})
		_, handler, _ := ListBuilds()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), ListBuildsArgs{
			OrgSlug: "bad-org",
		})
		assert.NoError(err)
		assert.True(result.IsError)
		assert.Contains(getTextResult(t, result).Text, "organization not found")
	})
}

func TestGetBuildTestEngineRuns(t *testing.T) {
	assert := require.New(t)

	var capturedOptions *buildkite.BuildGetOptions
	client := &MockBuildsClient{
		GetFunc: func(ctx context.Context, org string, pipeline string, id string, opt *buildkite.BuildGetOptions) (buildkite.Build, *buildkite.Response, error) {
			capturedOptions = opt
			// Return build with test engine data
			return buildkite.Build{
				ID:     "123",
				Number: 1,
				TestEngine: &buildkite.TestEngineProperty{
					Runs: []buildkite.TestEngineRun{
						{
							ID: "run-1",
							Suite: buildkite.TestEngineSuite{
								ID:   "suite-1",
								Slug: "my-test-suite",
							},
						},
						{
							ID: "run-2",
							Suite: buildkite.TestEngineSuite{
								ID:   "suite-2",
								Slug: "another-test-suite",
							},
						},
					},
				},
			}, &buildkite.Response{
				Response: &http.Response{
					StatusCode: 200,
				},
			}, nil
		},
	}

	ctx := ContextWithDeps(context.Background(), ToolDependencies{BuildsClient: client})

	tool, handler, _ := GetBuildTestEngineRuns()
	assert.NotNil(tool)
	assert.NotNil(handler)

	// Test tool properties
	assert.Equal("get_build_test_engine_runs", tool.Name)
	assert.Contains(tool.Description, "test engine runs")

	// Test successful request
	request := createMCPRequest(t, map[string]any{})
	result, _, err := handler(ctx, request, GetBuildTestEngineRunsArgs{
		OrgSlug:      "org",
		PipelineSlug: "pipeline",
		BuildNumber:  "1",
	})
	assert.NoError(err)

	textContent := getTextResult(t, result)
	assert.Contains(textContent.Text, "run-1")
	assert.Contains(textContent.Text, "run-2")
	assert.Contains(textContent.Text, "my-test-suite")
	assert.Contains(textContent.Text, "another-test-suite")

	require.NotNil(t, capturedOptions)
	assert.True(capturedOptions.ExcludeJobs)
	assert.True(capturedOptions.ExcludePipeline)
	assert.True(capturedOptions.IncludeTestEngine)
}

func TestGetBuildTestEngineRunsNoBuildTestEngine(t *testing.T) {
	assert := require.New(t)

	client := &MockBuildsClient{
		GetFunc: func(ctx context.Context, org string, pipeline string, id string, opt *buildkite.BuildGetOptions) (buildkite.Build, *buildkite.Response, error) {
			// Return build without test engine data
			return buildkite.Build{
				ID:         "123",
				Number:     1,
				TestEngine: nil,
			}, &buildkite.Response{
				Response: &http.Response{
					StatusCode: 200,
				},
			}, nil
		},
	}

	ctx := ContextWithDeps(context.Background(), ToolDependencies{BuildsClient: client})

	_, handler, _ := GetBuildTestEngineRuns()

	request := createMCPRequest(t, map[string]any{})
	result, _, err := handler(ctx, request, GetBuildTestEngineRunsArgs{
		OrgSlug:      "org",
		PipelineSlug: "pipeline",
		BuildNumber:  "1",
	})
	assert.NoError(err)

	textContent := getTextResult(t, result)
	// Should return empty array when no test engine data
	assert.Equal("null", textContent.Text)
}

func TestCreateBuild(t *testing.T) {
	assert := require.New(t)

	client := &MockBuildsClient{
		CreateFunc: func(ctx context.Context, org string, pipeline string, b buildkite.CreateBuild) (buildkite.Build, *buildkite.Response, error) {
			// Validate required fields
			assert.Equal("org", org)
			assert.Equal("pipeline", pipeline)
			assert.Equal("abc123", b.Commit)
			assert.Equal("Test build", b.Message)
			assert.True(b.IgnorePipelineBranchFilters)

			// Return created build
			return buildkite.Build{
				ID:        "123",
				Number:    1,
				State:     "created",
				CreatedAt: &buildkite.Timestamp{},
				Env: map[string]any{
					"ENV_VAR": "value",
				},
				MetaData: map[string]string{
					"meta_key": "meta_value",
				},
			}, &buildkite.Response{
				Response: &http.Response{
					StatusCode: 201,
				},
			}, nil
		},
	}

	ctx := ContextWithDeps(context.Background(), ToolDependencies{BuildsClient: client})

	tool, handler, _ := CreateBuild()
	assert.NotNil(tool)
	assert.NotNil(handler)

	request := createMCPRequest(t, map[string]any{})

	args := CreateBuildArgs{
		OrgSlug:             "org",
		PipelineSlug:        "pipeline",
		Commit:              "abc123",
		Message:             "Test build",
		Branch:              "main",
		IgnoreBranchFilters: true,
		Environment: []Entry{
			{Key: "ENV_VAR", Value: "value"},
		},
		MetaData: []Entry{
			{Key: "meta_key", Value: "meta_value"},
		},
	}

	result, _, err := handler(ctx, request, args)
	assert.NoError(err)

	textContent := getTextResult(t, result)
	assert.JSONEq(`{"id":"123","number":1,"state":"created","blocked":false,"author":{},"env":{"ENV_VAR":"value"},"created_at":"0001-01-01T00:00:00Z","meta_data":{"meta_key":"meta_value"},"creator":{"avatar_url":"","created_at":null,"email":"","id":"","name":""}}`, textContent.Text)
}

func TestCancelBuild(t *testing.T) {
	t.Run("ToolDefinition", func(t *testing.T) {
		tool, _, _ := CancelBuild()
		require.Equal(t, "cancel_build", tool.Name)
		require.Contains(t, tool.Description, "Cancel")
	})

	t.Run("Success", func(t *testing.T) {
		assert := require.New(t)

		client := &MockBuildsClient{
			CancelFunc: func(ctx context.Context, org, pipeline, buildNumber string) (buildkite.Build, error) {
				assert.Equal("test-org", org)
				assert.Equal("test-pipeline", pipeline)
				assert.Equal("42", buildNumber)
				return buildkite.Build{
					ID:     "123",
					Number: 42,
					State:  "canceling",
				}, nil
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{BuildsClient: client})
		_, handler, _ := CancelBuild()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), CancelBuildArgs{
			OrgSlug:      "test-org",
			PipelineSlug: "test-pipeline",
			BuildNumber:  "42",
		})
		assert.NoError(err)

		textContent := getTextResult(t, result)
		requireJSONPathEqual(t, textContent.Text, "123", "id")
		requireJSONPathEqual(t, textContent.Text, "canceling", "state")
	})

	t.Run("Error", func(t *testing.T) {
		assert := require.New(t)

		client := &MockBuildsClient{
			CancelFunc: func(ctx context.Context, org, pipeline, buildNumber string) (buildkite.Build, error) {
				return buildkite.Build{}, errors.New("build not found")
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{BuildsClient: client})
		_, handler, _ := CancelBuild()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), CancelBuildArgs{
			OrgSlug:      "test-org",
			PipelineSlug: "test-pipeline",
			BuildNumber:  "42",
		})
		assert.NoError(err)
		assert.True(result.IsError)

		textContent := getTextResult(t, result)
		assert.Contains(textContent.Text, "build not found")
	})
}

func TestRebuildBuild(t *testing.T) {
	t.Run("ToolDefinition", func(t *testing.T) {
		tool, _, _ := RebuildBuild()
		require.Equal(t, "rebuild_build", tool.Name)
		require.Contains(t, tool.Description, "Rebuild")
		require.Equal(t, new(true), tool.Annotations.DestructiveHint)
	})

	t.Run("Success", func(t *testing.T) {
		assert := require.New(t)

		client := &MockBuildsClient{
			RebuildFunc: func(ctx context.Context, org, pipeline, buildNumber string) (buildkite.Build, error) {
				assert.Equal("test-org", org)
				assert.Equal("test-pipeline", pipeline)
				assert.Equal("42", buildNumber)
				return buildkite.Build{
					ID:     "456",
					Number: 43,
					State:  "scheduled",
				}, nil
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{BuildsClient: client})
		_, handler, _ := RebuildBuild()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), RebuildBuildArgs{
			OrgSlug:      "test-org",
			PipelineSlug: "test-pipeline",
			BuildNumber:  "42",
		})
		assert.NoError(err)

		textContent := getTextResult(t, result)
		requireJSONPathEqual(t, textContent.Text, "456", "id")
		requireJSONPathEqual(t, textContent.Text, "scheduled", "state")
	})

	t.Run("Error", func(t *testing.T) {
		assert := require.New(t)

		client := &MockBuildsClient{
			RebuildFunc: func(ctx context.Context, org, pipeline, buildNumber string) (buildkite.Build, error) {
				return buildkite.Build{}, errors.New("build not found")
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{BuildsClient: client})
		_, handler, _ := RebuildBuild()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), RebuildBuildArgs{
			OrgSlug:      "test-org",
			PipelineSlug: "test-pipeline",
			BuildNumber:  "42",
		})
		assert.NoError(err)
		assert.True(result.IsError)

		textContent := getTextResult(t, result)
		assert.Contains(textContent.Text, "build not found")
	})
}

// shortenBuildWait shrinks the wait window and poll interval so wait_for_build
// tests exercise the polling loop without sleeping for real build durations.
func shortenBuildWait(t *testing.T, maxDuration, pollInterval time.Duration) {
	t.Helper()
	origMax, origPoll := waitForBuildMaxDuration, waitForBuildPollInterval
	waitForBuildMaxDuration, waitForBuildPollInterval = maxDuration, pollInterval
	t.Cleanup(func() {
		waitForBuildMaxDuration, waitForBuildPollInterval = origMax, origPoll
	})
}

func TestWaitForBuild(t *testing.T) {
	t.Run("ToolDefinition", func(t *testing.T) {
		tool, handler, scopes := WaitForBuild()
		require.Equal(t, "wait_for_build", tool.Name)
		require.True(t, tool.Annotations.ReadOnlyHint)
		require.Equal(t, []string{"read_builds"}, scopes)
		require.NotNil(t, handler)
	})

	t.Run("ReturnsImmediatelyWhenBuildAlreadyTerminal", func(t *testing.T) {
		assert := require.New(t)
		shortenBuildWait(t, 45*time.Second, 5*time.Second)

		var getCalls int
		var capturedOptions *buildkite.BuildGetOptions
		client := &MockBuildsClient{
			GetFunc: func(ctx context.Context, org, pipeline, id string, opt *buildkite.BuildGetOptions) (buildkite.Build, *buildkite.Response, error) {
				getCalls++
				capturedOptions = opt
				return buildkite.Build{ID: "123", Number: 1, State: "passed"}, &buildkite.Response{
					Response: &http.Response{StatusCode: 200},
				}, nil
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{
			BuildsClient:      client,
			AnnotationsClient: &MockAnnotationsClient{},
		})
		_, handler, _ := WaitForBuild()

		started := time.Now()
		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), WaitForBuildArgs{
			OrgSlug: "org", PipelineSlug: "pipeline", BuildNumber: "1",
		})
		elapsed := time.Since(started)
		assert.NoError(err)

		// A settled build must not pay for a poll interval it does not need.
		assert.Equal(1, getCalls)
		assert.Less(elapsed, waitForBuildPollInterval)

		text := getTextResult(t, result).Text
		requireJSONPathEqual(t, text, true, "finished")
		requireJSONPathEqual(t, text, "passed", "state")
		requireJSONPathEqual(t, text, "123", "build", "id")

		// Jobs stay excluded; list_jobs/get_job own that detail.
		assert.True(capturedOptions.ExcludeJobs)
		assert.True(capturedOptions.ExcludePipeline)
	})

	t.Run("PollsUntilBuildReachesTerminalState", func(t *testing.T) {
		assert := require.New(t)
		shortenBuildWait(t, 2*time.Second, time.Millisecond)

		var getCalls int
		client := &MockBuildsClient{
			GetFunc: func(ctx context.Context, org, pipeline, id string, opt *buildkite.BuildGetOptions) (buildkite.Build, *buildkite.Response, error) {
				getCalls++
				state := "running"
				if getCalls >= 3 {
					state = "failed"
				}
				return buildkite.Build{ID: "123", Number: 1, State: state}, &buildkite.Response{
					Response: &http.Response{StatusCode: 200},
				}, nil
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{
			BuildsClient:      client,
			AnnotationsClient: &MockAnnotationsClient{},
		})
		_, handler, _ := WaitForBuild()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), WaitForBuildArgs{
			OrgSlug: "org", PipelineSlug: "pipeline", BuildNumber: "1",
		})
		assert.NoError(err)
		assert.Equal(3, getCalls)

		text := getTextResult(t, result).Text
		requireJSONPathEqual(t, text, true, "finished")
		requireJSONPathEqual(t, text, "failed", "state")
	})

	t.Run("ReturnsUnfinishedWhenWaitWindowCloses", func(t *testing.T) {
		assert := require.New(t)
		shortenBuildWait(t, 50*time.Millisecond, time.Millisecond)

		client := &MockBuildsClient{
			GetFunc: func(ctx context.Context, org, pipeline, id string, opt *buildkite.BuildGetOptions) (buildkite.Build, *buildkite.Response, error) {
				return buildkite.Build{ID: "123", Number: 1, State: "running"}, &buildkite.Response{
					Response: &http.Response{StatusCode: 200},
				}, nil
			},
		}

		var annotationCalls int
		annotationsClient := &MockAnnotationsClient{
			ListByBuildFunc: func(ctx context.Context, org, pipelineSlug, buildNumber string, opts *buildkite.AnnotationListOptions) ([]buildkite.Annotation, *buildkite.Response, error) {
				annotationCalls++
				return nil, &buildkite.Response{Response: &http.Response{StatusCode: 200}}, nil
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{
			BuildsClient:      client,
			AnnotationsClient: annotationsClient,
		})
		_, handler, _ := WaitForBuild()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), WaitForBuildArgs{
			OrgSlug: "org", PipelineSlug: "pipeline", BuildNumber: "1",
		})
		assert.NoError(err)

		// A build that is merely still running is a normal result, not an error.
		assert.False(result.IsError)

		// No annotation fetch is worth paying for until the build settles.
		assert.Zero(annotationCalls)

		text := getTextResult(t, result).Text
		requireJSONPathEqual(t, text, false, "finished")
		requireJSONPathEqual(t, text, "running", "state")
		assert.Contains(text, `"waited_seconds":`)

		// Interim responses stay lean: a caller polling a long build repeats this
		// payload, and the build detail is identical every time.
		assert.NotContains(text, `"build":`)
		assert.NotContains(text, `"author":`)
		assert.NotContains(text, `"annotations":`)
		assert.Less(len(text), 100)
	})

	t.Run("ReturnsErrorWhenFirstPollFails", func(t *testing.T) {
		assert := require.New(t)
		shortenBuildWait(t, 2*time.Second, time.Millisecond)

		client := &MockBuildsClient{
			GetFunc: func(ctx context.Context, org, pipeline, id string, opt *buildkite.BuildGetOptions) (buildkite.Build, *buildkite.Response, error) {
				return buildkite.Build{}, nil, errors.New("boom")
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{
			BuildsClient:      client,
			AnnotationsClient: &MockAnnotationsClient{},
		})
		_, handler, _ := WaitForBuild()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), WaitForBuildArgs{
			OrgSlug: "org", PipelineSlug: "pipeline", BuildNumber: "1",
		})
		assert.NoError(err)
		assert.True(result.IsError)
		assert.Contains(getTextResult(t, result).Text, "boom")
	})

	t.Run("IncludesAnnotationSummariesOnce", func(t *testing.T) {
		assert := require.New(t)
		shortenBuildWait(t, 2*time.Second, time.Millisecond)

		var getCalls, annotationCalls int
		client := &MockBuildsClient{
			GetFunc: func(ctx context.Context, org, pipeline, id string, opt *buildkite.BuildGetOptions) (buildkite.Build, *buildkite.Response, error) {
				getCalls++
				state := "running"
				if getCalls >= 3 {
					state = "passed"
				}
				return buildkite.Build{ID: "123", Number: 1, State: state}, &buildkite.Response{
					Response: &http.Response{StatusCode: 200},
				}, nil
			},
		}
		annotationsClient := &MockAnnotationsClient{
			ListByBuildFunc: func(ctx context.Context, org, pipelineSlug, buildNumber string, opts *buildkite.AnnotationListOptions) ([]buildkite.Annotation, *buildkite.Response, error) {
				annotationCalls++
				return []buildkite.Annotation{
					{ID: "annotation-1", Context: "test-results", Style: "error", Scope: "build", Body: "large body", BodyHTML: "<p>large body</p>"},
				}, &buildkite.Response{Response: &http.Response{StatusCode: 200}}, nil
			},
		}

		ctx := ContextWithDeps(context.Background(), ToolDependencies{
			BuildsClient:      client,
			AnnotationsClient: annotationsClient,
		})
		_, handler, _ := WaitForBuild()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), WaitForBuildArgs{
			OrgSlug: "org", PipelineSlug: "pipeline", BuildNumber: "1",
		})
		assert.NoError(err)

		// Annotations are fetched on the way out, not once per poll.
		assert.Equal(3, getCalls)
		assert.Equal(1, annotationCalls)

		text := getTextResult(t, result).Text
		requireJSONPathEqual(t, text, "annotation-1", "build", "annotations", 0, "id")
		assert.NotContains(text, "large body")
	})
}

func TestIsTerminalBuildState(t *testing.T) {
	terminal := []string{"passed", "failed", "canceled", "skipped", "not_run", "blocked"}
	for _, state := range terminal {
		t.Run(state, func(t *testing.T) {
			require.True(t, isTerminalBuildState(state))
		})
	}

	// "failing" and "canceling" are transitional: the build is still moving.
	inProgress := []string{"creating", "scheduled", "running", "failing", "canceling", ""}
	for _, state := range inProgress {
		t.Run("not_terminal_"+state, func(t *testing.T) {
			require.False(t, isTerminalBuildState(state))
		})
	}
}

func TestBuildElapsedSeconds(t *testing.T) {
	ts := func(d time.Duration) *buildkite.Timestamp {
		return &buildkite.Timestamp{Time: time.Now().Add(d)}
	}

	t.Run("OmittedWhenBuildHasNotStarted", func(t *testing.T) {
		require.Zero(t, buildElapsedSeconds(buildkite.Build{}))
	})

	t.Run("CountsFromStartWhileRunning", func(t *testing.T) {
		// Independent of how long any single wait call ran.
		require.InDelta(t, 600, buildElapsedSeconds(buildkite.Build{
			State: "running", StartedAt: ts(-10 * time.Minute),
		}), 2)
	})

	t.Run("UsesFinishedAtOnceSettled", func(t *testing.T) {
		// A build that finished an hour ago still reports its own duration,
		// not the time since it finished.
		start := time.Now().Add(-2 * time.Hour)
		require.Equal(t, 900, buildElapsedSeconds(buildkite.Build{
			State:      "passed",
			StartedAt:  &buildkite.Timestamp{Time: start},
			FinishedAt: &buildkite.Timestamp{Time: start.Add(15 * time.Minute)},
		}))
	})

	t.Run("ClampsNegativeSkew", func(t *testing.T) {
		start := time.Now()
		require.Zero(t, buildElapsedSeconds(buildkite.Build{
			StartedAt:  &buildkite.Timestamp{Time: start},
			FinishedAt: &buildkite.Timestamp{Time: start.Add(-time.Minute)},
		}))
	})
}

func TestWaitForBuildReportsBuildElapsed(t *testing.T) {
	assert := require.New(t)
	shortenBuildWait(t, 50*time.Millisecond, time.Millisecond)

	client := &MockBuildsClient{
		GetFunc: func(ctx context.Context, org, pipeline, id string, opt *buildkite.BuildGetOptions) (buildkite.Build, *buildkite.Response, error) {
			return buildkite.Build{
				ID: "123", Number: 1, State: "running",
				StartedAt: &buildkite.Timestamp{Time: time.Now().Add(-9 * time.Minute)},
			}, &buildkite.Response{Response: &http.Response{StatusCode: 200}}, nil
		},
	}

	ctx := ContextWithDeps(context.Background(), ToolDependencies{
		BuildsClient:      client,
		AnnotationsClient: &MockAnnotationsClient{},
	})
	_, handler, _ := WaitForBuild()

	result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), WaitForBuildArgs{
		OrgSlug: "org", PipelineSlug: "pipeline", BuildNumber: "1",
	})
	assert.NoError(err)

	// The caller can tell a 9-minute build from a 9-second one without a
	// separate get_build, and without counting its own retries.
	text := getTextResult(t, result).Text
	requireJSONPathEqual(t, text, 540, "build_elapsed_seconds")
	requireJSONPathEqual(t, text, false, "finished")

	// Still lean.
	assert.Less(len(text), 120)
}

func TestWaitForBuildPollErrorHandling(t *testing.T) {
	runningThenError := func(failAfter int, failWith error) (*MockBuildsClient, *int) {
		calls := 0
		return &MockBuildsClient{
			GetFunc: func(ctx context.Context, org, pipeline, id string, opt *buildkite.BuildGetOptions) (buildkite.Build, *buildkite.Response, error) {
				calls++
				if calls > failAfter {
					return buildkite.Build{}, nil, failWith
				}
				return buildkite.Build{ID: "123", Number: 1, State: "running"}, &buildkite.Response{
					Response: &http.Response{StatusCode: 200},
				}, nil
			},
		}, &calls
	}

	t.Run("TransientErrorReturnsLastKnownState", func(t *testing.T) {
		assert := require.New(t)
		shortenBuildWait(t, 2*time.Second, time.Millisecond)

		client, _ := runningThenError(2, errors.New("500 internal server error"))
		ctx := ContextWithDeps(context.Background(), ToolDependencies{
			BuildsClient:      client,
			AnnotationsClient: &MockAnnotationsClient{},
		})
		_, handler, _ := WaitForBuild()

		result, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), WaitForBuildArgs{
			OrgSlug: "org", PipelineSlug: "pipeline", BuildNumber: "1",
		})
		assert.NoError(err)

		// One blip must not discard a build we saw running moments ago; the
		// caller retries exactly as it would after a window timeout.
		assert.False(result.IsError)
		text := getTextResult(t, result).Text
		requireJSONPathEqual(t, text, false, "finished")
		requireJSONPathEqual(t, text, "running", "state")
	})

	t.Run("UnauthorizedPropagatesRatherThanLookingLikeProgress", func(t *testing.T) {
		assert := require.New(t)
		shortenBuildWait(t, 2*time.Second, time.Millisecond)

		client, _ := runningThenError(2, &buildkite.ErrorResponse{
			Response: &http.Response{StatusCode: http.StatusUnauthorized},
		})
		ctx := ContextWithDeps(context.Background(), ToolDependencies{
			BuildsClient:      client,
			AnnotationsClient: &MockAnnotationsClient{},
		})
		_, handler, _ := WaitForBuild()

		_, _, err := handler(ctx, createMCPRequest(t, map[string]any{}), WaitForBuildArgs{
			OrgSlug: "org", PipelineSlug: "pipeline", BuildNumber: "1",
		})

		// A revoked token never fixes itself, so it must not be reported as
		// "still running" and retried forever.
		assert.ErrorIs(err, ErrUnauthorized)
	})

	t.Run("ClientAbortSkipsTheAnnotationFetch", func(t *testing.T) {
		assert := require.New(t)
		shortenBuildWait(t, 2*time.Second, time.Millisecond)

		ctx, cancel := context.WithCancel(context.Background())

		var annotationCalls, calls int
		client := &MockBuildsClient{
			GetFunc: func(reqCtx context.Context, org, pipeline, id string, opt *buildkite.BuildGetOptions) (buildkite.Build, *buildkite.Response, error) {
				calls++
				if calls > 2 {
					// Caller hangs up mid-wait.
					cancel()
					return buildkite.Build{}, nil, context.Canceled
				}
				// Stay non-terminal so the loop keeps polling until the abort.
				return buildkite.Build{ID: "123", Number: 1, State: "running"}, &buildkite.Response{
					Response: &http.Response{StatusCode: 200},
				}, nil
			},
		}

		deps := ToolDependencies{
			BuildsClient: client,
			AnnotationsClient: &MockAnnotationsClient{
				ListByBuildFunc: func(ctx context.Context, org, pipelineSlug, buildNumber string, opts *buildkite.AnnotationListOptions) ([]buildkite.Annotation, *buildkite.Response, error) {
					annotationCalls++
					return nil, &buildkite.Response{Response: &http.Response{StatusCode: 200}}, nil
				},
			},
		}
		_, handler, _ := WaitForBuild()

		_, _, _ = handler(ContextWithDeps(ctx, deps), createMCPRequest(t, map[string]any{}), WaitForBuildArgs{
			OrgSlug: "org", PipelineSlug: "pipeline", BuildNumber: "1",
		})

		// Nobody is listening, so we must not pay for more API calls.
		assert.Zero(annotationCalls)
	})
}

// TestWaitForBuildBudgetFitsClientTimeout pins the constraint the whole design
// exists to satisfy. Only a comment enforced it before.
func TestWaitForBuildBudgetFitsClientTimeout(t *testing.T) {
	// MCP clients commonly enforce a 60s request timeout that progress
	// notifications do not reset, see
	// https://github.com/modelcontextprotocol/typescript-sdk/issues/245
	const clientRequestTimeout = 60 * time.Second

	require.Less(t, MaxWaitForBuildBudget(), clientRequestTimeout,
		"a single wait_for_build call must return inside the client's request timeout")
}
