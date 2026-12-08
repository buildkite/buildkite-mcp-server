package buildkite

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"regexp"
	"strings"
	"time"

	"github.com/buildkite/buildkite-mcp-server/pkg/joblogs"
	"github.com/buildkite/buildkite-mcp-server/pkg/sanitize"
	"github.com/buildkite/buildkite-mcp-server/pkg/trace"
	"github.com/buildkite/buildkite-mcp-server/pkg/utils"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/attribute"
	oteltrace "go.opentelemetry.io/otel/trace"
)

// BuildkiteLogsClient opens a job's log, downloading and caching it when needed.
type BuildkiteLogsClient interface {
	OpenJobLog(ctx context.Context, org, pipeline, build, job string, ttl time.Duration, forceRefresh bool) (JobLog, error)
}

// JobLog reads one job's log. Callers must Close it.
type JobLog interface {
	RowCount() (int64, error)
	// Read yields entries in file order, starting at the zero-based startRow.
	Read(ctx context.Context, startRow int64) iter.Seq2[LogEntry, error]
	Search(ctx context.Context, opts LogSearchOptions) iter.Seq2[LogMatch, error]
	Close() error
}

// LogEntry is one log line with ANSI codes and surrounding whitespace removed.
type LogEntry = joblogs.Entry

// LogMatch is a search match with its context lines, in file order.
type LogMatch = joblogs.Match

// LogSearchOptions configures a regex search over a job log.
type LogSearchOptions struct {
	Pattern       string
	CaseSensitive bool
	InvertMatch   bool
	Reverse       bool
	Context       int // overrides BeforeContext and AfterContext when nonzero
	BeforeContext int
	AfterContext  int
	SeekStart     int64
}

// Common parameter structures for log tools
type JobLogsBaseParams struct {
	ToolInput
	OrgSlug      string `json:"org_slug"`
	PipelineSlug string `json:"pipeline_slug"`
	BuildNumber  string `json:"build_number" jsonschema:"Sequential build number, not the build UUID"`
	JobID        string `json:"job_id" jsonschema:"Buildkite job UUID"`
	CacheTTL     string `json:"cache_ttl,omitempty" jsonschema:"Go duration; defaults to 30s"`
	ForceRefresh bool   `json:"force_refresh,omitempty" jsonschema:"Bypass cached log data"`
}

type SearchLogsParams struct {
	JobLogsBaseParams
	Pattern       string `json:"pattern" jsonschema:"Go regular expression"`
	Context       int    `json:"context,omitempty" jsonschema:"Lines before and after each match; overrides before_context and after_context when nonzero"`
	BeforeContext int    `json:"before_context,omitempty" jsonschema:"Earlier lines in the log before each match, even with reverse; ignored when context is nonzero"`
	AfterContext  int    `json:"after_context,omitempty" jsonschema:"Later lines in the log after each match, even with reverse; ignored when context is nonzero"`
	CaseSensitive bool   `json:"case_sensitive,omitempty"`
	InvertMatch   bool   `json:"invert_match,omitempty"`
	Reverse       bool   `json:"reverse,omitempty" jsonschema:"Return matches from the end of the log first"`
	SeekStart     int    `json:"seek_start,omitempty" jsonschema:"Zero-based starting row; 0 uses the default (log end when reverse)"`
	Limit         int    `json:"limit,omitempty" jsonschema:"Maximum matches to return; 0 returns all"`
}

type TailLogsParams struct {
	JobLogsBaseParams
	Tail int `json:"tail,omitempty" jsonschema:"Final log entries to return; defaults to 10"`
}

type ReadLogsParams struct {
	JobLogsBaseParams
	Seek  int `json:"seek,omitempty" jsonschema:"Zero-based row at which to begin reading"`
	Limit int `json:"limit,omitempty" jsonschema:"Maximum entries to return; 0 reads all remaining entries"`
}

// TerseLogEntry, TerseSearchResult, and LogResponse declare their fields in
// JSON key order: the generic sanitizer re-encodes results with sorted keys,
// and mcpLogResult encodes these types directly to the same bytes.
type TerseLogEntry struct {
	C  string `json:"c"`
	RN int64  `json:"rn"`
	TS int64  `json:"ts,omitempty"`
}

func (e *TerseLogEntry) sanitize() {
	e.C = sanitize.SanitizeJSONString(e.C)
}

// TerseSearchResult is a LogMatch in the {ts,c,rn} format documented for
// tail_logs and read_logs.
type TerseSearchResult struct {
	AfterContext  []TerseLogEntry `json:"after_context,omitempty"`
	BeforeContext []TerseLogEntry `json:"before_context,omitempty"`
	Match         TerseLogEntry   `json:"match"`
}

