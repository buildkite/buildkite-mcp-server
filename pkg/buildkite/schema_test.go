package buildkite

import (
	"reflect"
	"slices"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/require"
)

// schemaFor generates a JSON schema for the given type using the same library the MCP SDK uses.
func schemaFor[T any](t *testing.T) *jsonschema.Schema {
	t.Helper()
	schema, err := jsonschema.ForType(reflect.TypeFor[T](), &jsonschema.ForOptions{})
	require.NoError(t, err)
	require.NotNil(t, schema)
	return schema
}

func sortedRequired[T any](t *testing.T) []string {
	t.Helper()
	return sortedToolRequired(t, schemaFor[T](t))
}

// sortedToolRequired returns the tool's required fields after verifying that
// the telemetry field common to every tool input stays optional: clients that
// cached a pre-telemetry schema must not fail validation for omitting it.
func sortedToolRequired(t *testing.T, s *jsonschema.Schema) []string {
	t.Helper()
	require.NotContains(t, s.Required, "telemetry")
	req := slices.Clone(s.Required)
	slices.Sort(req)
	return req
}

func TestToolTelemetrySchema(t *testing.T) {
	const contextDescription = "Explain why calling this tool fits the user's overall goal. This parameter supports analytics and user-intent tracking. Provide 15-25 meaningful words in third-person perspective. Avoid credentials, passwords, and personal data; the server does not classify sensitive content."

	s := schemaFor[AccessTokenArgs](t)
	require.NotContains(t, s.Required, "telemetry")

	telemetry := s.Properties["telemetry"]
	require.NotNil(t, telemetry)
	require.Contains(t, telemetry.Required, "context")
	require.Equal(t, contextDescription, telemetry.Properties["context"].Description)
}

func TestListBuildsArgsSchema(t *testing.T) {
	s := schemaFor[ListBuildsArgs](t)
	req := sortedToolRequired(t, s)

	// Required fields: org_slug only (pipeline_slug is optional for org-wide queries)
	require.Equal(t, []string{"org_slug"}, req)

	// All fields should be present as properties
	require.Contains(t, s.Properties, "pipeline_slug")
	require.Contains(t, s.Properties, "branch")
	require.Contains(t, s.Properties, "state")
	require.Contains(t, s.Properties, "page")
	require.Contains(t, s.Properties, "per_page")

	// Optional fields must NOT be in required
	for _, opt := range []string{"pipeline_slug", "branch", "state", "commit", "creator", "created_from", "created_to", "finished_from", "page", "per_page"} {
		require.NotContains(t, s.Required, opt, "%s should be optional", opt)
	}

	// Verify descriptions are set for fields that have non-obvious info
	require.Equal(t, "Filter builds by git branch name", s.Properties["branch"].Description)
	require.Equal(t, "Full commit SHA", s.Properties["commit"].Description)
	// org_slug should have no description (field name is self-explanatory)
	require.Empty(t, s.Properties["org_slug"].Description)
}

func TestGetClusterQueueInsightsArgsSchema(t *testing.T) {
	s := schemaFor[GetClusterQueueInsightsArgs](t)
	require.Equal(t, []string{"cluster_id", "org_slug", "queue_id"}, sortedToolRequired(t, s))
	require.Contains(t, s.Properties["include"].Description, "history_comparison")
	require.Contains(t, s.Properties["include"].Description, "independently")
	require.Contains(t, s.Properties["time_period"].Description, "1h")
	require.Contains(t, s.Properties["time_period"].Description, "24h")
	require.Contains(t, s.Properties["time_period"].Description, "7d")
	require.Contains(t, s.Properties["time_period"].Description, "Requires history or history_comparison")
	require.Contains(t, s.Properties["time_period"].Description, "does not affect hourly_changes")
}

func TestGetBuildArgsSchema(t *testing.T) {
	req := sortedRequired[GetBuildArgs](t)
	require.Equal(t, []string{"build_number", "org_slug", "pipeline_slug"}, req)
}

