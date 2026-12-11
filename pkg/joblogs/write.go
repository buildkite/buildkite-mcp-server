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
	// this line, or "" when none is open.
	Section string
	// Reports are the program status reports this line carried, in order.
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

var schema = arrow.NewSchema([]arrow.Field{
	{Name: "timestamp", Type: arrow.PrimitiveTypes.Int64},
	{Name: "content", Type: arrow.BinaryTypes.String},
}, nil)

const (
	timestampColumn = 0
	contentColumn   = 1
)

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
	timestamps := builder.Field(timestampColumn).(*array.Int64Builder)
	contents := builder.Field(contentColumn).(*array.StringBuilder)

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
