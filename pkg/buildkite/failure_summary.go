package buildkite

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/buildkite/buildkite-mcp-server/pkg/trace"
	"github.com/buildkite/buildkite-mcp-server/pkg/utils"
	"github.com/buildkite/go-buildkite/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/attribute"
)

const (
	defaultFailureSummaryLogTail         = 50
	maxFailureSummaryLogTail             = 200
	defaultFailureSummaryJobs            = 10
	maxFailureSummaryJobs                = 50
	defaultFailureSummaryAnnotations     = 20
	maxFailureSummaryAnnotations         = 100
	failureSummaryAnnotationPageSize     = 100
	failureSummaryAnnotationScanPages    = 5
	defaultFailureSummaryTestRuns        = 5
	maxFailureSummaryTestRuns            = 20
	defaultFailureSummaryFailedTests     = 50
	maxFailureSummaryFailedTests         = 100
	defaultFailureSummaryArtifacts       = 10
	maxFailureSummaryArtifacts           = 100
	failureSummaryArtifactPageSize       = 100
	failureSummaryRunExecutionsPageSize  = 100
	failureSummaryEntryContentByteLimit  = 4 * 1024
	failureSummaryTestByteLimit          = 16 * 1024
	failureSummaryLogJobContentByteLimit = 64 * 1024
	failureSummaryLogContentByteLimit    = 128 * 1024
	failureSummaryAnnotationContentLimit = 64 * 1024
	failureSummaryTestContentByteLimit   = 64 * 1024
	failureSummaryContentByteLimit       = failureSummaryLogContentByteLimit + failureSummaryAnnotationContentLimit + failureSummaryTestContentByteLimit
	failureSummaryConcurrency            = 4
	failureSummaryErrorTailLimit         = 4
	// Bounds how far soft-failed jobs can push the scan for blocking failures.
	failureSummaryPrimaryJobPages = 5
)

// GetBuildFailureSummaryArgs controls the amount of diagnostic context returned
// by get_build_failure_summary. Pointer booleans let omitted values default to
// true while still allowing callers to disable an optional section.
type GetBuildFailureSummaryArgs struct {
	ToolInput
	OrgSlug                string `json:"org_slug"`
	PipelineSlug           string `json:"pipeline_slug"`
	BuildNumber            string `json:"build_number"`
	LogTail                int    `json:"log_tail,omitempty" jsonschema:"Log lines to include for each failed, timed-out, canceled, or promised-failing job (default 50, max 200)"`
	MaxJobs                int    `json:"max_jobs,omitempty" jsonschema:"Default 10, max 50 or a lower server limit. Priority: blocking failures, timeouts and expired jobs, then canceled jobs, then soft failures. If include_never_ran_jobs is true, dependency failures precede broken jobs in the remaining slots."`
	MaxAnnotations         int    `json:"max_annotations,omitempty" jsonschema:"Maximum error or warning annotations to return (default 20, max 100); the server scans at most 500 total annotations"`
	MaxTestRuns            int    `json:"max_test_runs,omitempty" jsonschema:"Maximum Test Engine runs to scan for failure details of the returned failed tests (default 5, max 20); the runs holding the most returned failed tests are scanned first"`
	MaxFailedTests         int    `json:"max_failed_tests,omitempty" jsonschema:"Maximum failed Test Engine tests to return for the build (default 50, max 100)"`
	MaxArtifacts           int    `json:"max_artifacts,omitempty" jsonschema:"Maximum artifacts to list from the returned failed, timed-out, and canceled jobs, shared evenly across those jobs (default 10, max 100)"`
	ContentLimitBytes      int    `json:"content_limit_bytes,omitempty" jsonschema:"Maximum bytes for the response payload (default and max 262144); lower it to fit clients with small tool-result limits, combining with log_tail and max_jobs for finer trimming"`
	IncludeLogs            *bool  `json:"include_logs,omitempty" jsonschema:"Include a bounded log tail for failed, timed-out, canceled, and promised-failing jobs (default true)"`
	IncludeAnnotations     *bool  `json:"include_annotations,omitempty" jsonschema:"Include error and warning annotation bodies (default true)"`
	IncludeFailedTests     *bool  `json:"include_failed_tests,omitempty" jsonschema:"Include Test Engine tests whose executions in this build all failed, when the build has Test Engine runs (default true)"`
	IncludeArtifacts       *bool  `json:"include_artifacts,omitempty" jsonschema:"List job artifacts (default true) unless the reported scopes exclude read_artifacts"`
	IncludeFailureExpanded *bool  `json:"include_failure_expanded,omitempty" jsonschema:"Include expanded test failure details such as stack traces within the summary's bounded test-content budget (default true); set false to keep failed_tests to the one-line failure_reason"`
	IncludeNeverRanJobs    *bool  `json:"include_never_ran_jobs,omitempty" jsonschema:"Also list jobs that never ran, in the max_jobs slots left after failed and canceled jobs: waiting_failed, blocked_failed and unblocked_failed (stopped by a failed dependency) and broken (excluded by pipeline configuration) (default true). They have no log and never explain why a build failed; job_state_counts tallies them either way. Set false to omit them and shrink the response"`
}

// FailureSummaryJobStateCounts wraps buildkite.JobStateCounts and adds
// Truncated, which is always false — the API returns a complete server-side
// tally, so callers can rely on it without paginating list_jobs.
type FailureSummaryJobStateCounts struct {
	buildkite.JobStateCounts
	Truncated bool `json:"truncated"`
}

type BuildFailureSummaryBuild struct {
	BuildSummary
	Blocked bool `json:"blocked"`
	// JobStateCounts tallies every job in the build by state, so the jobs
	// below can be confirmed as the build's only problems without listing
	// jobs. Omitted when the API does not return it.
	JobStateCounts *FailureSummaryJobStateCounts `json:"job_state_counts,omitempty"`
	ScheduledAt    *buildkite.Timestamp          `json:"scheduled_at,omitempty"`
	StartedAt      *buildkite.Timestamp          `json:"started_at,omitempty"`
}

type FailureSummaryLogEntry struct {
	TerseLogEntry
	ContentTruncated bool `json:"content_truncated,omitempty"`
}

type FailureSummaryErrorRecord struct {
	ID      string `json:"id"`
	App     string `json:"app"`
	State   string `json:"state"`
	Kind    string `json:"kind,omitempty"`
	Message string `json:"message,omitempty"`
}

type FailureSummaryJob struct {
	JobSummary
	PromisedExitStatus   *int                       `json:"promised_exit_status,omitempty"`
	PromisedExitStatusAt *buildkite.Timestamp       `json:"promised_exit_status_at,omitempty"`
	ExpiredAt            *buildkite.Timestamp       `json:"expired_at,omitempty"`
	LogTail              []FailureSummaryLogEntry   `json:"log_tail,omitempty"`
	LogTotalRows         *int64                     `json:"log_total_rows,omitempty"`
	LogTruncated         bool                       `json:"log_truncated,omitempty"`
	LogContentTruncated  bool                       `json:"log_content_truncated,omitempty"`
	LogEntriesOmitted    int                        `json:"log_entries_omitted,omitempty"`
	LogError             string                     `json:"log_error,omitempty"`
	ErrorRecord          *FailureSummaryErrorRecord `json:"error_record,omitempty"`
	ErrorTailAvailable   bool                       `json:"error_tail_available,omitempty"`
	Next                 string                     `json:"next,omitempty"`
	// Failed-test fields are set only on terminal failed and timed-out jobs
	// when the build has Test Engine data. FailedTestsStatus is always one of
	// the failedTestsStatus* values on those jobs; FailedTestsHint carries the
	// reaction guidance whenever the list is absent, empty, or may still grow.
	FailedTests          []FailureSummaryFailedTest `json:"failed_tests,omitempty"`
	FailedTestsStatus    string                     `json:"failed_tests_status,omitempty"`
	FailedTestsHint      string                     `json:"failed_tests_hint,omitempty"`
	FailedTestsTruncated bool                       `json:"failed_tests_truncated,omitempty"`
	// Artifacts are set only on jobs that ran to a terminal state, ranked by
	// failureArtifactRank; get_artifact takes an artifact's id with this
	// job's id. ArtifactsTruncated reports that the job has more artifacts.
	Artifacts          []FailureSummaryArtifact `json:"artifacts,omitempty"`
	ArtifactsTruncated bool                     `json:"artifacts_truncated,omitempty"`
}

// FailureSummaryArtifact is an artifact listed on the job that uploaded it.
// It carries only what an agent needs to choose and fetch a file: the job is
// its parent, and checksums, states and file names (the end of path) are
// left to list_artifacts_for_job.
type FailureSummaryArtifact struct {
	ID       string `json:"id"`
	Path     string `json:"path,omitempty"`
	MimeType string `json:"mime_type,omitempty"`
	FileSize int64  `json:"file_size,omitempty"`
}

func failureSummaryArtifacts(artifacts []buildkite.Artifact) []FailureSummaryArtifact {
	results := make([]FailureSummaryArtifact, len(artifacts))
	for i, artifact := range artifacts {
		results[i] = FailureSummaryArtifact{
			ID:       artifact.ID,
			Path:     artifact.Path,
			MimeType: artifact.MimeType,
			FileSize: artifact.FileSize,
		}
	}
	return results
}

type FailureSummaryAnnotation struct {
	AnnotationSummary
	Body          string `json:"body"`
	BodyTruncated bool   `json:"body_truncated,omitempty"`
}