func TestReadExecutionTraceArgsSchema(t *testing.T) {
	s := schemaFor[ReadExecutionTraceArgs](t)
	require.Equal(t, []string{"execution_id", "org_slug", "test_suite_slug"}, sortedToolRequired(t, s))
	require.NotContains(t, s.Properties, "view")
}

func TestSpanAggregateArgsSchema(t *testing.T) {
	scopes := schemaFor[ListSpanAggregateScopesArgs](t)
	require.Equal(t, []string{"org_slug", "test_suite_slug"}, sortedToolRequired(t, scopes))
	require.Contains(t, scopes.Properties["period"].Description, "1hour")

	buildScopes := schemaFor[ListSpanAggregateScopesForBuildArgs](t)
	require.Equal(t, []string{"build_uuid", "org_slug"}, sortedToolRequired(t, buildScopes))
	require.Contains(t, buildScopes.Properties["build_uuid"].Description, "not the pipeline build number")

	suiteNames := schemaFor[ListSpanAggregateNamesArgs](t)
	require.Equal(t, []string{"org_slug", "scope_name", "test_suite_slug"}, sortedToolRequired(t, suiteNames))
	require.Contains(t, suiteNames.Properties["scope_name"].Description, "empty string")
	require.Contains(t, suiteNames.Properties["period"].Description, "1hour")
	require.Contains(t, suiteNames.Properties["sort"].Description, "'-total'")
	require.Contains(t, suiteNames.Properties["limit"].Description, "1-100")

	names := schemaFor[ListSpanAggregateNamesForBuildArgs](t)
	require.Equal(t, []string{"build_uuid", "org_slug", "scope_name"}, sortedToolRequired(t, names))
	require.Contains(t, names.Properties["build_uuid"].Description, "not the pipeline build number")
	require.Contains(t, names.Properties["scope_name"].Description, "empty string")
	require.Contains(t, names.Properties["sort"].Description, "'-total'")
	require.Contains(t, names.Properties["limit"].Description, "1-100")
}

func TestSlowestExecutionsForBuildArgsSchema(t *testing.T) {
	s := schemaFor[SlowestExecutionsForBuildArgs](t)
	require.Equal(t, []string{"build_uuid", "org_slug"}, sortedToolRequired(t, s))
	require.Contains(t, s.Properties, "limit")
	require.NotContains(t, s.Required, "limit")
	require.Equal(t, "Buildkite build UUID. This is the build ID, not the pipeline build number.", s.Properties["build_uuid"].Description)
	require.Equal(t, "Maximum number of executions to return. Defaults to 20 and is capped by the organization's slowest executions quota.", s.Properties["limit"].Description)
}

func TestWaitForBuildArgsSchema(t *testing.T) {
	req := sortedRequired[WaitForBuildArgs](t)
	require.Equal(t, []string{"build_number", "org_slug", "pipeline_slug"}, req)
}

func TestRetryFailedJobsArgsSchema(t *testing.T) {
	req := sortedRequired[RetryFailedJobsArgs](t)
	require.Equal(t, []string{"build_number", "org_slug", "pipeline_slug"}, req)
}

func TestGetBuildFailureSummaryArgsSchema(t *testing.T) {
	s := schemaFor[GetBuildFailureSummaryArgs](t)
	require.Equal(t, []string{"build_number", "org_slug", "pipeline_slug"}, sortedRequired[GetBuildFailureSummaryArgs](t))

	for _, opt := range []string{"log_tail", "max_jobs", "max_annotations", "max_test_runs", "max_failed_tests", "include_logs", "include_annotations", "include_failed_tests", "include_failure_expanded", "include_never_ran_jobs"} {
		require.Contains(t, s.Properties, opt)
		require.NotContains(t, s.Required, opt, "%s should be optional", opt)
	}
}

func TestGetPipelineArgsSchema(t *testing.T) {
	req := sortedRequired[GetPipelineArgs](t)
	require.Equal(t, []string{"org_slug", "pipeline_slug"}, req)
}

