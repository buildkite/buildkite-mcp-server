package joblogs

import (
	"context"
	"iter"
	"sort"
	"strings"

	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/parquet/metadata"
)

// Section is a program status record: its last report, and the rows that
// belong to it or to records beneath it.
type Section struct {
	ID       string
	State    string // the last state other than clear
	Kind     string
	App      string
	Msg      string
	Progress int32 // -1 when absent
	// StartTime is the timestamp of the record's first report. EndTime is
	// the timestamp of the report that closed or cleared it, or 0 while it
	// is open.
	StartTime, EndTime int64
	// FirstRow and LastRow bound the rows in the record, or are -1 when it
	// has none. Rows counts them; records that ran at the same time can
	// interleave, so it can be less than LastRow-FirstRow+1.
	FirstRow, LastRow, Rows int64
}

// RowRange is the rows [Start, End).
type RowRange struct {
	Start, End int64
}

// Sections returns every program status record in the log, in the order
// they first reported. It reads only the section and status columns.
func (r *Reader) Sections(ctx context.Context) ([]Section, error) {
	var sections []Section
	index := map[string]int{}
	// rowSection and rowRecords cache the records a row's section belongs
	// to, which change only when a record opens or closes.
	var rowSection string
	var rowRecords []int

	for g := range len(r.starts) - 1 {
		leaves := []int{sectionLeaf}
		hasReports := r.groupHasReports(g)
		if hasReports {
			leaves = append(leaves, statusLeaves...)
		}
		columns, err := r.readGroup(ctx, g, leaves)
		if err != nil {
			return nil, err
		}
		names := columns[0].(*array.String)
		var status *array.List
		var reports *array.Struct
		if hasReports {
			status = columns[1].(*array.List)
			reports = status.ListValues().(*array.Struct)
		}

		for i := range names.Len() {
			if hasReports && status.IsValid(i) {
				start, end := status.ValueOffsets(i)
				for j := int(start); j < int(end); j++ {
					report := reportAt(reports, j)
					if report.State == "clear" {
						for k := range sections {
							s := &sections[k]
							if s.EndTime == 0 && (report.ID == "" || s.ID == report.ID || strings.HasPrefix(s.ID, report.ID+"/")) {
								s.EndTime = report.Timestamp
							}
						}
						continue
					}
					k, ok := index[report.ID]
					if !ok {
						k = len(sections)
						index[report.ID] = k
						sections = append(sections, Section{ID: report.ID, StartTime: report.Timestamp, FirstRow: -1, LastRow: -1})
						rowSection, rowRecords = "", nil // a new record may own the current section
					}
					s := &sections[k]
					s.State, s.Kind, s.App, s.Msg, s.Progress = report.State, report.Kind, report.App, report.Msg, report.Progress
					s.EndTime = 0
					if report.State != "working" && report.State != "blocked" {
						s.EndTime = report.Timestamp
					}
				}
			}

			if names.IsNull(i) {
				continue
			}
			if name := names.Value(i); rowRecords == nil || name != rowSection {
				rowSection = strings.Clone(name)
				rowRecords = rowRecords[:0:0]
				for id := rowSection; ; {
					if k, ok := index[id]; ok {
						rowRecords = append(rowRecords, k)
					}
					parent := strings.LastIndexByte(id, '/')
					if parent == -1 {
						break
					}
					id = id[:parent]
				}
			}
			row := r.starts[g] + int64(i)
			for _, k := range rowRecords {
				s := &sections[k]
				if s.FirstRow == -1 {
					s.FirstRow = row
				}
				s.LastRow = row
				s.Rows++
			}
		}
	}
	return sections, nil
}

// reportAt returns the report at index i of a status list's values.
func reportAt(reports *array.Struct, i int) Report {
	return Report{
		ID:        strings.Clone(reports.Field(0).(*array.String).Value(i)),
		State:     strings.Clone(reports.Field(1).(*array.String).Value(i)),
		Kind:      strings.Clone(reports.Field(2).(*array.String).Value(i)),
		App:       strings.Clone(reports.Field(3).(*array.String).Value(i)),
		Msg:       strings.Clone(reports.Field(4).(*array.String).Value(i)),
		Progress:  reports.Field(5).(*array.Int32).Value(i),
		Timestamp: reports.Field(6).(*array.Int64).Value(i),
	}
}