// FailureSummaryFailedTest is a Test Engine test whose executions within one
// terminally failed job all failed — tests rescued by a job retry never enter
// (their jobs are not queried) and tests rescued by an in-job framework retry
// are excluded by the per-job "result:^failed" tag filter. Failure detail
// fields come from the newest matching failed execution found while scanning
// the Test Engine runs that hold the returned tests, most affected runs
// first; a test whose suite cannot be read from its URL falls back to the
// build's runs in listed order. When no execution was matched for the test —
// its run was past the scan cap, past the first page of the run's failed
// executions, unlisted on the build, or the lookup failed —
// failure_detail_status says so, and get_failed_executions with
// test_suite_slug and run_id fetches the detail. Labels are the test's Test
// Engine labels, such as "flaky", and ExecutionsCountByResult counts its
// executions within the job; the list call already returns both.
type FailureSummaryFailedTest struct {
	TestID                  string                      `json:"test_id"`
	Name                    string                      `json:"name,omitempty"`
	Scope                   string                      `json:"scope,omitempty"`
	Location                string                      `json:"location,omitempty"`
	FileName                string                      `json:"file_name,omitempty"`
	WebURL                  string                      `json:"web_url,omitempty"`
	Labels                  []string                    `json:"labels,omitempty"`
	ExecutionsCountByResult map[string]int              `json:"executions_count_by_result,omitempty"`
	TestSuiteSlug           string                      `json:"test_suite_slug,omitempty"`
	RunID                   string                      `json:"run_id,omitempty"`
	FailureReason           string                      `json:"failure_reason,omitempty"`
	FailureExpanded         []buildkite.FailureExpanded `json:"failure_expanded,omitempty"`
	FailureDetailStatus     string                      `json:"failure_detail_status,omitempty"`
	ContentTruncated        bool                        `json:"content_truncated,omitempty"`
}

// failureDetailStatusNotRetrieved marks a failed-test entry whose
// failure_reason and failure_expanded were not fetched, so a blank
// failure_reason is never read as "the test recorded no reason". It is the
// only value; a retrieved detail leaves the field empty.
const failureDetailStatusNotRetrieved = "not_retrieved"

// Failed-test statuses distinguish the three reasons a terminally failed job
// can show no failed tests — the job failed outside its tests, ingestion has
// not caught up, or the lookup itself failed — so an agent never mistakes
// absence for "its tests passed".
const (
	failedTestsStatusFound            = "found"
	failedTestsStatusNoneRecorded     = "none_recorded"
	failedTestsStatusIngestionPending = "ingestion_pending"
	failedTestsStatusUnavailable      = "unavailable"
)

// Hints ride alongside non-found statuses (and a found list that may still
// grow) to tell the agent how to react at the moment of ambiguity. They are
// deliberately absent from a complete found list, where the data speaks for
// itself.
const (
	failedTestsHintNoneRecorded     = "No terminally failed enabled tests are recorded for this job; it likely failed outside its tests (setup, infrastructure, timeout), never uploaded results, or only muted tests failed. Diagnose from log_tail; do not conclude its tests passed."
	failedTestsHintIngestionPending = "Test results are still being ingested; this list may be empty or incomplete right now. Diagnose from log_tail and re-call this tool after the build settles."
	failedTestsHintIngestionPartial = "Test results are still being ingested; more failed tests may appear."
	failedTestsHintUnavailable      = "The failed-test lookup failed for this job; test results may exist. Diagnose from log_tail. A 403 means the token lacks the read_suites scope."
	// failedTestsHintBudgetExhausted takes the job ID; it rides on a found
	// job whose entries were all displaced by earlier jobs' entries.
	failedTestsHintBudgetExhausted = "This job has failed tests, but max_failed_tests was used up by earlier jobs so none are listed here. Raise max_failed_tests, or call list_tests_for_build with state \"enabled\" and tags \"build.job_id:%s,result:^failed\" (the state filter keeps muted tests out, as this summary does)."
)

const (
	testEngineStatusActive = "active"
	testEngineStatusNoData = "no_data"
)

type BuildFailureSummary struct {
	Build                BuildFailureSummaryBuild   `json:"build"`
	Jobs                 []FailureSummaryJob        `json:"jobs"`
	JobLimit             int                        `json:"job_limit"`
	JobsTruncated        bool                       `json:"jobs_truncated,omitempty"`
	Annotations          []FailureSummaryAnnotation `json:"annotations,omitempty"`
	AnnotationsTruncated bool                       `json:"annotations_truncated,omitempty"`
	// TestEngine says whether the build has Test Engine data at all ("active"
	// or "no_data"), so an absent failed_tests section is never ambiguous
	// between "no tests" and "no Test Engine". Omitted when the failed-tests
	// section is disabled or unconfigured.
	TestEngine        string   `json:"test_engine,omitempty"`
	ContentBytes      int      `json:"content_bytes"`
	ContentLimitBytes int      `json:"content_limit_bytes"`
	ContentTruncated  bool     `json:"content_truncated,omitempty"`
	Warnings          []string `json:"warnings,omitempty"`
}

func defaultTrue(value *bool) bool {
	return value == nil || *value
}

func boundedValue(value, defaultValue, maxValue int) int {
	if value <= 0 {
		return defaultValue
	}
	return min(value, maxValue)
}

func boundedFailureSummaryJobs(value, configuredMax int) int {
	if configuredMax <= 0 {
		configuredMax = defaultFailureSummaryJobs
	}
	configuredMax = min(configuredMax, maxFailureSummaryJobs)
	return boundedValue(value, min(defaultFailureSummaryJobs, configuredMax), configuredMax)
}

func failureSummaryBuild(build buildkite.Build) BuildFailureSummaryBuild {
	var jobStateCounts *FailureSummaryJobStateCounts
	if build.JobStateCounts != nil {
		jobStateCounts = &FailureSummaryJobStateCounts{JobStateCounts: *build.JobStateCounts}
	}
	return BuildFailureSummaryBuild{
		BuildSummary:   summarizeBuild(build),
		Blocked:        build.Blocked,
		JobStateCounts: jobStateCounts,
		ScheduledAt:    build.ScheduledAt,
		StartedAt:      build.StartedAt,
	}
}

func isPrimaryFailureSummaryJob(job buildkite.Job) bool {
	switch job.State {
	case "failed", "timed_out", "expired":
		return true
	case "running":
		return job.PromisedExitStatus != nil && *job.PromisedExitStatus != 0
	default:
		return false
	}
}

func isCanceledFailureSummaryJob(job buildkite.Job) bool {
	return job.State == "canceled"
}

// Jobs that never ran because a dependency failed. They appear only in builds
// that actually failed, so they are evidence of the failure even though they
// carry no log.
func isDependencyFailedFailureSummaryJob(job buildkite.Job) bool {
	switch job.State {
	case "waiting_failed", "blocked_failed", "unblocked_failed":
		return true
	default:
		return false
	}
}

// Jobs that pipeline configuration excluded when the build was created (if or
// branches mismatch, parallelism 0, skip). Never caused by another job and
// routine in passing builds.
func isBrokenFailureSummaryJob(job buildkite.Job) bool {
	return job.State == "broken"
}

func isDownstreamFailureSummaryJob(job buildkite.Job) bool {
	return isDependencyFailedFailureSummaryJob(job) || isBrokenFailureSummaryJob(job)
}

func shouldReadFailureLog(job buildkite.Job) bool {
	return isCanceledFailureSummaryJob(job) || (job.State != "expired" && isPrimaryFailureSummaryJob(job))
}

func failureSummaryJob(job buildkite.Job) FailureSummaryJob {
	result := FailureSummaryJob{
		JobSummary:           summarizeJob(job),
		PromisedExitStatus:   job.PromisedExitStatus,
		PromisedExitStatusAt: job.PromisedExitStatusAt,
		ExpiredAt:            job.ExpiredAt,
	}
	if isDownstreamFailureSummaryJob(job) {
		// Never reached an agent, so the log is known to be empty rather than unread.
		var zero int64
		result.LogTotalRows = &zero
	}
	return result
}

func truncateUTF8Bytes(value string, limit int) (string, bool) {
	if len(value) <= limit {
		return value, false
	}
	if limit <= 0 {
		return "", true
	}

	const ellipsis = "…"
	prefixLimit := limit
	if limit >= len(ellipsis) {
		prefixLimit -= len(ellipsis)
	} else {
		return utf8Prefix(value, limit), true
	}
	return utf8Prefix(value, prefixLimit) + ellipsis, true
}

func utf8Prefix(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	for limit > 0 && !utf8.RuneStart(value[limit]) {
		limit--
	}
	return value[:limit]
}

func failureSummaryAnnotations(annotations []buildkite.Annotation, limit int) ([]FailureSummaryAnnotation, bool) {
	results := make([]FailureSummaryAnnotation, 0, min(len(annotations), limit))
	truncated := false
	for _, annotation := range annotations {
		if annotation.Style != "error" && annotation.Style != "warning" {
			continue
		}
		if len(results) >= limit {
			truncated = true
			continue
		}
		body, bodyTruncated := truncateUTF8Bytes(annotation.Body, failureSummaryEntryContentByteLimit)
		results = append(results, FailureSummaryAnnotation{
			AnnotationSummary: summarizeAnnotations([]buildkite.Annotation{annotation})[0],
			Body:              body,
			BodyTruncated:     bodyTruncated,
		})
	}
	return results, truncated
}

func loadFailureAnnotations(ctx context.Context, client AnnotationsClient, args GetBuildFailureSummaryArgs, limit int) ([]FailureSummaryAnnotation, bool, error) {
	results := make([]FailureSummaryAnnotation, 0, limit)
	page := 1

	for pagesScanned := range failureSummaryAnnotationScanPages {
		annotations, response, err := client.ListByBuild(ctx, args.OrgSlug, args.PipelineSlug, args.BuildNumber, &buildkite.AnnotationListOptions{
			ListOptions: buildkite.ListOptions{Page: page, PerPage: failureSummaryAnnotationPageSize},
			Scope:       "all",
			BodyFormat:  annotationBodyFormatRaw,
		})
		if err != nil {
			if isBuildkiteUnauthorized(err) {
				return nil, false, ErrUnauthorized
			}
			return results, true, err
		}

		remaining := limit - len(results)
		pageResults, pageTruncated := failureSummaryAnnotations(annotations, remaining)
		results = append(results, pageResults...)

		hasNextPage := response != nil && response.NextPage > 0
		if pageTruncated {
			return results, true, nil
		}
		if len(results) >= limit {
			return results, hasNextPage, nil
		}
		if !hasNextPage {
			return results, false, nil
		}
		if pagesScanned+1 >= failureSummaryAnnotationScanPages {
			return results, true, nil
		}
		page = response.NextPage
	}

	return results, true, nil
}