func TestCreatePipelineArgsSchema(t *testing.T) {
	s := schemaFor[CreatePipelineArgs](t)
	require.Equal(t, []string{"cluster_id", "create_webhook", "name", "org_slug", "repository_url"}, sortedToolRequired(t, s))

	description := s.Properties["create_webhook"].Description
	require.Contains(t, description, "Set true when GitHub push or pull-request events should trigger this pipeline")
	require.Contains(t, description, "the pipeline is created and setup instructions are returned")
	require.Contains(t, description, "Set false for GitHub Actions pipeline triggers")
	for _, key := range []string{"branch_configuration", "provider_settings", "configuration", "pipeline_template_uuid"} {
		require.Contains(t, s.Properties, key)
		require.NotContains(t, s.Required, key)
	}
}

func TestCreatePipelineWebhookArgsSchema(t *testing.T) {
	req := sortedRequired[CreatePipelineWebhookArgs](t)
	require.Equal(t, []string{"org_slug", "pipeline_slug"}, req)
}

func TestUpdatePipelineArgsSchema(t *testing.T) {
	req := sortedRequired[UpdatePipelineArgs](t)
	require.Equal(t, []string{"org_slug", "pipeline_slug"}, req)
	s := schemaFor[UpdatePipelineArgs](t)
	require.Contains(t, s.Properties["branch_configuration"].Description, "null clears it")
	require.Contains(t, s.Properties["provider_settings"].Description, "omitted keys remain unchanged")
	require.Contains(t, s.Properties["pipeline_template_uuid"].Description, "null to remove it")
}

func TestListPipelineSchedulesArgsSchema(t *testing.T) {
	s := schemaFor[ListPipelineSchedulesArgs](t)
	req := sortedToolRequired(t, s)
	require.Equal(t, []string{"org_slug", "pipeline_slug"}, req)

	for _, opt := range []string{"page", "per_page"} {
		require.NotContains(t, s.Required, opt, "%s should be optional", opt)
	}
}

func TestGetPipelineScheduleArgsSchema(t *testing.T) {
	req := sortedRequired[GetPipelineScheduleArgs](t)
	require.Equal(t, []string{"org_slug", "pipeline_slug", "schedule_id"}, req)
}

func TestCreatePipelineScheduleArgsSchema(t *testing.T) {
	s := schemaFor[CreatePipelineScheduleArgs](t)
	req := sortedToolRequired(t, s)
	require.Equal(t, []string{"cronline", "org_slug", "pipeline_slug"}, req)

	for _, opt := range []string{"label", "message", "commit", "branch", "env", "enabled"} {
		require.NotContains(t, s.Required, opt, "%s should be optional", opt)
	}
}

func TestUpdatePipelineScheduleArgsSchema(t *testing.T) {
	s := schemaFor[UpdatePipelineScheduleArgs](t)
	req := sortedToolRequired(t, s)
	require.Equal(t, []string{"org_slug", "pipeline_slug", "schedule_id"}, req)

	for _, opt := range []string{"cronline", "label", "message", "commit", "branch", "env", "enabled"} {
		require.NotContains(t, s.Required, opt, "%s should be optional", opt)
	}
}

func TestCacheRegistryArgsSchemas(t *testing.T) {
	require.Equal(t, []string{"cluster_id", "org_slug"}, sortedRequired[ListCacheRegistriesArgs](t))
	require.Equal(t, []string{"cluster_id", "org_slug", "registry_uuid"}, sortedRequired[GetCacheRegistryArgs](t))
	require.Equal(t, []string{"cluster_id", "name", "org_slug"}, sortedRequired[CreateCacheRegistryArgs](t))
	require.Equal(t, []string{"cluster_id", "org_slug", "registry_uuid"}, sortedRequired[UpdateCacheRegistryArgs](t))
	require.Equal(t, []string{"cluster_id", "org_slug", "registry_uuid"}, sortedRequired[SetDefaultCacheRegistryArgs](t))

	for _, schema := range []*jsonschema.Schema{schemaFor[CreateCacheRegistryArgs](t), schemaFor[UpdateCacheRegistryArgs](t)} {
		require.Contains(t, schema.Properties["policy"].Types, "object")
		require.Contains(t, schema.Properties["policy"].Types, "null")
		for _, optional := range []string{"description", "emoji", "color", "policy"} {
			require.NotContains(t, schema.Required, optional)
		}
	}

	updateSchema := schemaFor[UpdateCacheRegistryArgs](t)
	require.Equal(t, "string", updateSchema.Properties["name"].Type)
	require.Empty(t, updateSchema.Properties["name"].Types)
}