// SectionRanges returns the rows whose section is id or a record beneath
// it, as ranges in file order. It skips row groups whose section statistics
// rule id out. An empty id covers the whole log.
func (r *Reader) SectionRanges(ctx context.Context, id string) ([]RowRange, error) {
	if id == "" {
		return []RowRange{{0, r.RowCount()}}, nil
	}
	// Matching values sort from id up to, but not including, id+"0", since
	// '0' follows '/'.
	upper := id + "0"
	var ranges []RowRange
	for g := range len(r.starts) - 1 {
		if !r.groupMayHoldSection(g, id, upper) {
			continue
		}
		columns, err := r.readGroup(ctx, g, []int{sectionLeaf})
		if err != nil {
			return nil, err
		}
		names := columns[0].(*array.String)
		for i := range names.Len() {
			if names.IsNull(i) {
				continue
			}
			if name := names.Value(i); name != id && !strings.HasPrefix(name, id+"/") {
				continue
			}
			row := r.starts[g] + int64(i)
			if n := len(ranges); n > 0 && ranges[n-1].End == row {
				ranges[n-1].End++
			} else {
				ranges = append(ranges, RowRange{row, row + 1})
			}
		}
	}
	return ranges, nil
}

// groupHasReports reports whether row group g may hold any report. Most
// row groups of a long log hold none. It compares value and null counts,
// because the writer omits min and max for nested leaves in some row
// groups that hold values.
func (r *Reader) groupHasReports(g int) bool {
	chunk, err := r.pf.MetaData().RowGroup(g).ColumnChunk(statusIDLeaf)
	if err != nil {
		return true
	}
	stats, err := chunk.Statistics()
	if err != nil || stats == nil || !stats.HasNullCount() {
		return true
	}
	return chunk.NumValues() > stats.NullCount()
}

// leafStats returns the statistics of a leaf column in row group g, or nil
// when the file has none.
func (r *Reader) leafStats(g, leaf int) metadata.TypedStatistics {
	chunk, err := r.pf.MetaData().RowGroup(g).ColumnChunk(leaf)
	if err != nil {
		return nil
	}
	stats, err := chunk.Statistics()
	if err != nil {
		return nil
	}
	return stats
}

func (r *Reader) groupMayHoldSection(g int, lower, upper string) bool {
	stats := r.leafStats(g, sectionLeaf)
	if stats == nil {
		return true
	}
	if stats.HasNullCount() && stats.NullCount() == r.starts[g+1]-r.starts[g] {
		return false
	}
	byteStats, ok := stats.(*metadata.ByteArrayStatistics)
	if !ok || !byteStats.HasMinMax() {
		return true
	}
	return string(byteStats.Max()) >= lower && string(byteStats.Min()) < upper
}

// ReadRanges yields the entries in ranges, in order.
func (r *Reader) ReadRanges(ctx context.Context, ranges []RowRange) iter.Seq2[Entry, error] {
	return func(yield func(Entry, error) bool) {
		groups := r.newGroupCache(ctx)
		for _, rr := range ranges {
			for row := max(rr.Start, 0); row < min(rr.End, r.RowCount()); row++ {
				entry, err := groups.entry(row)
				if !yield(entry, err) || err != nil {
					return
				}
			}
		}
	}
}

// rangeOf returns the range in ranges that holds row.
func rangeOf(ranges []RowRange, row int64) (RowRange, bool) {
	i := sort.Search(len(ranges), func(i int) bool { return ranges[i].End > row })
	if i < len(ranges) && ranges[i].Start <= row {
		return ranges[i], true
	}
	return RowRange{}, false
}

// overlaps reports whether any of ranges holds a row in [start, end).
func overlaps(ranges []RowRange, start, end int64) bool {
	i := sort.Search(len(ranges), func(i int) bool { return ranges[i].End > start })
	return i < len(ranges) && ranges[i].Start < end
}