// isFailureSummaryArtifactJob reports whether a job ran to a terminal state
// and so may have uploaded artifacts. Expired and never-ran jobs never reached
// an agent; running jobs usually upload when their command ends.
func isFailureSummaryArtifactJob(job buildkite.Job) bool {
	switch job.State {
	case "failed", "timed_out", "canceled":
		return true
	default:
		return false
	}
}

// failedTestStems returns the lower-cased file stems of a job's failed tests
// ("./spec/features/foo_spec.rb" -> "foo_spec"), the names test frameworks
// reuse for per-test artifacts such as "log/test/.../foo_spec_line_30.log".
// Line numbers are not matched: an artifact can be named after its example
// group's line rather than the failing example's.
func failedTestStems(tests []FailureSummaryFailedTest) []string {
	var stems []string
	for _, test := range tests {
		base := path.Base(strings.ToLower(test.FileName))
		stem := strings.TrimSuffix(base, path.Ext(base))
		if stem == "" || stem == "." || stem == "/" || slices.Contains(stems, stem) {
			continue
		}
		stems = append(stems, stem)
	}
	return stems
}

// failureArtifactRank orders a job's artifacts by how likely they are to
// explain its failure; lower ranks come first.
func failureArtifactRank(artifact buildkite.Artifact, stems []string) int {
	artifactPath := strings.ToLower(artifact.Path)
	isLog := strings.HasSuffix(artifactPath, ".log")
	for _, stem := range stems {
		if strings.Contains(artifactPath, stem) {
			if isLog {
				return 0 // the failed test's own log
			}
			return 1 // other per-test output, e.g. a database state dump
		}
	}
	switch {
	case strings.HasPrefix(artifact.MimeType, "image/") || strings.Contains(artifactPath, "screenshot"):
		return 2 // screenshots are named by time, not by test
	case isLog:
		return 3
	default:
		return 4
	}
}

// loadFailureArtifacts lists the first page of artifacts of each returned job
// that ran, one ListByJob call per job (the build-wide list cannot filter by
// job). Each job's page is ranked by failureArtifactRank, keeping upload
// order within a rank, and up to limit artifacts are then shared round-robin
// across the jobs and set on each job, which is index-aligned with
// sourceJobs and whose failed tests drive the ranking. A failed lookup
// becomes a warning so the other jobs' artifacts are kept; a 401 is returned
// as ErrUnauthorized.
func loadFailureArtifacts(ctx context.Context, client ArtifactsClient, args GetBuildFailureSummaryArgs, sourceJobs []buildkite.Job, jobs []FailureSummaryJob, limit int) ([]string, error) {
	type jobArtifacts struct {
		artifacts []buildkite.Artifact
		hasMore   bool
		err       error
	}
	fetched := make([]jobArtifacts, len(sourceJobs))
	semaphore := make(chan struct{}, failureSummaryConcurrency)
	var waitGroup sync.WaitGroup

	for i := range sourceJobs {
		if !isFailureSummaryArtifactJob(sourceJobs[i]) {
			continue
		}

		waitGroup.Add(1)
		go func(index int) {
			defer waitGroup.Done()
			semaphore <- struct{}{}
			defer func() { <-semaphore }()

			// Fetch a full page, not just limit, so ranking can lift a useful
			// artifact uploaded after the job's first few.
			artifacts, response, err := client.ListByJob(ctx, args.OrgSlug, args.PipelineSlug, args.BuildNumber, sourceJobs[index].ID, &buildkite.ArtifactListOptions{
				ListOptions: buildkite.ListOptions{Page: 1, PerPage: failureSummaryArtifactPageSize},
			})
			fetched[index] = jobArtifacts{
				artifacts: artifacts,
				hasMore:   response != nil && response.NextPage > 0,
				err:       err,
			}
		}(i)
	}
	waitGroup.Wait()

	var warnings []string
	for i, job := range fetched {
		if job.err == nil {
			continue
		}
		if isBuildkiteUnauthorized(job.err) {
			return nil, ErrUnauthorized
		}
		warnings = append(warnings, fmt.Sprintf("artifacts unavailable for job %s: %v", sourceJobs[i].ID, job.err))
		fetched[i].artifacts = nil
	}

	for i := range fetched {
		var stems []string
		if i < len(jobs) {
			stems = failedTestStems(jobs[i].FailedTests)
		}
		slices.SortStableFunc(fetched[i].artifacts, func(a, b buildkite.Artifact) int {
			return cmp.Compare(failureArtifactRank(a, stems), failureArtifactRank(b, stems))
		})
	}

	// Share limit round-robin so one job with many artifacts cannot crowd
	// out the others: each pass takes the next artifact of every job that
	// still has one.
	taken := make([]int, len(fetched))
	for total, progressed := 0, true; total < limit && progressed; {
		progressed = false
		for i := range fetched {
			if total < limit && taken[i] < len(fetched[i].artifacts) {
				taken[i]++
				total++
				progressed = true
			}
		}
	}

	for i, job := range fetched {
		if i < len(jobs) {
			if taken[i] > 0 {
				jobs[i].Artifacts = failureSummaryArtifacts(job.artifacts[:taken[i]])
			}
			jobs[i].ArtifactsTruncated = job.hasMore || taken[i] < len(job.artifacts)
		}
	}
	return warnings, nil
}

func readFailureLogTail(ctx context.Context, client BuildkiteLogsClient, args GetBuildFailureSummaryArgs, job buildkite.Job, tail int) ([]FailureSummaryLogEntry, int64, bool, bool, int, error) {
	reader, err := openJobLog(ctx, client, JobLogsBaseParams{
		OrgSlug:      args.OrgSlug,
		PipelineSlug: args.PipelineSlug,
		BuildNumber:  args.BuildNumber,
		JobID:        job.ID,
	})
	if err != nil {
		return nil, 0, false, false, 0, err
	}
	defer reader.Close()

	rowCount := reader.RowCount()
	startRow := max(rowCount-int64(tail), 0)
	entries := make([]FailureSummaryLogEntry, 0, min(int(rowCount-startRow), tail))
	contentTruncated := false
	for entry, readErr := range reader.Read(ctx, startRow) {
		if readErr != nil {
			return nil, rowCount, startRow > 0, contentTruncated, 0, fmt.Errorf("read log tail: %w", readErr)
		}
		terse := toTerseEntry(entry)
		var entryContentTruncated bool
		terse.C, entryContentTruncated = truncateUTF8Bytes(terse.C, failureSummaryEntryContentByteLimit)
		entries = append(entries, FailureSummaryLogEntry{TerseLogEntry: terse, ContentTruncated: entryContentTruncated})
		contentTruncated = contentTruncated || entryContentTruncated
	}

	entries, omitted, jobTruncated := boundFailureLogEntries(entries, failureSummaryLogJobContentByteLimit)
	return entries, rowCount, startRow > 0, contentTruncated || jobTruncated, omitted, nil
}

func boundFailureLogEntries(entries []FailureSummaryLogEntry, limit int) ([]FailureSummaryLogEntry, int, bool) {
	remaining := limit
	first := len(entries)
	contentTruncated := false
	for first > 0 {
		contentLength := len(entries[first-1].C)
		if contentLength > remaining {
			if remaining > 0 {
				entries[first-1].C, _ = truncateUTF8Bytes(entries[first-1].C, remaining)
				entries[first-1].ContentTruncated = true
				contentTruncated = true
				first--
			}
			break
		}
		remaining -= contentLength
		first--
	}

	if first == 0 {
		return entries, 0, contentTruncated
	}
	result := append([]FailureSummaryLogEntry(nil), entries[first:]...)
	return result, first, true
}

func loadFailureErrorRecords(ctx context.Context, client ProgramStatusClient, args GetBuildFailureSummaryArgs, jobs []FailureSummaryJob) (string, error) {
	var group sync.WaitGroup
	var outcomes [failureSummaryErrorTailLimit]error
	eligible := 0
	for i := range jobs {
		if jobs[i].State != "failed" && jobs[i].State != "timed_out" {
			continue
		}
		eligible++
		if eligible > len(outcomes) {
			continue
		}
		outcome := &outcomes[eligible-1]
		group.Go(func() {
			// Only the record is needed here, not the log text.
			body, _, err := client.GetJobErrorTail(ctx, args.OrgSlug, args.PipelineSlug, args.BuildNumber, jobs[i].ID, 1)
			if err != nil {
				*outcome = err
				return
			}
			var tail struct {
				Record *FailureSummaryErrorRecord `json:"record"`
			}
			if err := json.Unmarshal(body, &tail); err != nil {
				*outcome = err
				return
			}
			if tail.Record != nil {
				jobs[i].ErrorRecord = tail.Record
				jobs[i].ErrorTailAvailable = true
				jobs[i].Next = "Call get_job_error_tail with job_id and the same build fields for the failing step's log."
			}
		})
	}
	group.Wait()

	available := false
	for _, err := range outcomes[:min(eligible, len(outcomes))] {
		if isBuildkiteUnauthorized(err) {
			return "", ErrUnauthorized
		}
		available = available || err == nil
	}
	if available && eligible > len(outcomes) {
		return fmt.Sprintf("Checked for error records on only the first %d of %d returned failed or timed-out jobs.", len(outcomes), eligible), nil
	}
	return "", nil
}

func loadFailureLogs(ctx context.Context, client BuildkiteLogsClient, args GetBuildFailureSummaryArgs, sourceJobs []buildkite.Job, jobs []FailureSummaryJob, tail int) error {
	semaphore := make(chan struct{}, failureSummaryConcurrency)
	unauthorized := make(chan error, len(sourceJobs))
	var waitGroup sync.WaitGroup

	for i := range sourceJobs {
		if !shouldReadFailureLog(sourceJobs[i]) {
			continue
		}

		waitGroup.Add(1)
		go func(index int) {
			defer waitGroup.Done()
			semaphore <- struct{}{}
			defer func() { <-semaphore }()

			entries, totalRows, truncated, contentTruncated, omitted, err := readFailureLogTail(ctx, client, args, sourceJobs[index], tail)
			if err != nil {
				if isBuildkiteUnauthorized(err) {
					unauthorized <- ErrUnauthorized
					return
				}
				jobs[index].LogError = err.Error()
				return
			}
			jobs[index].LogTail = entries
			jobs[index].LogTotalRows = &totalRows
			jobs[index].LogTruncated = truncated
			jobs[index].LogContentTruncated = contentTruncated
			jobs[index].LogEntriesOmitted = omitted
		}(i)
	}

	waitGroup.Wait()
	select {
	case err := <-unauthorized:
		return err
	default:
		return nil
	}
}