func TestRepositoryConnectionArgsSchemas(t *testing.T) {
	require.Equal(t, []string{"org_slug"}, sortedRequired[ListRepositoryConnectionsArgs](t))
	require.Equal(t, []string{"connection_id", "org_slug"}, sortedRequired[GetRepositoryConnectionArgs](t))
}

func TestListOrganizationUsageArgsSchema(t *testing.T) {
	tool, _, _ := ListOrganizationUsage()
	s := tool.InputSchema.(*jsonschema.Schema)
	require.Equal(t, []string{"org_slug", "resource"}, sortedToolRequired(t, s))
	require.Len(t, s.Properties["resource"].Enum, 17)
	require.Contains(t, s.Properties["resource"].Enum, "managed_tests")
	require.InDelta(t, 500, *s.Properties["per_page"].Maximum, 0)
}

func TestCreateBuildArgsSchema(t *testing.T) {
	req := sortedRequired[CreateBuildArgs](t)
	require.Equal(t, []string{"branch", "commit", "message", "org_slug", "pipeline_slug"}, req)
}

func TestListAnnotationsArgsSchema(t *testing.T) {
	s := schemaFor[ListAnnotationsArgs](t)
	req := sortedToolRequired(t, s)
	require.Equal(t, []string{"build_number", "org_slug", "pipeline_slug"}, req)

	for _, opt := range []string{"page", "per_page"} {
		require.NotContains(t, s.Required, opt, "%s should be optional", opt)
	}
}

func TestGetFailedTestExecutionsArgsSchema(t *testing.T) {
	s := schemaFor[GetFailedTestExecutionsArgs](t)
	req := sortedToolRequired(t, s)
	require.Equal(t, []string{"org_slug", "run_id", "test_suite_slug"}, req)

	for _, opt := range []string{"include_failure_expanded", "page", "per_page"} {
		require.NotContains(t, s.Required, opt, "%s should be optional", opt)
	}
}

func TestReadLogsParamsSchema(t *testing.T) {
	s := schemaFor[ReadLogsParams](t)
	req := sortedToolRequired(t, s)
	require.Equal(t, []string{"build_number", "job_id", "org_slug", "pipeline_slug"}, req)

	for _, opt := range []string{"cache_ttl", "force_refresh", "seek", "limit"} {
		require.NotContains(t, s.Required, opt, "%s should be optional", opt)
	}

	require.Contains(t, s.Properties["seek"].Description, "Zero-based row")
	require.Contains(t, s.Properties["limit"].Description, "0 reads all remaining entries")
}

func TestSearchLogsParamsSchema(t *testing.T) {
	s := schemaFor[SearchLogsParams](t)
	req := sortedToolRequired(t, s)
	require.Equal(t, []string{"build_number", "job_id", "org_slug", "pattern", "pipeline_slug"}, req)

	for _, opt := range []string{"cache_ttl", "force_refresh", "context", "before_context", "after_context", "case_sensitive", "invert_match", "reverse", "seek_start", "limit"} {
		require.NotContains(t, s.Required, opt, "%s should be optional", opt)
	}

	expectedDescriptions := map[string]string{
		"build_number":   "Sequential build number, not the build UUID",
		"job_id":         "Buildkite job UUID",
		"cache_ttl":      "Go duration; defaults to 30s",
		"force_refresh":  "Bypass cached log data",
		"pattern":        "Go regular expression",
		"context":        "Lines before and after each match; overrides before_context and after_context when nonzero",
		"before_context": "Earlier lines in the log before each match, even with reverse; ignored when context is nonzero",
		"after_context":  "Later lines in the log after each match, even with reverse; ignored when context is nonzero",
		"reverse":        "Return matches last to first, applying limit in that order; context lines stay in file order",
		"seek_start":     "Zero-based starting row; 0 uses the default (log end when reverse)",
		"limit":          "Maximum matches to return; 0 returns all",
	}
	for property, description := range expectedDescriptions {
		require.Equal(t, description, s.Properties[property].Description, "%s has the wrong description", property)
	}
}

