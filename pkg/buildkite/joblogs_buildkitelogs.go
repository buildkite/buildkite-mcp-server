package buildkite

import (
	"context"
	"iter"
	"time"

	buildkitelogs "github.com/buildkite/buildkite-logs"
)

// BuildkiteLogsAdapter serves job logs from the buildkite-logs library.
type BuildkiteLogsAdapter struct {
	Client *buildkitelogs.Client
}

func (a *BuildkiteLogsAdapter) OpenJobLog(ctx context.Context, org, pipeline, build, job string, ttl time.Duration, forceRefresh bool) (JobLog, error) {
	reader, err := a.Client.NewReader(ctx, org, pipeline, build, job, ttl, forceRefresh)
	if err != nil {
		return nil, err
	}
	return parquetJobLog{reader}, nil
}

type parquetJobLog struct {
	reader *buildkitelogs.ParquetReader
}

func (l parquetJobLog) RowCount() (int64, error) {
	info, err := l.reader.GetFileInfo()
	if err != nil {
		return 0, err
	}
	return info.RowCount, nil
}

func (l parquetJobLog) Read(ctx context.Context, startRow int64) iter.Seq2[LogEntry, error] {
	entries := l.reader.ReadEntriesIter(ctx)
	if startRow > 0 {
		entries = l.reader.SeekToRow(ctx, startRow)
	}
	return func(yield func(LogEntry, error) bool) {
		for entry, err := range entries {
			if !yield(toLogEntry(entry), err) {
				return
			}
		}
	}
}

func (l parquetJobLog) Search(ctx context.Context, opts LogSearchOptions) iter.Seq2[LogMatch, error] {
	return func(yield func(LogMatch, error) bool) {
		libOpts := buildkitelogs.SearchOptions{
			Pattern:       opts.Pattern,
			CaseSensitive: opts.CaseSensitive,
			InvertMatch:   opts.InvertMatch,
			Reverse:       opts.Reverse,
			Context:       opts.Context,
			BeforeContext: opts.BeforeContext,
			AfterContext:  opts.AfterContext,
			SeekStart:     opts.SeekStart,
		}
		for result, err := range l.reader.SearchEntriesIter(ctx, libOpts) {
			match := LogMatch{
				Match:         toLogEntry(result.Match),
				BeforeContext: toLogEntries(result.BeforeContext),
				AfterContext:  toLogEntries(result.AfterContext),
			}
			if !yield(match, err) {
				return
			}
		}
	}
}

func (l parquetJobLog) Close() error {
	return l.reader.Close()
}

func toLogEntry(entry buildkitelogs.ParquetLogEntry) LogEntry {
	result := LogEntry{Row: entry.RowNumber, Content: entry.CleanContent(true)}
	if entry.HasTime() {
		result.Timestamp = entry.Timestamp
	}
	return result
}

func toLogEntries(entries []buildkitelogs.ParquetLogEntry) []LogEntry {
	result := make([]LogEntry, len(entries))
	for i, entry := range entries {
		result[i] = toLogEntry(entry)
	}
	return result
}