// isFailureSummaryTestAnchorJob reports whether a job's Test Engine data is
// worth querying: only terminal failed and timed-out jobs ran tests whose
// failures can explain the build. Broken and waiting_failed jobs never ran,
// and canceled jobs were stopped by a person, not by their tests. Retried
// jobs never reach here — the job listing excludes them, which is what makes
// per-job test membership agree with the jobs view by construction.
func isFailureSummaryTestAnchorJob(job buildkite.Job) bool {
	return job.State == "failed" || job.State == "timed_out"
}

// testSuiteSlugFromURL extracts the suite slug from a test's API URL
// (".../suites/<slug>/tests/<id>"). The build tests API does not name the
// suite a test belongs to, and the slug is the drill-down handle an agent
// needs when failure detail is missing.
func testSuiteSlugFromURL(url string) string {
	_, after, found := strings.Cut(url, "/suites/")
	if !found {
		return ""
	}
	slug, _, _ := strings.Cut(after, "/")
	return slug
}

// failureSummaryTestsIngestionSettled reports whether the build's test data
// can still change: the build must be finished and every Test Engine run
// listed on the build must report state "finished". Any run lookup error
// counts as unsettled, so uncertainty always degrades toward claiming less.
// The run state is the API's own signal, not proof that ingestion is
// complete, so callers phrase a settled result as "no longer expected to
// change". A 401 propagates so the whole tool fails consistently.
func failureSummaryTestsIngestionSettled(ctx context.Context, client TestRunsClient, args GetBuildFailureSummaryArgs, build buildkite.Build) (bool, error) {
	if build.FinishedAt == nil || client == nil {
		return false, nil
	}

	runs := build.TestEngine.Runs
	finished := make([]bool, len(runs))
	runErrors := make([]error, len(runs))
	semaphore := make(chan struct{}, failureSummaryConcurrency)
	var waitGroup sync.WaitGroup
	for i := range runs {
		waitGroup.Add(1)
		go func(index int) {
			defer waitGroup.Done()
			semaphore <- struct{}{}
			defer func() { <-semaphore }()

			run, _, err := client.Get(ctx, args.OrgSlug, runs[index].Suite.Slug, runs[index].ID)
			if err != nil {
				runErrors[index] = err
				return
			}
			finished[index] = run.State == "finished"
		}(i)
	}
	waitGroup.Wait()

	settled := true
	for i := range runs {
		if runErrors[i] != nil {
			if isBuildkiteUnauthorized(runErrors[i]) {
				return false, ErrUnauthorized
			}
			settled = false
			continue
		}
		settled = settled && finished[i]
	}
	return settled, nil
}

// loadFailureJobTests fills the failed-test fields of each terminal failed or
// timed-out job. Membership comes from one build tests query per anchor job,
// scoped by the automatic build.job_id execution tag, the result:^failed
// operator, and the enabled test state: only enabled tests whose every
// execution within that job failed. Muted tests are excluded because Test
// Engine soft-fails them, so they cannot be a build-failure cause. Job-level
// retries never enter (retried jobs are not anchors) and in-job framework
// retries are excluded by ^failed, whose per-job scope is lag-safe because a
// job's attempts arrive in one upload, so a failure and its rescue ingest
// together. Failure detail (failure_reason, failure_expanded) is then joined
// from a bounded scan of each run's failed executions, newest execution per
// test. Non-auth errors degrade to a per-job "unavailable" status plus a
// warning so a token without the read_suites scope still gets the rest of the
// summary.
func loadFailureJobTests(ctx context.Context, deps ToolDependencies, args GetBuildFailureSummaryArgs, build buildkite.Build, sourceJobs []buildkite.Job, jobs []FailureSummaryJob, maxTests, maxRuns int, settled bool) ([]string, error) {
	// runsBySuite keeps every run the build lists per suite, in build order. A
	// suite normally has one run per build, but separate uploads with distinct
	// run keys give it several, and the tests list does not say which one holds
	// a test's execution.
	runsBySuite := make(map[string][]buildkite.TestEngineRun, len(build.TestEngine.Runs))
	for _, run := range build.TestEngine.Runs {
		runsBySuite[run.Suite.Slug] = append(runsBySuite[run.Suite.Slug], run)
	}
	firstRunID := func(suiteSlug string) string {
		if runs := runsBySuite[suiteSlug]; len(runs) > 0 {
			return runs[0].ID
		}
		return ""
	}

	type anchorJobTests struct {
		job       buildkite.Job
		result    *FailureSummaryJob
		tests     []buildkite.TestWithMetrics
		truncated bool
		err       error
	}
	anchors := make([]*anchorJobTests, 0, len(sourceJobs))
	for i := range min(len(sourceJobs), len(jobs)) {
		job := sourceJobs[i] //nolint:gosec // i is bounded by min(len(sourceJobs), len(jobs))
		if isFailureSummaryTestAnchorJob(job) {
			anchors = append(anchors, &anchorJobTests{job: job, result: &jobs[i]}) //nolint:gosec // i is bounded by min(len(sourceJobs), len(jobs))
		}
	}
	if len(anchors) == 0 {
		return nil, nil
	}

	semaphore := make(chan struct{}, failureSummaryConcurrency)
	var waitGroup sync.WaitGroup
	for _, anchor := range anchors {
		waitGroup.Add(1)
		go func(anchor *anchorJobTests) {
			defer waitGroup.Done()
			semaphore <- struct{}{}
			defer func() { <-semaphore }()

			// State "enabled" drops muted and skipped tests: a muted test still
			// runs and still records failed executions, but Test Engine treats
			// its failure as a soft fail that cannot fail the build, so it is
			// never a failure cause. The result tag alone would keep it.
			tests, response, err := deps.BuildTestsClient.List(ctx, args.OrgSlug, build.ID, &buildkite.BuildTestsListOptions{
				ListOptions: buildkite.ListOptions{Page: 1, PerPage: maxTests},
				State:       "enabled",
				Tags:        fmt.Sprintf("build.job_id:%s,result:^failed", anchor.job.ID),
			})
			if err != nil {
				anchor.err = err
				return
			}
			anchor.truncated = response != nil && response.NextPage > 0
			if len(tests) > maxTests {
				tests = tests[:maxTests]
				anchor.truncated = true
			}
			anchor.tests = tests
		}(anchor)
	}
	waitGroup.Wait()

	var warnings []string
	remaining := maxTests
	// Entries are keyed by test ID and then by the anchor job that returned
	// them: the same test can fail in two terminal jobs (a matrix, say) with
	// different reasons, and each job's entry must keep its own detail.
	targetsByTestID := map[string][]failureSummaryFailedTestTarget{}
	for _, anchor := range anchors {
		if anchor.err != nil {
			if isBuildkiteUnauthorized(anchor.err) {
				return nil, ErrUnauthorized
			}
			anchor.result.FailedTestsStatus = failedTestsStatusUnavailable
			anchor.result.FailedTestsHint = failedTestsHintUnavailable
			warnings = append(warnings, fmt.Sprintf("failed tests unavailable for job %s: %v", anchor.job.ID, anchor.err))
			continue
		}

		// Status is decided by what the API returned, before the build-wide
		// budget trims the list: a job whose failures were all pushed out by
		// earlier jobs is still "found", never "none_recorded".
		if len(anchor.tests) == 0 {
			anchor.result.FailedTestsTruncated = anchor.truncated
			if settled {
				anchor.result.FailedTestsStatus = failedTestsStatusNoneRecorded
				anchor.result.FailedTestsHint = failedTestsHintNoneRecorded
			} else {
				anchor.result.FailedTestsStatus = failedTestsStatusIngestionPending
				anchor.result.FailedTestsHint = failedTestsHintIngestionPending
			}
			continue
		}

		tests := anchor.tests
		if len(tests) > remaining {
			tests = tests[:remaining]
			anchor.truncated = true
		}
		remaining -= len(tests)
		anchor.result.FailedTestsTruncated = anchor.truncated
		anchor.result.FailedTestsStatus = failedTestsStatusFound
		switch {
		case len(tests) == 0:
			anchor.result.FailedTestsHint = fmt.Sprintf(failedTestsHintBudgetExhausted, anchor.job.ID)
			continue
		case !settled:
			anchor.result.FailedTestsHint = failedTestsHintIngestionPartial
		}
		anchor.result.FailedTests = make([]FailureSummaryFailedTest, len(tests))
		for j, test := range tests {
			suiteSlug := testSuiteSlugFromURL(test.URL)
			anchor.result.FailedTests[j] = FailureSummaryFailedTest{
				TestID:   test.ID,
				Name:     test.Name,
				Scope:    test.Scope,
				Location: test.Location,
				FileName: test.FileName,
				WebURL:   test.WebURL,
				Labels:   test.Labels,
				// The list is filtered to this job's executions, so these counts
				// are this job's attempts: failed 2 means the first run and its
				// retry both failed.
				ExecutionsCountByResult: test.ExecutionsCountByResult,
				TestSuiteSlug:           suiteSlug,
				RunID:                   firstRunID(suiteSlug),
			}
			targetsByTestID[test.ID] = append(targetsByTestID[test.ID], failureSummaryFailedTestTarget{jobID: anchor.job.ID, entry: &anchor.result.FailedTests[j]})
		}
	}

	if len(targetsByTestID) == 0 {
		return warnings, nil
	}
	if deps.TestExecutionsClient == nil {
		markFailureDetailNotRetrieved(targetsByTestID, nil, runsBySuite, nil)
		return warnings, nil
	}

	runs, candidateRuns, unranked := failureSummaryRunsToScan(build.TestEngine.Runs, runsBySuite, targetsByTestID, maxRuns)
	if candidateRuns > len(runs) {
		if unranked {
			warnings = append(warnings, fmt.Sprintf("test failure details cover only %d of %d Test Engine runs; some returned failed tests have no readable suite, so any unscanned run may hold their detail; raise max_test_runs to scan more", len(runs), candidateRuns))
		} else {
			warnings = append(warnings, fmt.Sprintf("test failure details cover only the %d most affected of %d Test Engine runs for suites holding returned failed tests; raise max_test_runs to scan more", len(runs), candidateRuns))
		}
	}

	executionsByRun := make([][]buildkite.FailedExecution, len(runs))
	runErrors := make([]error, len(runs))
	// runExhausted records that a run's first page held all of its failed
	// executions; a run with more pages was not fully checked, so it stays a
	// candidate for a not_retrieved entry's drill-down handle.
	runExhausted := make([]bool, len(runs))
	var joinGroup sync.WaitGroup
	for i := range runs {
		joinGroup.Add(1)
		go func(index int) {
			defer joinGroup.Done()
			semaphore <- struct{}{}
			defer func() { <-semaphore }()

			executions, response, executionsErr := deps.TestExecutionsClient.GetFailedExecutions(ctx, args.OrgSlug, runs[index].Suite.Slug, runs[index].ID, &buildkite.FailedExecutionsOptions{
				IncludeFailureExpanded: defaultTrue(args.IncludeFailureExpanded),
				Page:                   1,
				PerPage:                failureSummaryRunExecutionsPageSize,
			})
			if executionsErr != nil {
				runErrors[index] = executionsErr
				return
			}
			executionsByRun[index] = executions
			runExhausted[index] = response == nil || response.NextPage == 0
		}(i)
	}
	joinGroup.Wait()

	// Detail is joined per (test, job): an execution carries the automatic
	// build.job_id tag, and only the entry that job returned takes it. An
	// execution without the tag (an older collector) can still be joined when
	// the test was returned by exactly one job, since there is nothing to
	// confuse it with; when two jobs returned the test, an untagged execution
	// is left alone rather than guessed onto both.
	hasDetail := map[failureSummaryDetailKey]bool{}
	detailAt := map[failureSummaryDetailKey]*buildkite.Timestamp{}
	for i, run := range runs {
		if runErrors[i] != nil {
			if isBuildkiteUnauthorized(runErrors[i]) {
				return nil, ErrUnauthorized
			}
			warnings = append(warnings, fmt.Sprintf("test failure details unavailable for run %s: %v", run.ID, runErrors[i]))
			continue
		}
		for _, execution := range executionsByRun[i] {
			targets, ok := targetsByTestID[execution.TestID]
			if !ok {
				// A failure a retry rescued, an execution from a retried job,
				// or a test beyond the caps — not part of the returned set.
				continue
			}
			executionJobID := execution.Tags[failureSummaryJobIDTag]
			if executionJobID == "" {
				if !failureSummaryTargetsShareOneJob(targets) {
					continue
				}
				executionJobID = targets[0].jobID
			}
			key := failureSummaryDetailKey{testID: execution.TestID, jobID: executionJobID}
			if hasDetail[key] {
				newer := execution.CreatedAt != nil && (detailAt[key] == nil || execution.CreatedAt.After(detailAt[key].Time))
				if !newer {
					continue
				}
			}
			matched := false
			for _, target := range targets {
				if target.jobID != executionJobID {
					continue
				}
				matched = true
				target.entry.RunID = run.ID
				target.entry.TestSuiteSlug = run.Suite.Slug
				target.entry.FailureReason = stripTestANSI(execution.FailureReason)
				target.entry.FailureExpanded = stripFailureExpandedANSI(execution.FailureExpanded)
			}
			if matched {
				// An execution tagged with a job that returned no entry for this
				// test (a retried job, say) must not claim the detail slot.
				hasDetail[key] = true
				detailAt[key] = execution.CreatedAt
			}
		}
	}
	// Only a run whose failed executions were fetched in full counts as
	// scanned: a run whose lookup errored, or whose failed executions spill
	// past the first page, may still hold the execution, so it must stay a
	// candidate when the drill-down handle is decided.
	scanned := make(map[string]bool, len(runs))
	for i, run := range runs {
		if runErrors[i] == nil && runExhausted[i] {
			scanned[run.ID] = true
		}
	}
	markFailureDetailNotRetrieved(targetsByTestID, hasDetail, runsBySuite, scanned)

	return warnings, nil
}