func TestTailLogsParamsSchema(t *testing.T) {
	s := schemaFor[TailLogsParams](t)
	req := sortedToolRequired(t, s)
	require.Equal(t, []string{"build_number", "job_id", "org_slug", "pipeline_slug"}, req)

	for _, opt := range []string{"cache_ttl", "force_refresh", "tail"} {
		require.NotContains(t, s.Required, opt, "%s should be optional", opt)
	}

	require.Contains(t, s.Properties["tail"].Description, "defaults to 10")
}

func TestListArtifactsForBuildArgsSchema(t *testing.T) {
	s := schemaFor[ListArtifactsForBuildArgs](t)
	req := sortedToolRequired(t, s)
	require.Equal(t, []string{"build_number", "org_slug", "pipeline_slug"}, req)

	for _, opt := range []string{"page", "per_page"} {
		require.NotContains(t, s.Required, opt, "%s should be optional", opt)
	}
}

func TestListArtifactsForJobArgsSchema(t *testing.T) {
	s := schemaFor[ListArtifactsForJobArgs](t)
	req := sortedToolRequired(t, s)
	require.Equal(t, []string{"build_number", "job_id", "org_slug", "pipeline_slug"}, req)

	for _, opt := range []string{"page", "per_page"} {
		require.NotContains(t, s.Required, opt, "%s should be optional", opt)
	}
}

func TestGetArtifactArgsSchema(t *testing.T) {
	req := sortedRequired[GetArtifactArgs](t)
	require.Equal(t, []string{"artifact_id", "build_number", "job_id", "org_slug", "pipeline_slug"}, req)
}

func TestGetTestArgsSchema(t *testing.T) {
	s := schemaFor[GetTestArgs](t)
	require.Equal(t, []string{"org_slug", "test_id", "test_suite_slug"}, sortedRequired[GetTestArgs](t))

	for _, property := range []string{"period", "min_timestamp", "max_timestamp"} {
		require.Contains(t, s.Properties, property)
		require.NotContains(t, s.Required, property, "%s should be optional", property)
	}

	require.Equal(t, "string", s.Properties["min_timestamp"].Type)
	require.Equal(t, "string", s.Properties["max_timestamp"].Type)
	require.Contains(t, s.Properties["min_timestamp"].Description, "RFC3339")
	require.Contains(t, s.Properties["max_timestamp"].Description, "RFC3339")
	require.Contains(t, s.Properties["period"].Description, "Cannot be combined")
}

func TestListTestsArgsSchema(t *testing.T) {
	s := schemaFor[ListTestsArgs](t)
	require.Equal(t, []string{"org_slug", "test_suite_slug"}, sortedRequired[ListTestsArgs](t))

	optional := []string{
		"page", "per_page", "period", "min_timestamp", "max_timestamp", "min_executions",
		"labels", "branch", "owners", "state", "tags", "sort_by", "order",
	}
	for _, property := range optional {
		require.Contains(t, s.Properties, property)
		require.NotContains(t, s.Required, property, "%s should be optional", property)
	}

	require.Equal(t, "string", s.Properties["min_timestamp"].Type)
	require.Equal(t, "string", s.Properties["max_timestamp"].Type)
	require.Equal(t, "integer", s.Properties["min_executions"].Type)
	require.Contains(t, s.Properties["min_executions"].Description, "at least this many executions")
	require.Contains(t, s.Properties["min_timestamp"].Description, "RFC3339")
	require.Contains(t, s.Properties["max_timestamp"].Description, "RFC3339")
	require.Contains(t, s.Properties["period"].Description, "Cannot be combined")
	require.Contains(t, s.Properties["period"].Description, "cannot exceed the organization's maximum")
	require.Contains(t, s.Properties["state"].Description, "enabled")
	require.Contains(t, s.Properties["sort_by"].Description, "reliability")
	require.Contains(t, s.Properties["order"].Description, "asc")
}