func (r *TerseSearchResult) sanitize() {
	for i := range r.AfterContext {
		r.AfterContext[i].sanitize()
	}
	for i := range r.BeforeContext {
		r.BeforeContext[i].sanitize()
	}
	r.Match.sanitize()
}

type LogResponse struct {
	Entries     any   `json:"entries,omitempty"`
	MatchCount  int   `json:"match_count,omitempty"`
	QueryTimeMS int64 `json:"query_time_ms"`
	Results     any   `json:"results,omitempty"`
	TotalRows   int64 `json:"total_rows,omitempty"`
}

// logItemsPlaceholder stands in for a LogResponse's entries or results until
// mcpLogResult writes the items in its place.
var logItemsPlaceholder = json.RawMessage("[]")

// mcpLogResult returns the text mcpTextResult would return for response with
// items in place of logItemsPlaceholder. It sanitizes and encodes one item at
// a time instead of decoding and re-encoding the whole response, which for
// large logs costs many times the response size in memory. It clears each
// item once written so the collector can reclaim it as the response grows.
func mcpLogResult[T any](span oteltrace.Span, response *LogResponse, items []T, sanitizeItem func(*T)) (*mcp.CallToolResult, any, error) {
	envelope, err := marshalMultilineJSON(response)
	if err != nil {
		return utils.NewToolResultError(fmt.Sprintf("failed to marshal result: %v", err)), nil, nil
	}
	// The envelope holds only keys and numbers, so its one "[]" is the placeholder.
	head, tail, _ := bytes.Cut(envelope, logItemsPlaceholder)

	var text strings.Builder
	text.Write(head)
	text.WriteByte('[')
	var item bytes.Buffer
	var zero T
	for i := range items {
		sanitizeItem(&items[i])
		compact, err := json.Marshal(items[i])
		if err != nil {
			return utils.NewToolResultError(fmt.Sprintf("failed to marshal result: %v", err)), nil, nil
		}
		items[i] = zero
		// marshalMultilineJSON's layout. Its indent is empty, so an item's
		// bytes do not depend on its nesting depth.
		item.Reset()
		if err := json.Indent(&item, compact, "", ""); err != nil {
			return utils.NewToolResultError(fmt.Sprintf("failed to marshal result: %v", err)), nil, nil
		}
		if i > 0 {
			text.WriteByte(',')
		}
		text.WriteByte('\n')
		text.Write(item.Bytes())
	}
	if len(items) > 0 {
		text.WriteByte('\n')
	}
	text.WriteByte(']')
	text.Write(tail)

	return mcpSanitizedTextResult(span, text.String())
}

// JobLogCache serves job logs from a joblogs.Cache.
type JobLogCache struct {
	Cache *joblogs.Cache
}

func (c JobLogCache) OpenJobLog(ctx context.Context, org, pipeline, build, job string, ttl time.Duration, forceRefresh bool) (JobLog, error) {
	file, err := c.Cache.Open(ctx, org, pipeline, build, job, ttl, forceRefresh)
	if err != nil {
		return nil, err
	}
	return jobLogFile{reader: file.Reader, close: file.Close}, nil
}

// jobLogFile serves a JobLog from a file written by joblogs.Write.
type jobLogFile struct {
	reader *joblogs.Reader
	close  func() error
}

func (f jobLogFile) RowCount() (int64, error) { return f.reader.RowCount(), nil }

func (f jobLogFile) Read(ctx context.Context, startRow int64) iter.Seq2[LogEntry, error] {
	return f.reader.Read(ctx, startRow)
}

func (f jobLogFile) Search(ctx context.Context, opts LogSearchOptions) iter.Seq2[LogMatch, error] {
	before, after := opts.BeforeContext, opts.AfterContext
	if opts.Context > 0 {
		before, after = opts.Context, opts.Context
	}
	return f.reader.Search(ctx, joblogs.SearchOptions{
		Pattern:       opts.Pattern,
		CaseSensitive: opts.CaseSensitive,
		InvertMatch:   opts.InvertMatch,
		Reverse:       opts.Reverse,
		BeforeContext: before,
		AfterContext:  after,
		SeekStart:     opts.SeekStart,
	})
}

func (f jobLogFile) Close() error { return f.close() }

func openJobLog(ctx context.Context, client BuildkiteLogsClient, params JobLogsBaseParams) (JobLog, error) {
	ttl := parseCacheTTL(params.CacheTTL)

	reader, err := client.OpenJobLog(ctx, params.OrgSlug, params.PipelineSlug, params.BuildNumber, params.JobID, ttl, params.ForceRefresh)
	if err != nil {
		return nil, fmt.Errorf("failed to create log reader: %w", err)
	}

	return reader, nil
}