// failureSummaryRunsToScan picks the Test Engine runs whose failed executions
// are worth fetching for the returned failed tests. Suites are ranked by how
// many distinct returned tests belong to them, most first. A test that failed
// in several jobs (a matrix, say) is returned once per job but counted once:
// distinct tests approximate distinct problems, and ranking by entries would
// hand the slots to matrix suites whose entries most likely repeat the same
// detail. Among suites with the same distinct count, the one with more
// returned entries wins, since one scan of its run fills them all; slug order
// breaks any remaining tie so the choice is stable. Every run the build lists
// for a ranked suite is taken in build order until maxRuns is reached. A suite can list more than
// one run in a build (separate uploads with different run keys), and the
// build tests list does not say which run holds a test's execution, so
// keeping only one run per suite could leave a test unretrieved while slots
// sit spare. A run of a suite holding none of the returned tests is never
// scanned, so a build with many suites and failures in one costs one call
// instead of maxRuns misses. Tests whose suite could not be read from their
// URL cannot be ranked, so when any exist and slots remain, the remaining
// runs fill the slots in build order as a fallback. The second result is the
// number of candidate runs: the runs belonging to suites that hold returned
// tests, or every run the build lists when an unranked test exists, since any
// run may hold its execution. The caller compares it with the runs returned
// to say how many candidates were left unscanned. The third result reports
// whether an unranked test exists, so the caller can word that warning.
func failureSummaryRunsToScan(runs []buildkite.TestEngineRun, runsBySuite map[string][]buildkite.TestEngineRun, targetsByTestID map[string][]failureSummaryFailedTestTarget, maxRuns int) ([]buildkite.TestEngineRun, int, bool) {
	testsBySuite := map[string]int{}
	entriesBySuite := map[string]int{}
	unranked := false
	for _, targets := range targetsByTestID {
		slug := ""
		if len(targets) > 0 {
			slug = targets[0].entry.TestSuiteSlug
		}
		if slug == "" || len(runsBySuite[slug]) == 0 {
			unranked = true
			continue
		}
		testsBySuite[slug]++
		entriesBySuite[slug] += len(targets)
	}

	ranked := make([]string, 0, len(testsBySuite))
	candidateRuns := 0
	for slug := range testsBySuite {
		ranked = append(ranked, slug)
		candidateRuns += len(runsBySuite[slug])
	}
	if unranked {
		// runsBySuite is built from runs, so the ranked suites' runs are a
		// subset of the build's runs and every listed run is a candidate.
		candidateRuns = len(runs)
	}
	slices.SortFunc(ranked, func(a, b string) int {
		if testsBySuite[a] != testsBySuite[b] {
			return testsBySuite[b] - testsBySuite[a]
		}
		if entriesBySuite[a] != entriesBySuite[b] {
			return entriesBySuite[b] - entriesBySuite[a]
		}
		return strings.Compare(a, b)
	})

	selected := make([]buildkite.TestEngineRun, 0, min(maxRuns, len(runs)))
	chosen := map[string]bool{}
	take := func(run buildkite.TestEngineRun) {
		if len(selected) < maxRuns && !chosen[run.ID] {
			selected = append(selected, run)
			chosen[run.ID] = true
		}
	}
	for _, slug := range ranked {
		for _, run := range runsBySuite[slug] {
			take(run)
		}
	}
	if unranked {
		for _, run := range runs {
			take(run)
		}
	}
	return selected, candidateRuns, unranked
}

// markFailureDetailNotRetrieved labels every returned failed test entry that
// no scanned execution matched for its job, and makes its run_id handle
// honest. Detail is tracked per (test, job), so one job's match never hides
// another job's missing detail for the same test. The entry was built with
// the suite's first listed run as a guess. When the suite lists one run, the
// guess stands: the execution may sit past the first page of that run's
// failed executions, or not be ingested yet, but the run is the right one to
// query. When the suite lists several runs, the guess is kept only if exactly
// one of them went unscanned, since that is the only run that could still
// hold the execution; otherwise run_id is cleared so an agent is not sent to
// a run the scan already covered. hasDetail and scanned may be nil when no
// scan ran at all.
func markFailureDetailNotRetrieved(targetsByTestID map[string][]failureSummaryFailedTestTarget, hasDetail map[failureSummaryDetailKey]bool, runsBySuite map[string][]buildkite.TestEngineRun, scanned map[string]bool) {
	for testID, targets := range targetsByTestID {
		for _, target := range targets {
			if hasDetail[failureSummaryDetailKey{testID: testID, jobID: target.jobID}] {
				continue
			}
			entry := target.entry
			entry.FailureDetailStatus = failureDetailStatusNotRetrieved
			listed := runsBySuite[entry.TestSuiteSlug]
			if len(listed) <= 1 {
				continue
			}
			unscanned := ""
			for _, run := range listed {
				if scanned[run.ID] {
					continue
				}
				if unscanned != "" {
					unscanned = ""
					break
				}
				unscanned = run.ID
			}
			entry.RunID = unscanned
		}
	}
}

// failureSummaryJobIDTag is the automatic execution tag naming the job that
// uploaded the execution; the same tag scopes the per-job membership query.
const failureSummaryJobIDTag = "build.job_id"

// failureSummaryFailedTestTarget is a returned failed-test entry together
// with the anchor job that returned it, so detail can be joined per job.
type failureSummaryFailedTestTarget struct {
	jobID string
	entry *FailureSummaryFailedTest
}

// failureSummaryDetailKey identifies one job's entry for one test, the unit
// at which failure detail is joined and its absence is reported.
type failureSummaryDetailKey struct{ testID, jobID string }

// failureSummaryTargetsShareOneJob reports whether every entry for a test
// came from the same anchor job, so an untagged execution can be joined
// without guessing.
func failureSummaryTargetsShareOneJob(targets []failureSummaryFailedTestTarget) bool {
	if len(targets) == 0 {
		return false
	}
	for _, target := range targets[1:] {
		if target.jobID != targets[0].jobID {
			return false
		}
	}
	return true
}