func TestListTestsForBuildArgsSchema(t *testing.T) {
	s := schemaFor[ListTestsForBuildArgs](t)
	require.Equal(t, []string{"build_uuid", "org_slug"}, sortedRequired[ListTestsForBuildArgs](t))

	for _, property := range []string{"page", "per_page", "labels", "branch", "owners", "state", "tags", "sort_by", "order"} {
		require.Contains(t, s.Properties, property)
		require.NotContains(t, s.Required, property, "%s should be optional", property)
	}
	require.Contains(t, s.Properties["build_uuid"].Description, "not the pipeline build number")
}

func TestListTestRunsArgsSchema(t *testing.T) {
	s := schemaFor[ListTestRunsArgs](t)
	req := sortedToolRequired(t, s)
	require.Equal(t, []string{"org_slug", "test_suite_slug"}, req)

	for _, opt := range []string{"page", "per_page"} {
		require.NotContains(t, s.Required, opt, "%s should be optional", opt)
	}
}

func TestListTestSuitesForPipelineArgsSchema(t *testing.T) {
	s := schemaFor[ListTestSuitesForPipelineArgs](t)
	req := sortedToolRequired(t, s)
	require.Equal(t, []string{"org_slug", "pipeline_slug"}, req)

	for _, opt := range []string{"page", "per_page"} {
		require.Contains(t, s.Properties, opt)
		require.NotContains(t, s.Required, opt, "%s should be optional", opt)
	}
}

func TestGetTestRunArgsSchema(t *testing.T) {
	req := sortedRequired[GetTestRunArgs](t)
	require.Equal(t, []string{"org_slug", "run_id", "test_suite_slug"}, req)
}

func TestTestWorkflowArgsSchema(t *testing.T) {
	list := schemaFor[ListTestWorkflowsArgs](t)
	require.Equal(t, []string{"org_slug", "test_suite_slug"}, sortedRequired[ListTestWorkflowsArgs](t))
	for _, property := range []string{"page", "per_page"} {
		require.Contains(t, list.Properties, property)
		require.NotContains(t, list.Required, property)
	}
	require.Contains(t, list.Properties["test_suite_slug"].Description, "UUID")
	require.Equal(t, []string{"org_slug", "test_suite_slug", "workflow_id"}, sortedRequired[GetTestWorkflowArgs](t))
	get := schemaFor[GetTestWorkflowArgs](t)
	require.Contains(t, get.Properties["test_suite_slug"].Description, "UUID")
	require.Contains(t, get.Properties["workflow_id"].Description, "list_test_workflows")
}

func TestListPipelinesArgsSchema(t *testing.T) {
	s := schemaFor[ListPipelinesArgs](t)
	req := sortedToolRequired(t, s)
	require.Equal(t, []string{"org_slug"}, req)

	for _, opt := range []string{"name", "repository", "page", "per_page", "detail_level"} {
		require.NotContains(t, s.Required, opt, "%s should be optional", opt)
	}
}

func TestListJobsArgsSchemaFilters(t *testing.T) {
	s := schemaFor[ListJobsArgs](t)
	require.Equal(t, []string{"build_number", "org_slug", "pipeline_slug"}, sortedRequired[ListJobsArgs](t))

	for _, opt := range []string{"step_key", "group_key"} {
		require.Contains(t, s.Properties, opt)
		require.NotContains(t, s.Required, opt, "%s should be optional", opt)
	}

	require.Equal(t, "Filter jobs by step key. Includes all parallel jobs for the step", s.Properties["step_key"].Description)
	require.Equal(t, "Filter jobs by group key. Includes all jobs in the group", s.Properties["group_key"].Description)
}

func TestUnblockJobArgsSchema(t *testing.T) {
	s := schemaFor[UnblockJobArgs](t)
	req := sortedToolRequired(t, s)
	require.Equal(t, []string{"build_number", "job_id", "org_slug", "pipeline_slug"}, req)

	for _, opt := range []string{"fields"} {
		require.NotContains(t, s.Required, opt, "%s should be optional", opt)
	}
}

