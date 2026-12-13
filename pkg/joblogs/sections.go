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
// belong to it, to records beneath it, or to records that ran inside it
// (opened and closed while it was open).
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

// Sections returns every named program status record that covers at least one
// log row, in the order they first reported. It builds the OSC 7501 record
// tree, nests records that ran inside another, inherits app from ancestors,
// rolls up descendant and contained row bounds, and prunes unreported
// intermediate nodes, the root record, and zero-row records.
func (r *Reader) Sections(ctx context.Context) ([]Section, error) {
	tree, err := r.buildTree(ctx)
	if err != nil {
		return nil, err
	}
	return tree.sections(), nil
}

// buildTree replays every report and row into a status tree with containment
// links resolved.
func (r *Reader) buildTree(ctx context.Context) (*statusTree, error) {
	tree := newStatusTree()
	var (
		lastSection string
		lastNode    *statusNode
	)

	for g := range len(r.starts) - 1 {
		hasReports := r.groupHasReports(g)
		allNullSection := r.groupAllNullSection(g)
		if !hasReports && (!tree.reported || allNullSection) {
			continue
		}

		var leaves []int
		if !allNullSection {
			leaves = append(leaves, sectionLeaf)
		}
		if hasReports {
			leaves = append(leaves, statusLeaves...)
		}
		columns, err := r.readGroup(ctx, g, leaves)
		if err != nil {
			return nil, err
		}

		var (
			names   *array.String
			status  *array.List
			reports *array.Struct
			col     int
		)
		if !allNullSection {
			names = columns[col].(*array.String)
			col++
		}
		if hasReports {
			status = columns[col].(*array.List)
			reports = status.ListValues().(*array.Struct)
		}

		groupRows := int(r.starts[g+1] - r.starts[g])
		for i := range groupRows {
			if hasReports && status.IsValid(i) {
				start, end := status.ValueOffsets(i)
				for j := int(start); j < int(end); j++ {
					tree.applyHistory(reportAt(reports, j))
				}
			}
			if names == nil || names.IsNull(i) {
				continue
			}
			if name := names.Value(i); lastNode == nil || name != lastSection {
				lastSection = strings.Clone(name)
				lastNode = tree.node(lastSection)
			}
			lastNode.addRow(r.starts[g] + int64(i))
		}
	}
	tree.link()
	return tree, nil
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

// SectionRanges returns the rows whose section is id, a record beneath it, or
// a record that ran inside it, as ranges in file order. It skips row groups
// whose section statistics rule the records out. An empty id covers the whole
// log.
func (r *Reader) SectionRanges(ctx context.Context, id string) ([]RowRange, error) {
	if id == "" {
		return []RowRange{{0, r.RowCount()}}, nil
	}
	id = strings.TrimSuffix(id, "/")
	if id == "" {
		return nil, nil
	}
	tree, err := r.buildTree(ctx)
	if err != nil {
		return nil, err
	}
	node := tree.lookup(id)
	if node == nil {
		return nil, nil
	}
	set := map[string]struct{}{}
	node.subtreeIDs(set)
	lower, upper := id, id
	for name := range set {
		lower, upper = min(lower, name), max(upper, name)
	}
	upper += "\x00" // group maxima compare against the largest name, inclusive

	var ranges []RowRange
	for g := range len(r.starts) - 1 {
		if !r.groupMayHoldSection(g, lower, upper) {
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
			if _, ok := set[names.Value(i)]; !ok {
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

// columnStats returns the column chunk metadata and statistics for leaf in row
// group g, or nils when unavailable.
func (r *Reader) columnStats(g, leaf int) (*metadata.ColumnChunkMetaData, metadata.TypedStatistics) {
	chunk, err := r.pf.MetaData().RowGroup(g).ColumnChunk(leaf)
	if err != nil {
		return nil, nil
	}
	stats, err := chunk.Statistics()
	if err != nil {
		return chunk, nil
	}
	return chunk, stats
}

// groupHasReports reports whether row group g may hold any report. Most
// row groups of a long log hold none. It compares value and null counts,
// because the writer omits min and max for nested leaves in some row
// groups that hold values.
func (r *Reader) groupHasReports(g int) bool {
	chunk, stats := r.columnStats(g, statusIDLeaf)
	if chunk == nil || stats == nil || !stats.HasNullCount() {
		return true
	}
	return chunk.NumValues() > stats.NullCount()
}

func (r *Reader) groupAllNullSection(g int) bool {
	_, stats := r.columnStats(g, sectionLeaf)
	return stats != nil && stats.HasNullCount() && stats.NullCount() == r.starts[g+1]-r.starts[g]
}

func (r *Reader) groupMayHoldSection(g int, lower, upper string) bool {
	_, stats := r.columnStats(g, sectionLeaf)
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