func limitFailureSummaryString(value string, fieldLimit int, entryRemaining, sectionRemaining *int) (string, bool) {
	limit := min(fieldLimit, *entryRemaining, *sectionRemaining)
	result, truncated := truncateUTF8Bytes(value, limit)
	used := len(result)
	*entryRemaining -= used
	*sectionRemaining -= used
	return result, truncated
}

func failureSummaryLogContentBytes(entries []FailureSummaryLogEntry) int {
	total := 0
	for _, entry := range entries {
		total += len(entry.C)
	}
	return total
}

func consumeFailureSummaryBytes(size int, entryRemaining, sectionRemaining *int) bool {
	if size > *entryRemaining || size > *sectionRemaining {
		return false
	}
	*entryRemaining -= size
	*sectionRemaining -= size
	return true
}

// testANSIRe matches complete string sequences (OSC, DCS, SOS, PM, APC), CSI
// sequences, and short escapes. A string sequence left open on its line matches
// only as a short escape, so the failure text after it is kept.
var testANSIRe = regexp.MustCompile(`\x1b\][^\x07\x1b\n]*(?:\x07|\x1b\\)` +
	`|\x1b[PX^_][^\x1b\n]*\x1b\\` +
	`|\x1b\[[0-?]*[ -/]*[@-~]?` +
	`|\x1b[ -/]*[0-~]?`)

func stripTestANSI(s string) string {
	return testANSIRe.ReplaceAllString(s, "")
}

// stripFailureExpandedANSI removes terminal colors before size limits apply.
// Sanitizing later removes only the escape byte, leaving text such as "[31m".
func stripFailureExpandedANSI(values []buildkite.FailureExpanded) []buildkite.FailureExpanded {
	stripLines := func(lines []string) []string {
		result := make([]string, len(lines))
		for i, line := range lines {
			result[i] = stripTestANSI(line)
		}
		return result
	}
	result := make([]buildkite.FailureExpanded, len(values))
	for i, value := range values {
		result[i] = buildkite.FailureExpanded{
			Backtrace: stripLines(value.Backtrace),
			Expanded:  stripLines(value.Expanded),
		}
	}
	return result
}

func limitFailureExpanded(values []buildkite.FailureExpanded, entryRemaining, sectionRemaining *int) ([]buildkite.FailureExpanded, bool) {
	result := make([]buildkite.FailureExpanded, 0, len(values))
	truncated := false
	if len(values) > 0 && !consumeFailureSummaryBytes(len(`"failure_expanded":[]`), entryRemaining, sectionRemaining) {
		return result, true
	}
	for _, value := range values {
		objectBytes := len(`{}`)
		if len(result) > 0 {
			objectBytes++ // comma between failure_expanded items
		}
		if !consumeFailureSummaryBytes(objectBytes, entryRemaining, sectionRemaining) {
			truncated = true
			break
		}

		bounded := buildkite.FailureExpanded{}
		// Bound the error message before the backtrace: the message says what
		// failed, and a long backtrace would otherwise use the whole budget.
		for _, expanded := range value.Expanded {
			structureBytes := len(`""`)
			if len(bounded.Expanded) == 0 {
				structureBytes += len(`"expanded":[]`)
			} else {
				structureBytes++ // comma between expanded items
			}
			if !consumeFailureSummaryBytes(structureBytes, entryRemaining, sectionRemaining) {
				truncated = true
				break
			}
			line, lineTruncated := limitFailureSummaryString(expanded, failureSummaryEntryContentByteLimit, entryRemaining, sectionRemaining)
			bounded.Expanded = append(bounded.Expanded, line)
			truncated = truncated || lineTruncated
		}
		if len(bounded.Expanded) < len(value.Expanded) {
			truncated = true
		}
		for _, backtrace := range value.Backtrace {
			structureBytes := len(`""`)
			if len(bounded.Backtrace) == 0 {
				structureBytes += len(`"backtrace":[]`)
				if len(bounded.Expanded) > 0 {
					structureBytes++ // comma between object fields
				}
			} else {
				structureBytes++ // comma between backtrace items
			}
			if !consumeFailureSummaryBytes(structureBytes, entryRemaining, sectionRemaining) {
				truncated = true
				break
			}
			line, lineTruncated := limitFailureSummaryString(backtrace, failureSummaryEntryContentByteLimit, entryRemaining, sectionRemaining)
			bounded.Backtrace = append(bounded.Backtrace, line)
			truncated = truncated || lineTruncated
		}
		if len(bounded.Backtrace) < len(value.Backtrace) {
			truncated = true
		}
		result = append(result, bounded)
		if *entryRemaining <= 0 || *sectionRemaining <= 0 {
			if len(result) < len(values) {
				truncated = true
			}
			break
		}
	}
	return result, truncated
}

func limitFailureTest(test *FailureSummaryFailedTest, limit int, sectionRemaining *int) bool {
	entryRemaining := limit
	truncated := test.ContentTruncated
	fields := []*string{
		&test.FailureReason,
		&test.Name,
		&test.Scope,
		&test.Location,
	}
	for _, field := range fields {
		var fieldTruncated bool
		*field, fieldTruncated = limitFailureSummaryString(*field, failureSummaryEntryContentByteLimit, &entryRemaining, sectionRemaining)
		truncated = truncated || fieldTruncated
	}

	var expandedTruncated bool
	test.FailureExpanded, expandedTruncated = limitFailureExpanded(test.FailureExpanded, &entryRemaining, sectionRemaining)
	truncated = truncated || expandedTruncated
	test.ContentTruncated = truncated
	return truncated
}

func applyFailureSummaryContentLimits(result *BuildFailureSummary) {
	result.ContentLimitBytes = failureSummaryContentByteLimit

	logRemaining := failureSummaryLogContentByteLimit
	logItemsRemaining := 0
	for _, job := range result.Jobs {
		if len(job.LogTail) > 0 || job.LogError != "" {
			logItemsRemaining++
		}
	}
	for i := range result.Jobs {
		job := &result.Jobs[i]
		if len(job.LogTail) == 0 && job.LogError == "" {
			continue
		}
		itemLimit := min(failureSummaryLogJobContentByteLimit, logRemaining/logItemsRemaining)
		itemRemaining := itemLimit
		if job.LogError != "" {
			var truncated bool
			job.LogError, truncated = limitFailureSummaryString(job.LogError, failureSummaryEntryContentByteLimit, &itemRemaining, &logRemaining)
			job.LogContentTruncated = job.LogContentTruncated || truncated
		}
		entries, omitted, truncated := boundFailureLogEntries(job.LogTail, min(itemRemaining, logRemaining))
		used := failureSummaryLogContentBytes(entries)
		itemRemaining -= used
		logRemaining -= used
		job.LogTail = entries
		job.LogEntriesOmitted += omitted
		job.LogTruncated = job.LogTruncated || omitted > 0
		job.LogContentTruncated = job.LogContentTruncated || truncated
		result.ContentTruncated = result.ContentTruncated || job.LogContentTruncated
		logItemsRemaining--
	}

	annotationRemaining := failureSummaryAnnotationContentLimit
	for i := range result.Warnings {
		entryRemaining := failureSummaryEntryContentByteLimit
		var truncated bool
		result.Warnings[i], truncated = limitFailureSummaryString(result.Warnings[i], failureSummaryEntryContentByteLimit, &entryRemaining, &annotationRemaining)
		result.ContentTruncated = result.ContentTruncated || truncated
	}
	for i := range result.Annotations {
		annotation := &result.Annotations[i]
		entryRemaining := failureSummaryEntryContentByteLimit
		var truncated bool
		annotation.Body, truncated = limitFailureSummaryString(annotation.Body, failureSummaryEntryContentByteLimit, &entryRemaining, &annotationRemaining)
		annotation.BodyTruncated = annotation.BodyTruncated || truncated
		result.ContentTruncated = result.ContentTruncated || annotation.BodyTruncated
	}

	testRemaining := failureSummaryTestContentByteLimit
	testItemsRemaining := 0
	for _, job := range result.Jobs {
		testItemsRemaining += len(job.FailedTests)
	}
	for i := range result.Jobs {
		for j := range result.Jobs[i].FailedTests {
			itemLimit := min(failureSummaryTestByteLimit, testRemaining/testItemsRemaining)
			truncated := limitFailureTest(&result.Jobs[i].FailedTests[j], itemLimit, &testRemaining)
			result.ContentTruncated = result.ContentTruncated || truncated
			testItemsRemaining--
		}
	}
}

func failureSummaryWithLogEntryLimit(result *BuildFailureSummary, perJobLimit int) BuildFailureSummary {
	limited := *result
	limited.Jobs = append([]FailureSummaryJob(nil), result.Jobs...)
	for i := range limited.Jobs {
		entries := result.Jobs[i].LogTail
		if len(entries) <= perJobLimit {
			continue
		}

		omitted := len(entries) - perJobLimit
		limited.Jobs[i].LogTail = entries[omitted:]
		limited.Jobs[i].LogEntriesOmitted += omitted
		limited.Jobs[i].LogTruncated = true
		limited.Jobs[i].LogContentTruncated = true
		limited.ContentTruncated = true
	}
	return limited
}

func marshalFailureSummaryWithContentBytes(result *BuildFailureSummary) ([]byte, error) {
	result.ContentBytes = 0
	for {
		payload, err := marshalSanitizedJSON(result)
		if err != nil {
			return nil, err
		}
		if result.ContentBytes == len(payload) {
			return payload, nil
		}
		result.ContentBytes = len(payload)
	}
}

// failureSummaryWithFailedTestLimit returns a copy of the summary where every
// job keeps at most its first perJobLimit failed tests.
func failureSummaryWithFailedTestLimit(result *BuildFailureSummary, perJobLimit int) BuildFailureSummary {
	limited := *result
	limited.Jobs = append([]FailureSummaryJob(nil), result.Jobs...)
	for i := range limited.Jobs {
		tests := result.Jobs[i].FailedTests
		if len(tests) <= perJobLimit {
			continue
		}

		limited.Jobs[i].FailedTests = append([]FailureSummaryFailedTest(nil), tests[:perJobLimit]...)
		limited.Jobs[i].FailedTestsTruncated = true
		limited.ContentTruncated = true
	}
	return limited
}