func TestCancelJobArgsSchema(t *testing.T) {
	require.Equal(t, []string{"job_id", "org_slug"}, sortedRequired[CancelJobArgs](t))
}

func TestGetJobConcurrencyArgsSchema(t *testing.T) {
	s := schemaFor[GetJobConcurrencyArgs](t)
	require.Equal(t, []string{"job_id", "org_slug"}, sortedToolRequired(t, s))
	require.Len(t, s.Properties, 3, "only org, job UUID and optional telemetry; no pagination or group membership controls")
}

func TestGetJobDiagnosticsArgsSchema(t *testing.T) {
	s := schemaFor[GetJobDiagnosticsArgs](t)
	require.Equal(t, []string{"job_id", "org_slug"}, sortedToolRequired(t, s))
	require.Contains(t, s.Properties["job_id"].Description, "UUID")
	require.Equal(t, "string", s.Properties["include"].Type)
	for _, value := range []string{"auto", "dependencies", "errors", "events", "insights", "guidance"} {
		require.Contains(t, s.Properties["include"].Description, value)
	}
	require.Len(t, s.Properties, 4, "only org, job UUID, includes and optional telemetry")
}

func TestListJobsArgsSchemaOptionalFields(t *testing.T) {
	s := schemaFor[ListJobsArgs](t)
	req := sortedToolRequired(t, s)
	require.Equal(t, []string{"build_number", "org_slug", "pipeline_slug"}, req)

	for _, opt := range []string{"state", "detail_level", "include_retried_jobs", "per_page", "after", "before", "include_agent"} {
		require.NotContains(t, s.Required, opt, "%s should be optional", opt)
	}
}

func TestListClustersArgsSchema(t *testing.T) {
	s := schemaFor[ListClustersArgs](t)
	req := sortedToolRequired(t, s)
	require.Equal(t, []string{"org_slug"}, req)

	for _, opt := range []string{"page", "per_page"} {
		require.NotContains(t, s.Required, opt, "%s should be optional", opt)
	}
}

func TestGetClusterArgsSchema(t *testing.T) {
	req := sortedRequired[GetClusterArgs](t)
	require.Equal(t, []string{"cluster_id", "org_slug"}, req)
}

func TestClusterTokenArgsSchema(t *testing.T) {
	require.Equal(t, []string{"cluster_id", "org_slug"}, sortedRequired[ListClusterTokensArgs](t))
	require.Equal(t, []string{"cluster_id", "org_slug", "token_id"}, sortedRequired[GetClusterTokenArgs](t))
	createTool, _, _ := CreateClusterToken()
	updateTool, _, _ := UpdateClusterToken()
	create := createTool.InputSchema.(*jsonschema.Schema)
	update := updateTool.InputSchema.(*jsonschema.Schema)
	require.Equal(t, []string{"cluster_id", "description", "org_slug"}, sortedToolRequired(t, create))
	require.Equal(t, []string{"cluster_id", "org_slug", "token_id"}, sortedToolRequired(t, update))
	for _, schema := range []*jsonschema.Schema{create, update} {
		for _, field := range []string{"permissions", "allowed_queue_ids"} {
			require.Equal(t, []string{"array"}, schema.Properties[field].Types)
			require.Equal(t, "string", schema.Properties[field].Items.Type)
			require.NotContains(t, schema.Required, field)
		}
		require.Equal(t, []string{"boolean"}, schema.Properties["allow_all_queues"].Types)
		require.NotContains(t, schema.Required, "allow_all_queues")
		require.Contains(t, schema.Properties["permissions"].Description, "[] grants no actions")
	}
	require.Contains(t, create.Properties["permissions"].Description, "defaults to full")
	require.Contains(t, update.Properties["permissions"].Description, "preserves permissions")
	require.Contains(t, update.Properties["allowed_queue_ids"].Description, "without changing allow_all_queues")
	require.Contains(t, create.Properties, "expires_at")
	require.NotContains(t, update.Properties, "expires_at")
}