func parseCacheTTL(ttlStr string) time.Duration {
	if ttlStr == "" {
		return 30 * time.Second
	}
	duration, err := time.ParseDuration(ttlStr)
	if err != nil {
		return 30 * time.Second
	}
	return duration
}

func validateSearchPattern(pattern string) error {
	_, err := regexp.Compile(pattern)
	if err != nil {
		return fmt.Errorf("invalid regex pattern: %w", err)
	}
	return nil
}

// toTerseEntry copies the content so a retained entry does not keep the
// reader's Arrow record batch alive.
func toTerseEntry(entry LogEntry) TerseLogEntry {
	return TerseLogEntry{C: strings.Clone(entry.Content), RN: entry.Row, TS: entry.Timestamp}
}

func toTerseEntries(entries []LogEntry) []TerseLogEntry {
	result := make([]TerseLogEntry, len(entries))
	for i, entry := range entries {
		result[i] = toTerseEntry(entry)
	}
	return result
}

func toTerseSearchResult(result LogMatch) TerseSearchResult {
	return TerseSearchResult{
		AfterContext:  toTerseEntries(result.AfterContext),
		BeforeContext: toTerseEntries(result.BeforeContext),
		Match:         toTerseEntry(result.Match),
	}
}

// SearchLogs implements the search_logs MCP tool
func SearchLogs() (mcp.Tool, mcp.ToolHandlerFor[SearchLogsParams, any], []string) {
	return mcp.Tool{
			Name:        "search_logs",
			Description: "Search log entries using regex patterns with optional context lines. For recent failures, try 'tail_logs' first, then use search_logs with patterns like 'error|failed|exception' and limit: 10-20. The json format: {ts: timestamp_ms, c: content, rn: row_number}.",
			Annotations: &mcp.ToolAnnotations{
				Title:        "Search Logs",
				ReadOnlyHint: true,
			},
		},
		func(ctx context.Context, request *mcp.CallToolRequest, params SearchLogsParams) (*mcp.CallToolResult, any, error) {
			ctx, span := trace.Start(ctx, "buildkite.SearchLogs")
			defer span.End()

			startTime := time.Now()

			span.SetAttributes(
				attribute.String("org_slug", params.OrgSlug),
				attribute.String("pipeline_slug", params.PipelineSlug),
				attribute.String("build_number", params.BuildNumber),
				attribute.String("job_id", params.JobID),
				attribute.String("pattern", params.Pattern),
				attribute.Int("context", params.Context),
				attribute.Bool("case_sensitive", params.CaseSensitive),
				attribute.Bool("invert_match", params.InvertMatch),
				attribute.Bool("reverse", params.Reverse),
				attribute.Int("limit", params.Limit),
			)

			if err := validateSearchPattern(params.Pattern); err != nil {
				return utils.NewToolResultError(err.Error()), nil, nil
			}

			deps := DepsFromContext(ctx)
			reader, err := openJobLog(ctx, deps.BuildkiteLogsClient, params.JobLogsBaseParams)
			if err != nil {
				return handleBuildkiteError(err)
			}
			defer reader.Close()

			opts := LogSearchOptions{
				Pattern:       params.Pattern,
				CaseSensitive: params.CaseSensitive,
				InvertMatch:   params.InvertMatch,
				Reverse:       params.Reverse,
				Context:       params.Context,
				BeforeContext: params.BeforeContext,
				AfterContext:  params.AfterContext,
				SeekStart:     int64(params.SeekStart),
			}

			var results []TerseSearchResult
			for result, err := range reader.Search(ctx, opts) {
				if err != nil {
					return utils.NewToolResultError(fmt.Sprintf("Search error: %v", err)), nil, nil
				}

				results = append(results, toTerseSearchResult(result))

				// Apply limit if specified
				if params.Limit > 0 && len(results) >= params.Limit {
					break
				}
			}

			queryTime := time.Since(startTime)
			response := LogResponse{
				Results:     logItemsPlaceholder,
				MatchCount:  len(results),
				QueryTimeMS: queryTime.Milliseconds(),
			}

			span.SetAttributes(
				attribute.Int("item_count", len(results)),
			)

			return mcpLogResult(span, &response, results, (*TerseSearchResult).sanitize)
		},
		[]string{"read_build_logs"}
}