// failureSummaryWithAnnotationLimit returns a copy of the summary keeping at
// most the first maxAnnotations annotations (the API returns them in priority
// order).
func failureSummaryWithAnnotationLimit(result *BuildFailureSummary, maxAnnotations int) BuildFailureSummary {
	limited := *result
	if len(result.Annotations) <= maxAnnotations {
		return limited
	}

	limited.Annotations = append([]FailureSummaryAnnotation(nil), result.Annotations[:maxAnnotations]...)
	limited.AnnotationsTruncated = true
	limited.ContentTruncated = true
	return limited
}

// failureSummaryWithArtifactLimit returns a copy of the summary where every
// job keeps at most its first (highest-ranked) perJobLimit artifacts.
func failureSummaryWithArtifactLimit(result *BuildFailureSummary, perJobLimit int) BuildFailureSummary {
	limited := *result
	limited.Jobs = append([]FailureSummaryJob(nil), result.Jobs...)
	for i := range limited.Jobs {
		artifacts := result.Jobs[i].Artifacts
		if len(artifacts) <= perJobLimit {
			continue
		}

		limited.Jobs[i].Artifacts = append([]FailureSummaryArtifact(nil), artifacts[:perJobLimit]...)
		limited.Jobs[i].ArtifactsTruncated = true
		limited.ContentTruncated = true
	}
	return limited
}

// failureSummaryPayloadBytes measures a candidate by its full serialized
// size — the budget the per-job log trim targets.
func failureSummaryPayloadBytes(result *BuildFailureSummary, _ int) (int, error) {
	payload, err := marshalFailureSummaryWithContentBytes(result)
	if err != nil {
		return 0, err
	}
	return len(payload), nil
}

// failureSummaryStructureBytes measures a candidate by its strings-emptied
// floor — the smallest size the generic limiter can reach without dropping
// array items. Item-bearing collections only need reducing while this floor
// exceeds the limit; string overage is the generic limiter's job, and
// dropping items for it would discard diagnostics the limiter could keep.
func failureSummaryStructureBytes(result *BuildFailureSummary, limit int) (int, error) {
	payload, err := marshalFailureSummaryWithContentBytes(result)
	if err != nil {
		return 0, err
	}
	return payloadStructureBytes(payload, limit)
}

// shrinkFailureSummaryToFit binary-searches the largest per-collection entry
// count whose measured size fits limit and replaces *result with that
// candidate (or the zero-entry candidate when nothing fits, so later
// reduction passes start from the smallest form). Entry counts map
// monotonically to size but not arithmetically — JSON escaping, conditional
// truncation metadata, and the self-referential content_bytes field all
// shift it — so each candidate is marshaled and measured.
func shrinkFailureSummaryToFit(result *BuildFailureSummary, limit, maxEntries int, withLimit func(*BuildFailureSummary, int) BuildFailureSummary, measure func(*BuildFailureSummary, int) (int, error)) error {
	if maxEntries == 0 {
		return nil
	}

	best := withLimit(result, 0)
	low, high := 0, maxEntries
	for low <= high {
		mid := low + (high-low)/2
		candidate := withLimit(result, mid)
		size, err := measure(&candidate, limit)
		if err != nil {
			return err
		}
		if size <= limit {
			best = candidate
			low = mid + 1
		} else {
			high = mid - 1
		}
	}

	*result = best
	return nil
}

// limitFailureSummaryCollections reduces the summary's semantic collections
// so the generic payload limiter that runs afterwards can fit the limit by
// shortening strings alone — it never drops array items. Per-job log tails
// are trimmed against the full serialized size (newest lines kept, the
// long-standing behavior). Artifacts, failed tests and annotations are only
// reduced while the strings-emptied structure floor exceeds the limit — the
// exact condition under which the generic limiter would fail — so a payload
// oversized by string content alone keeps its default collection membership.
func limitFailureSummaryCollections(result *BuildFailureSummary, limit int) error {
	size, err := failureSummaryPayloadBytes(result, limit)
	if err != nil {
		return err
	}
	if size <= limit {
		return nil
	}

	logEntries := 0
	for _, job := range result.Jobs {
		logEntries = max(logEntries, len(job.LogTail))
	}
	if err := shrinkFailureSummaryToFit(result, limit, logEntries, failureSummaryWithLogEntryLimit, failureSummaryPayloadBytes); err != nil {
		return err
	}

	structureReductions := []struct {
		maxEntries func(*BuildFailureSummary) int
		withLimit  func(*BuildFailureSummary, int) BuildFailureSummary
	}{
		// Artifacts go first: they are pointers to more data, not diagnoses.
		{
			maxEntries: func(r *BuildFailureSummary) int {
				entries := 0
				for _, job := range r.Jobs {
					entries = max(entries, len(job.Artifacts))
				}
				return entries
			},
			withLimit: failureSummaryWithArtifactLimit,
		},
		{
			maxEntries: func(r *BuildFailureSummary) int {
				entries := 0
				for _, job := range r.Jobs {
					entries = max(entries, len(job.FailedTests))
				}
				return entries
			},
			withLimit: failureSummaryWithFailedTestLimit,
		},
		{
			maxEntries: func(r *BuildFailureSummary) int { return len(r.Annotations) },
			withLimit:  failureSummaryWithAnnotationLimit,
		},
	}

	for _, reduction := range structureReductions {
		floor, err := failureSummaryStructureBytes(result, limit)
		if err != nil {
			return err
		}
		if floor <= limit {
			return nil
		}
		if err := shrinkFailureSummaryToFit(result, limit, reduction.maxEntries(result), reduction.withLimit, failureSummaryStructureBytes); err != nil {
			return err
		}
	}
	return nil
}

func failureSummaryCanReadArtifacts(response *buildkite.Response) bool {
	if response == nil || response.Response == nil {
		return true
	}
	granted := response.Header.Values("X-OAuth-Scopes")
	for _, value := range granted {
		for scope := range strings.SplitSeq(value, ",") {
			if strings.TrimSpace(scope) == "read_artifacts" {
				return true
			}
		}
	}
	// Without a scope header, keep the per-job best-effort behavior.
	return len(granted) == 0
}