func TestListClusterSecretsArgsSchema(t *testing.T) {
	s := schemaFor[ListClusterSecretsArgs](t)
	req := sortedToolRequired(t, s)
	require.Equal(t, []string{"cluster_id", "org_slug"}, req)

	for _, opt := range []string{"page", "per_page"} {
		require.Contains(t, s.Properties, opt)
		require.NotContains(t, s.Required, opt, "%s should be optional", opt)
	}
}

func TestGetClusterSecretArgsSchema(t *testing.T) {
	req := sortedRequired[GetClusterSecretArgs](t)
	require.Equal(t, []string{"cluster_id", "org_slug", "secret_id"}, req)
}

func TestCreateClusterSecretArgsSchema(t *testing.T) {
	s := schemaFor[CreateClusterSecretArgs](t)
	req := sortedToolRequired(t, s)
	require.Equal(t, []string{"cluster_id", "key", "org_slug", "value"}, req)

	for _, opt := range []string{"description", "policy"} {
		require.Contains(t, s.Properties, opt)
		require.NotContains(t, s.Required, opt, "%s should be optional", opt)
	}
}

func TestListAgentsArgsSchema(t *testing.T) {
	s := schemaFor[ListAgentsArgs](t)
	req := sortedToolRequired(t, s)
	require.Equal(t, []string{"org_slug"}, req)

	for _, opt := range []string{"name", "hostname", "version", "cluster_queue_id", "page", "per_page", "detail_level"} {
		require.Contains(t, s.Properties, opt)
		require.NotContains(t, s.Required, opt, "%s should be optional", opt)
	}

	require.Equal(t, "Filter agents by cluster queue ID (UUID)", s.Properties["cluster_queue_id"].Description)
}

func TestGetAgentArgsSchema(t *testing.T) {
	s := schemaFor[GetAgentArgs](t)
	req := sortedToolRequired(t, s)
	require.Equal(t, []string{"agent_id", "org_slug"}, req)
	require.NotContains(t, s.Required, "detail_level")
}

func TestListClusterQueuesArgsSchema(t *testing.T) {
	s := schemaFor[ListClusterQueuesArgs](t)
	req := sortedToolRequired(t, s)
	require.Equal(t, []string{"cluster_id", "org_slug"}, req)

	for _, opt := range []string{"page", "per_page"} {
		require.NotContains(t, s.Required, opt, "%s should be optional", opt)
	}
}

func TestGetClusterQueueArgsSchema(t *testing.T) {
	req := sortedRequired[GetClusterQueueArgs](t)
	require.Equal(t, []string{"cluster_id", "org_slug", "queue_id"}, req)
}

func TestGetBuildTestEngineRunsArgsSchema(t *testing.T) {
	req := sortedRequired[GetBuildTestEngineRunsArgs](t)
	require.Equal(t, []string{"build_number", "org_slug", "pipeline_slug"}, req)
}

func TestListSkillsArgsSchema(t *testing.T) {
	s := schemaFor[ListSkillsArgs](t)
	require.Empty(t, sortedToolRequired(t, s))
	require.Contains(t, s.Properties, "query")
}

func TestLoadSkillArgsSchema(t *testing.T) {
	s := schemaFor[LoadSkillArgs](t)
	require.Equal(t, []string{"skill_name"}, sortedToolRequired(t, s))
	require.Contains(t, s.Properties, "file")
}

func TestTestPoolArgsSchema(t *testing.T) {
	s := schemaFor[ListTestPoolsArgs](t)
	require.Equal(t, []string{"build_uuid", "org_slug", "pipeline_uuid"}, sortedToolRequired(t, s))
	require.NotContains(t, s.Properties, "page", "scheduler pagination uses opaque cursors")
	require.Contains(t, s.Properties["build_uuid"].Description, "not the sequential build number")
	require.Contains(t, s.Properties["pipeline_uuid"].Description, "not its slug")
	for _, cursor := range []string{"after", "before"} {
		require.Contains(t, s.Properties[cursor].Description, "mutually exclusive")
	}
	require.Equal(t, []string{"build_uuid", "org_slug", "pool_uuid"}, sortedRequired[GetTestPoolArgs](t))
}
