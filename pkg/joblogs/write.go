package joblogs

import (
	"errors"
	"fmt"
	"io"
	"iter"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/memory"
	"github.com/apache/arrow-go/v18/parquet"
	"github.com/apache/arrow-go/v18/parquet/compress"
	"github.com/apache/arrow-go/v18/parquet/pqarrow"
)

// Entry is one log line.
type Entry struct {
	Row       int64  // zero-based position in the log
	Timestamp int64  // Unix milliseconds; 0 when the line has no timestamp
	Content   string // text with ANSI codes and surrounding whitespace removed
	// Section is the id of the innermost program status record open at
	// this line, or "" when none is open. Reports are the program status
	// reports the line carried, in order. Parse sets both and Write stores
	// them; Reader leaves them empty and answers from them with Sections and
	// SectionRanges.
	Section string
	Reports []Report
}

// Match is a search match with the lines around it, in file order.
type Match struct {
	Match         Entry
	BeforeContext []Entry
	AfterContext  []Entry
}

// Version is stored in each file's metadata under VersionKey. Change it when
// the schema or the content of the columns changes.
const (
	VersionKey = "joblogs.version"
	Version    = "2"
)

// rowGroupRows sets how many rows a reader decodes to reach any one row.
const rowGroupRows = 16 * 1024

var reportType = arrow.StructOf(
	arrow.Field{Name: "id", Type: arrow.BinaryTypes.String},
	arrow.Field{Name: "state", Type: arrow.BinaryTypes.String},
	arrow.Field{Name: "kind", Type: arrow.BinaryTypes.String},
	arrow.Field{Name: "app", Type: arrow.BinaryTypes.String},
	arrow.Field{Name: "msg", Type: arrow.BinaryTypes.String},
	arrow.Field{Name: "progress", Type: arrow.PrimitiveTypes.Int32},
	arrow.Field{Name: "timestamp", Type: arrow.PrimitiveTypes.Int64},
)

// section is null on rows outside any record, and status is null on rows
// without reports, which is almost every row.
var schema = arrow.NewSchema([]arrow.Field{
	{Name: "timestamp", Type: arrow.PrimitiveTypes.Int64},
	{Name: "content", Type: arrow.BinaryTypes.String},
	{Name: "section", Type: arrow.BinaryTypes.String, Nullable: true},
	{Name: "status", Type: arrow.ListOf(reportType), Nullable: true},
}, nil)

// Field indexes in schema.
const (
	timestampField = iota
	contentField
	sectionField
	statusField
)

// Leaf column indexes in the Parquet file, which ReadRowGroups and column
// statistics use. Each status struct field is its own leaf.
const (
	timestampLeaf = iota
	contentLeaf
	sectionLeaf
	statusIDLeaf
	statusStateLeaf
	statusKindLeaf
	statusAppLeaf
	statusMsgLeaf
	statusProgressLeaf
	statusTimestampLeaf
)

var statusLeaves = []int{
	statusIDLeaf, statusStateLeaf, statusKindLeaf, statusAppLeaf, statusMsgLeaf, statusProgressLeaf, statusTimestampLeaf,
}

// Write stores entries as Parquet and returns how many it wrote. metadata
// is saved in the file footer alongside the format version. Write closes w
// when w is an io.Closer.
func Write(w io.Writer, entries iter.Seq2[Entry, error], metadata map[string]string) (rows int64, err error) {
	pool := memory.NewGoAllocator()
	writer, err := pqarrow.NewFileWriter(schema, w,
		parquet.NewWriterProperties(
			parquet.WithCompression(compress.Codecs.Zstd),
			parquet.WithAllocator(pool),
		),
		pqarrow.NewArrowWriterProperties(pqarrow.WithAllocator(pool)),
	)
	if err != nil {
		return 0, fmt.Errorf("create parquet writer: %w", err)
	}
	defer func() {
		err = errors.Join(err, writer.Close())
	}()

	if err := writer.AppendKeyValueMetadata(VersionKey, Version); err != nil {
		return 0, err
	}
	for key, value := range metadata {
		if err := writer.AppendKeyValueMetadata(key, value); err != nil {
			return 0, err
		}
	}

	builder := array.NewRecordBuilder(pool, schema)
	defer builder.Release()
	timestamps := builder.Field(timestampField).(*array.Int64Builder)
	contents := builder.Field(contentField).(*array.StringBuilder)
	sections := builder.Field(sectionField).(*array.StringBuilder)
	statuses := builder.Field(statusField).(*array.ListBuilder)
	report := statuses.ValueBuilder().(*array.StructBuilder)
	ids := report.FieldBuilder(0).(*array.StringBuilder)
	states := report.FieldBuilder(1).(*array.StringBuilder)
	kinds := report.FieldBuilder(2).(*array.StringBuilder)
	apps := report.FieldBuilder(3).(*array.StringBuilder)
	msgs := report.FieldBuilder(4).(*array.StringBuilder)
	progresses := report.FieldBuilder(5).(*array.Int32Builder)
	reportTimes := report.FieldBuilder(6).(*array.Int64Builder)

	flush := func() error {
		record := builder.NewRecordBatch()
		defer record.Release()
		// Each Write call is one row group.
		return writer.Write(record)
	}

	for entry, err := range entries {
		if err != nil {
			return rows, err
		}
		timestamps.Append(entry.Timestamp)
		contents.Append(entry.Content)
		if entry.Section == "" {
			sections.AppendNull()
		} else {
			sections.Append(entry.Section)
		}
		if len(entry.Reports) == 0 {
			statuses.AppendNull()
		} else {
			statuses.Append(true)
			for _, r := range entry.Reports {
				report.Append(true)
				ids.Append(r.ID)
				states.Append(r.State)
				kinds.Append(r.Kind)
				apps.Append(r.App)
				msgs.Append(r.Msg)
				progresses.Append(r.Progress)
				reportTimes.Append(r.Timestamp)
			}
		}
		rows++
		if rows%rowGroupRows == 0 {
			if err := flush(); err != nil {
				return rows, fmt.Errorf("write row group: %w", err)
			}
		}
	}
	if rows%rowGroupRows != 0 {
		if err := flush(); err != nil {
			return rows, fmt.Errorf("write row group: %w", err)
		}
	}
	return rows, nil
}