func GetBuildFailureSummary() (mcp.Tool, mcp.ToolHandlerFor[GetBuildFailureSummaryArgs, any], []string) {
	// Remote MCP uses required scopes to register tools. Keep read_artifacts
	// optional so existing investigations grants can still use the summary.
	requiredScopes := []string{"read_builds", "read_build_logs", "read_suites"}

	return mcp.Tool{
		Name: "get_build_failure_summary",
		Meta: mcp.Meta{"ui": map[string]any{"resourceUri": FailureSummaryAppURI}},
		Description: "Diagnose a whole-build failure in one call. " +
			"Returns build.state, build.job_state_counts (every job's state tally; when present, confirms whether returned jobs are the only problems without list_jobs), terminal problem jobs, canceled jobs, promised failures from running jobs, soft-failed jobs (soft_failed true: the step's soft_fail allowed that exit status, so they did not block the build; soft_failed is authoritative, no pipeline configuration read needed; listed after blocking failures and canceled jobs — not proof the problem is harmless, but do not dig into their logs, retry, or fix them unless the user asks or evidence links them to the reported failure), and, unless include_never_ran_jobs is false, jobs that never ran in the remaining max_jobs slots (waiting_failed/blocked_failed/unblocked_failed: failed dependency; broken: excluded by pipeline configuration — no logs, never the cause), and size-bounded logs, annotations, and failed Test Engine tests. Each terminal failed or timed-out job carries failed_tests (only enabled tests whose every execution within that job failed, with failure_reason and failure_expanded (expected vs actual, backtrace) from that job's newest failed execution) and failed_tests_status ('found', 'none_recorded', 'ingestion_pending', or 'unavailable'). Empty or absent failed_tests does NOT mean tests passed: follow failed_tests_hint and use log_tail as the authoritative fallback. Call get_failed_executions (test_suite_slug, run_id; page past 100 if needed) only for tests missing that detail: failure_detail_status 'not_retrieved', content_truncated, or include_failure_expanded false. When run_id is absent, the suite has several runs for this build or none: list them with get_build_test_engine_runs and query each. Tests include Test Engine labels such as 'flaky' and executions_count_by_result within that job (failed: 2 means the first run and retry both failed, so logs can report more failures than failed_tests lists); no extra test calls are needed for these fields. If a failed test is labeled 'flaky', do not stop at the label: trace the actual error (failure_reason, failure_expanded, or the job log) and propose a permanent fix. Never conclude a failure is flaky from a PR or commit title alone. Retry the job with retry_job only when the user explicitly permits it. When artifact listings are enabled and accessible, returned failed, timed-out, and canceled jobs include uploaded artifacts (max_artifacts shared across jobs; ranked: failed-test files, screenshots, then logs; artifacts_truncated when more exist). Uploaded test logs and screenshots often hold the server-side error a job log lacks. Unrendered annotation content is in body (Markdown or HTML; safety filtering applies); artifact:// references name artifacts of this build, fetchable with list_artifacts_for_build and get_artifact.",
		Annotations: &mcp.ToolAnnotations{
			Title:        "Get Build Failure Summary",
			ReadOnlyHint: true,
		},
	}, func(ctx context.Context, request *mcp.CallToolRequest, args GetBuildFailureSummaryArgs) (*mcp.CallToolResult, any, error) {
		ctx, span := trace.Start(ctx, "buildkite.GetBuildFailureSummary")
		defer span.End()

		deps := DepsFromContext(ctx)
		logTail := boundedValue(args.LogTail, defaultFailureSummaryLogTail, maxFailureSummaryLogTail)
		maxJobs := boundedFailureSummaryJobs(args.MaxJobs, deps.FailureSummary.MaxJobs)
		maxAnnotations := boundedValue(args.MaxAnnotations, defaultFailureSummaryAnnotations, maxFailureSummaryAnnotations)
		maxTestRuns := boundedValue(args.MaxTestRuns, defaultFailureSummaryTestRuns, maxFailureSummaryTestRuns)
		maxFailedTests := boundedValue(args.MaxFailedTests, defaultFailureSummaryFailedTests, maxFailureSummaryFailedTests)
		maxArtifacts := boundedValue(args.MaxArtifacts, defaultFailureSummaryArtifacts, maxFailureSummaryArtifacts)
		contentLimit := boundedValue(args.ContentLimitBytes, failureSummaryContentByteLimit, failureSummaryContentByteLimit)

		span.SetAttributes(
			attribute.String("org_slug", args.OrgSlug),
			attribute.String("pipeline_slug", args.PipelineSlug),
			attribute.String("build_number", args.BuildNumber),
			attribute.Int("log_tail", logTail),
			attribute.Int("max_jobs", maxJobs),
			attribute.Int("max_test_runs", maxTestRuns),
			attribute.Int("max_failed_tests", maxFailedTests),
			attribute.Int("max_artifacts", maxArtifacts),
			attribute.Int("content_limit_bytes", contentLimit),
			attribute.Bool("include_logs", defaultTrue(args.IncludeLogs)),
			attribute.Bool("include_annotations", defaultTrue(args.IncludeAnnotations)),
			attribute.Bool("include_failed_tests", defaultTrue(args.IncludeFailedTests)),
			attribute.Bool("include_failure_expanded", defaultTrue(args.IncludeFailureExpanded)),
			attribute.Bool("include_artifacts", defaultTrue(args.IncludeArtifacts)),
			attribute.Bool("include_never_ran_jobs", defaultTrue(args.IncludeNeverRanJobs)),
		)

		build, buildResponse, err := deps.BuildsClient.Get(ctx, args.OrgSlug, args.PipelineSlug, args.BuildNumber, &buildkite.BuildGetOptions{
			BuildsListOptions: buildkite.BuildsListOptions{
				ExcludeJobs:     true,
				ExcludePipeline: true,
			},
			IncludeTestEngine: true,
		})
		if err != nil {
			return handleBuildkiteError(err)
		}

		result := BuildFailureSummary{Build: failureSummaryBuild(build), JobLimit: maxJobs}

		includeRetriedJobs := false
		// The API's failed filter includes running jobs with a hard promised
		// failure. Querying running separately can include promises covered by
		// soft-fail or retry rules that do not put the build into failing.
		primaryStates := []string{"failed", "timed_out", "expired"}
		primaryOptions := &buildkite.JobsListOptions{
			State:              primaryStates,
			IncludeRetriedJobs: &includeRetriedJobs,
			PerPage:            maxJobs + 1,
		}

		// Soft-failed jobs share the failed state but their exit status was
		// allowed by soft_fail, so they did not block the build. They are held
		// back, and later pages are scanned, so they cannot displace blocking
		// failures from the job limit; they are added after canceled jobs.
		sourceJobs := make([]buildkite.Job, 0, maxJobs)
		var softFailedJobs []buildkite.Job
		jobsTruncated := false
		for page := 1; ; page++ {
			primaryJobsList, _, err := deps.JobsClient.ListByBuild(ctx, args.OrgSlug, args.PipelineSlug, args.BuildNumber, primaryOptions)
			if err != nil {
				return handleBuildkiteError(err)
			}
			for _, job := range primaryJobsList.Items {
				switch {
				case !isPrimaryFailureSummaryJob(job):
				case job.SoftFailed:
					softFailedJobs = append(softFailedJobs, job)
				case len(sourceJobs) < maxJobs:
					sourceJobs = append(sourceJobs, job)
				default:
					jobsTruncated = true
				}
			}
			if primaryJobsList.Links.Next == "" {
				break
			}
			// Only held-back soft failures justify scanning further pages.
			if len(softFailedJobs) == 0 || len(sourceJobs) >= maxJobs || page >= failureSummaryPrimaryJobPages {
				jobsTruncated = true
				break
			}
			primaryOptions, err = primaryJobsList.Links.Next.ToOptions()
			if err != nil {
				return utils.NewToolResultError(fmt.Sprintf("failed to read next page of failed jobs: %v", err)), nil, nil
			}
			primaryOptions.State = primaryStates
			primaryOptions.IncludeRetriedJobs = &includeRetriedJobs
			primaryOptions.PerPage = maxJobs + 1
		}

		// Non-primary jobs fill whatever budget the primaries left, in priority
		// order. Canceled jobs ran and may have logs. Soft-failed jobs follow:
		// they ran and failed but were allowed through. The *_failed states exist
		// only because a dependency failed, so they are evidence of the failure.
		// Broken jobs were excluded by pipeline configuration when the build was
		// created; they are routine in passing builds and go last. Neither of the
		// never-ran tiers is fetched when include_never_ran_jobs is false, so
		// jobs_truncated only ever describes tiers that were actually fetched;
		// job_state_counts still tallies the states that were skipped.
		appendJobsInStates := func(states []string, keep func(buildkite.Job) bool) error {
			remainingJobs := maxJobs - len(sourceJobs)
			if remainingJobs <= 0 && jobsTruncated {
				return nil
			}
			list, _, listErr := deps.JobsClient.ListByBuild(ctx, args.OrgSlug, args.PipelineSlug, args.BuildNumber, &buildkite.JobsListOptions{
				State:              states,
				IncludeRetriedJobs: &includeRetriedJobs,
				PerPage:            remainingJobs + 1,
			})
			if listErr != nil {
				return listErr
			}
			jobsTruncated = jobsTruncated || list.Links.Next != ""
			for _, job := range list.Items {
				if !keep(job) {
					continue
				}
				if len(sourceJobs) < maxJobs {
					sourceJobs = append(sourceJobs, job)
				} else {
					jobsTruncated = true
				}
			}
			return nil
		}
		if listErr := appendJobsInStates([]string{"canceled"}, isCanceledFailureSummaryJob); listErr != nil {
			return handleBuildkiteError(listErr)
		}
		for _, job := range softFailedJobs {
			if len(sourceJobs) < maxJobs {
				sourceJobs = append(sourceJobs, job)
			} else {
				jobsTruncated = true
			}
		}
		if defaultTrue(args.IncludeNeverRanJobs) {
			if listErr := appendJobsInStates([]string{"waiting_failed", "blocked_failed", "unblocked_failed"}, isDependencyFailedFailureSummaryJob); listErr != nil {
				return handleBuildkiteError(listErr)
			}
			if listErr := appendJobsInStates([]string{"broken"}, isBrokenFailureSummaryJob); listErr != nil {
				return handleBuildkiteError(listErr)
			}
		}
		result.Jobs = make([]FailureSummaryJob, len(sourceJobs))
		for i, job := range sourceJobs {
			result.Jobs[i] = failureSummaryJob(job)
		}
		result.JobsTruncated = jobsTruncated

		if deps.FailureSummary.IncludeErrorRecords && deps.ProgramStatusClient != nil {
			warning, err := loadFailureErrorRecords(ctx, deps.ProgramStatusClient, args, result.Jobs)
			if err != nil {
				return nil, nil, err
			}
			if warning != "" {
				result.Warnings = append(result.Warnings, warning)
			}
		}

		if defaultTrue(args.IncludeLogs) && deps.BuildkiteLogsClient != nil {
			if err := loadFailureLogs(ctx, deps.BuildkiteLogsClient, args, sourceJobs, result.Jobs, logTail); err != nil {
				return nil, nil, err
			}
		}

		if defaultTrue(args.IncludeAnnotations) && deps.AnnotationsClient != nil {
			result.Annotations, result.AnnotationsTruncated, err = loadFailureAnnotations(ctx, deps.AnnotationsClient, args, maxAnnotations)
			if err != nil {
				if isBuildkiteUnauthorized(err) {
					return nil, nil, ErrUnauthorized
				}
				result.Warnings = append(result.Warnings, fmt.Sprintf("annotations unavailable after partial scan: %v", err))
			}
		}

		if defaultTrue(args.IncludeFailedTests) && deps.BuildTestsClient != nil {
			if build.TestEngine == nil || len(build.TestEngine.Runs) == 0 {
				result.TestEngine = testEngineStatusNoData
			} else {
				result.TestEngine = testEngineStatusActive
				settled, settledErr := failureSummaryTestsIngestionSettled(ctx, deps.TestRunsClient, args, build)
				if settledErr != nil {
					return nil, nil, settledErr
				}
				testWarnings, testsErr := loadFailureJobTests(ctx, deps, args, build, sourceJobs, result.Jobs, maxFailedTests, maxTestRuns, settled)
				if testsErr != nil {
					return nil, nil, testsErr
				}
				result.Warnings = append(result.Warnings, testWarnings...)
			}
		}

		if defaultTrue(args.IncludeArtifacts) && deps.ArtifactsClient != nil && failureSummaryCanReadArtifacts(buildResponse) {
			artifactWarnings, artifactsErr := loadFailureArtifacts(ctx, deps.ArtifactsClient, args, sourceJobs, result.Jobs, maxArtifacts)
			if artifactsErr != nil {
				return nil, nil, artifactsErr
			}
			result.Warnings = append(result.Warnings, artifactWarnings...)
		}

		applyFailureSummaryContentLimits(&result)
		if err := limitFailureSummaryCollections(&result, contentLimit); err != nil {
			return utils.NewToolResultError(fmt.Sprintf("failed to limit failure summary logs: %v", err)), nil, nil
		}

		failedTestCount, artifactCount := 0, 0
		for _, job := range result.Jobs {
			failedTestCount += len(job.FailedTests)
			artifactCount += len(job.Artifacts)
		}
		span.SetAttributes(
			attribute.Int("failure_job_count", len(result.Jobs)),
			attribute.Int("annotation_count", len(result.Annotations)),
			attribute.Int("failed_test_count", failedTestCount),
			attribute.Int("artifact_count", artifactCount),
		)

		response, output, err := mcpTextResultWithByteLimit(span, &result, contentLimit)
		if err == nil && !response.IsError {
			response.Meta = mcp.Meta{"ui_capabilities": deps.FailureSummary.UICapabilities}
		}
		return response, output, err
	}, requiredScopes
}