// TailLogs implements the tail_logs MCP tool
func TailLogs() (mcp.Tool, mcp.ToolHandlerFor[TailLogsParams, any], []string) {
	return mcp.Tool{
			Name:        "tail_logs",
			Description: "Show the last N entries from the log file. RECOMMENDED for failure diagnosis - most build failures appear in the final log entries. More token-efficient than read_logs for recent issues. The json format: {ts: timestamp_ms, c: content, rn: row_number}.",
			Annotations: &mcp.ToolAnnotations{
				Title:        "Tail Logs",
				ReadOnlyHint: true,
			},
		},
		func(ctx context.Context, request *mcp.CallToolRequest, params TailLogsParams) (*mcp.CallToolResult, any, error) {
			ctx, span := trace.Start(ctx, "buildkite.TailLogs")
			defer span.End()

			startTime := time.Now()

			// Set defaults
			if params.Tail <= 0 {
				params.Tail = 10
			}

			span.SetAttributes(
				attribute.String("org_slug", params.OrgSlug),
				attribute.String("pipeline_slug", params.PipelineSlug),
				attribute.String("build_number", params.BuildNumber),
				attribute.String("job_id", params.JobID),
				attribute.Int("tail", params.Tail),
			)

			deps := DepsFromContext(ctx)
			reader, err := openJobLog(ctx, deps.BuildkiteLogsClient, params.JobLogsBaseParams)
			if err != nil {
				return handleBuildkiteError(err)
			}
			defer reader.Close()

			rowCount, err := reader.RowCount()
			if err != nil {
				return utils.NewToolResultError(fmt.Sprintf("Failed to get file info: %v", err)), nil, nil
			}

			startRow := max(rowCount-int64(params.Tail), 0)

			var entries []TerseLogEntry
			for entry, err := range reader.Read(ctx, startRow) {
				if err != nil {
					return utils.NewToolResultError(fmt.Sprintf("Failed to read tail entries: %v", err)), nil, nil
				}
				entries = append(entries, toTerseEntry(entry))
			}

			queryTime := time.Since(startTime)

			response := LogResponse{
				Entries:     logItemsPlaceholder,
				TotalRows:   rowCount,
				QueryTimeMS: queryTime.Milliseconds(),
			}

			span.SetAttributes(
				attribute.Int("item_count", len(entries)),
			)

			return mcpLogResult(span, &response, entries, (*TerseLogEntry).sanitize)
		},
		[]string{"read_build_logs"}
}

// ReadLogs implements the read_logs MCP tool
func ReadLogs() (mcp.Tool, mcp.ToolHandlerFor[ReadLogsParams, any], []string) {
	return mcp.Tool{
			Name:        "read_logs",
			Description: "Read log entries from the file, optionally starting from a specific row number. ALWAYS use 'limit' parameter to avoid excessive tokens. For recent failures, use 'tail_logs' instead. Recommended limits: investigation (100-500), exploration (use seek + small limits). The json format: {ts: timestamp_ms, c: content, rn: row_number}.",
			Annotations: &mcp.ToolAnnotations{
				Title:        "Read Logs",
				ReadOnlyHint: true,
			},
		},
		func(ctx context.Context, request *mcp.CallToolRequest, params ReadLogsParams) (*mcp.CallToolResult, any, error) {
			ctx, span := trace.Start(ctx, "buildkite.ReadLogs")
			defer span.End()

			startTime := time.Now()

			span.SetAttributes(
				attribute.String("org_slug", params.OrgSlug),
				attribute.String("pipeline_slug", params.PipelineSlug),
				attribute.String("build_number", params.BuildNumber),
				attribute.String("job_id", params.JobID),
				attribute.Int("seek", params.Seek),
				attribute.Int("limit", params.Limit),
			)

			deps := DepsFromContext(ctx)
			reader, err := openJobLog(ctx, deps.BuildkiteLogsClient, params.JobLogsBaseParams)
			if err != nil {
				return handleBuildkiteError(err)
			}
			defer reader.Close()

			var entries []TerseLogEntry

			for entry, err := range reader.Read(ctx, int64(params.Seek)) {
				if err != nil {
					return utils.NewToolResultError(fmt.Sprintf("Failed to read entries: %v", err)), nil, nil
				}

				entries = append(entries, toTerseEntry(entry))

				// Apply limit if specified
				if params.Limit > 0 && len(entries) >= params.Limit {
					break
				}
			}

			queryTime := time.Since(startTime)

			response := LogResponse{
				Entries:     logItemsPlaceholder,
				QueryTimeMS: queryTime.Milliseconds(),
			}

			span.SetAttributes(
				attribute.Int("item_count", len(entries)),
			)

			return mcpLogResult(span, &response, entries, (*TerseLogEntry).sanitize)
		},
		[]string{"read_build_logs"}
}
