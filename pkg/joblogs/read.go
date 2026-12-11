package joblogs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"sort"
	"strings"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/memory"
	"github.com/apache/arrow-go/v18/parquet/file"
	"github.com/apache/arrow-go/v18/parquet/pqarrow"
)

// ErrUnsupportedVersion means the file was written in another format version
// and must be rebuilt.
var ErrUnsupportedVersion = errors.New("unsupported job log format version")

// Reader reads a job log written by Write. It is not safe for concurrent use.
type Reader struct {
	pf *file.Reader
	fr *pqarrow.FileReader
	// starts holds the first row of each row group, then the total row count.
	starts []int64
}

// Open reads the footer of the Parquet file in r and checks its version and
// schema. The caller keeps ownership of r and must keep it open until the
// Reader is no longer used.
func Open(r io.ReaderAt, size int64) (*Reader, error) {
	pf, err := file.NewParquetReader(io.NewSectionReader(r, 0, size))
	if err != nil {
		return nil, fmt.Errorf("open parquet: %w", err)
	}
	md := pf.MetaData()
	if version := md.KeyValueMetadata().FindValue(VersionKey); version == nil || *version != Version {
		return nil, ErrUnsupportedVersion
	}

	fr, err := pqarrow.NewFileReader(pf, pqarrow.ArrowReadProperties{BatchSize: rowGroupRows}, memory.DefaultAllocator)
	if err != nil {
		return nil, fmt.Errorf("open arrow reader: %w", err)
	}
	fileSchema, err := fr.Schema()
	if err != nil {
		return nil, fmt.Errorf("read schema: %w", err)
	}
	if !sameFields(fileSchema, schema) {
		return nil, fmt.Errorf("%w: unexpected schema %s", ErrUnsupportedVersion, fileSchema)
	}

	starts := make([]int64, 0, md.NumRowGroups()+1)
	var total int64
	for i := range md.NumRowGroups() {
		starts = append(starts, total)
		total += md.RowGroup(i).NumRows()
	}
	starts = append(starts, total)

	return &Reader{pf: pf, fr: fr, starts: starts}, nil
}

func sameFields(a, b *arrow.Schema) bool {
	if a.NumFields() != b.NumFields() {
		return false
	}
	for i := range a.NumFields() {
		if a.Field(i).Name != b.Field(i).Name || !arrow.TypeEqual(a.Field(i).Type, b.Field(i).Type) {
			return false
		}
	}
	return true
}

// RowCount returns the number of lines in the log.
func (r *Reader) RowCount() int64 {
	return r.starts[len(r.starts)-1]
}

// Metadata returns a value Write stored in the file footer, or "" when absent.
func (r *Reader) Metadata(key string) string {
	if value := r.pf.MetaData().KeyValueMetadata().FindValue(key); value != nil {
		return *value
	}
	return ""
}

// Read yields entries in file order, starting at the zero-based startRow.
// It yields nothing when startRow is at or past the end of the log.
func (r *Reader) Read(ctx context.Context, startRow int64) iter.Seq2[Entry, error] {
	return func(yield func(Entry, error) bool) {
		if startRow < 0 {
			yield(Entry{}, fmt.Errorf("start row must not be negative: %d", startRow))
			return
		}
		groups := r.newGroupCache(ctx)
		for row := startRow; row < r.RowCount(); row++ {
			entry, err := groups.entry(row)
			if !yield(entry, err) || err != nil {
				return
			}
		}
	}
}

// groupOf returns the index of the row group that holds row.
func (r *Reader) groupOf(row int64) int {
	return sort.Search(len(r.starts)-1, func(i int) bool { return r.starts[i+1] > row })
}

// group is one decoded row group.
type group struct {
	index     int
	first     int64
	timestamp *array.Int64
	content   *array.String
}

func (g *group) entry(row int64) Entry {
	i := int(row - g.first)
	// Clone the content so a retained Entry does not keep the row group's
	// Arrow string buffer alive.
	return Entry{Row: row, Timestamp: g.timestamp.Value(i), Content: strings.Clone(g.content.Value(i))}
}

// groupCache keeps the last few decoded row groups, so reading a match and
// its context decodes each row group once. Groups are never released
// explicitly: the Go allocator leaves their memory to the garbage collector,
// so a group stays valid after the cache drops it.
type groupCache struct {
	ctx    context.Context
	reader *Reader
	groups []*group
}

const cachedGroups = 3

func (r *Reader) newGroupCache(ctx context.Context) *groupCache {
	return &groupCache{ctx: ctx, reader: r}
}

func (c *groupCache) entry(row int64) (Entry, error) {
	g, err := c.group(c.reader.groupOf(row))
	if err != nil {
		return Entry{}, err
	}
	return g.entry(row), nil
}

func (c *groupCache) group(index int) (*group, error) {
	for _, g := range c.groups {
		if g.index == index {
			return g, nil
		}
	}
	g, err := c.reader.loadGroup(c.ctx, index)
	if err != nil {
		return nil, err
	}
	if len(c.groups) == cachedGroups {
		c.groups = c.groups[1:]
	}
	c.groups = append(c.groups, g)
	return g, nil
}

func (r *Reader) loadGroup(ctx context.Context, index int) (*group, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Entries leave out Section and Reports: decoding them would slow every
	// read and search, and Sections and SectionRanges answer from them.
	columns, err := r.readGroup(ctx, index, []int{timestampLeaf, contentLeaf})
	if err != nil {
		return nil, err
	}
	return &group{
		index:     index,
		first:     r.starts[index],
		timestamp: columns[timestampField].(*array.Int64),
		content:   columns[contentField].(*array.String),
	}, nil
}

// readGroup returns the columns that hold leaves in row group index, one
// array per column. Like groupCache, it leaves the arrays' memory to the
// garbage collector.
func (r *Reader) readGroup(ctx context.Context, index int, leaves []int) ([]arrow.Array, error) {
	table, err := r.fr.ReadRowGroups(ctx, leaves, []int{index})
	if err != nil {
		return nil, fmt.Errorf("read row group %d: %w", index, err)
	}
	defer table.Release()
	columns := make([]arrow.Array, table.NumCols())
	for i := range columns {
		if columns[i], err = column(table, i); err != nil {
			return nil, err
		}
	}
	return columns, nil
}

// column returns one column of a table as a single array.
func column(table arrow.Table, i int) (arrow.Array, error) {
	chunks := table.Column(i).Data().Chunks()
	if len(chunks) == 1 {
		chunks[0].Retain()
		return chunks[0], nil
	}
	combined, err := array.Concatenate(chunks, memory.DefaultAllocator)
	if err != nil {
		return nil, fmt.Errorf("combine column %d: %w", i, err)
	}
	return combined, nil
}
