package joblogs

import (
	"bytes"
	"context"
	"fmt"
	"iter"
	"regexp"
	"regexp/syntax"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/apache/arrow-go/v18/arrow/array"
)

// SearchOptions configures Search. The options follow ripgrep where they
// overlap: context always means rows before and after the match in file
// order, and Reverse only changes the order matches are returned in.
type SearchOptions struct {
	Pattern       string // Go regular expression
	CaseSensitive bool
	InvertMatch   bool
	// Reverse returns matches from the end of the log backwards.
	Reverse       bool
	BeforeContext int
	AfterContext  int
	// SeekStart is the first row searched: forward searches go on to the
	// end, reverse searches go back to row 0. In a reverse search, 0 means
	// the last row.
	SeekStart int64
	// Section limits matches to rows in that program status record or the
	// records beneath it, as if they were the whole log: context stops at
	// rows outside it.
	Section string
}

// Search yields the rows whose content matches opts.Pattern, with their
// context. Overlapping context windows repeat rows in each match.
func (r *Reader) Search(ctx context.Context, opts SearchOptions) iter.Seq2[Match, error] {
	return func(yield func(Match, error) bool) {
		pattern := opts.Pattern
		if !opts.CaseSensitive {
			pattern = "(?i)" + pattern
		}
		re, err := regexp.Compile(pattern)
		if err != nil {
			yield(Match{}, fmt.Errorf("invalid regex: %w", err))
			return
		}
		var filter *prefilter
		if !opts.InvertMatch {
			filter = newPrefilter(pattern)
		}

		total := r.RowCount()
		first, last, step := opts.SeekStart, total-1, int64(1)
		if opts.Reverse {
			first, last, step = total-1, 0, -1
			if opts.SeekStart > 0 && opts.SeekStart < total {
				first = opts.SeekStart
			}
		}
		if total == 0 || first < 0 || first >= total {
			return
		}

		var ranges []RowRange
		if opts.Section != "" {
			if ranges, err = r.SectionRanges(ctx, opts.Section); err != nil {
				yield(Match{}, err)
				return
			}
			if len(ranges) == 0 {
				return
			}
		}

		groups := r.newGroupCache(ctx)
		for index := r.groupOf(first); index >= 0 && index < len(r.starts)-1; index += int(step) {
			if opts.Section != "" && !overlaps(ranges, r.starts[index], r.starts[index+1]) {
				continue
			}
			g, err := groups.group(index)
			if err != nil {
				yield(Match{}, err)
				return
			}
			rows := filter.candidates(g.content)
			if step < 0 {
				rows = reversed(rows)
			}
			for _, i := range rows {
				row := g.first + int64(i)
				if (step > 0 && (row < first || row > last)) || (step < 0 && (row > first || row < last)) {
					continue
				}
				bounds := RowRange{0, total}
				if opts.Section != "" {
					var ok bool
					if bounds, ok = rangeOf(ranges, row); !ok {
						continue
					}
				}
				if re.MatchString(g.content.Value(i)) == opts.InvertMatch {
					continue
				}
				match, err := groups.match(g.entry(row), bounds, opts.BeforeContext, opts.AfterContext)
				if !yield(match, err) || err != nil {
					return
				}
			}
		}
	}
}

// match returns entry with its context rows, which stay within bounds.
func (c *groupCache) match(entry Entry, bounds RowRange, before, after int) (Match, error) {
	m := Match{Match: entry}
	var err error
	if m.BeforeContext, err = c.entries(max(entry.Row-int64(before), bounds.Start), entry.Row); err != nil {
		return Match{}, err
	}
	if m.AfterContext, err = c.entries(entry.Row+1, min(entry.Row+1+int64(after), bounds.End)); err != nil {
		return Match{}, err
	}
	return m, nil
}

// entries returns rows [from, to), or nil when the range is empty.
func (c *groupCache) entries(from, to int64) ([]Entry, error) {
	if from >= to {
		return nil, nil
	}
	result := make([]Entry, 0, to-from)
	for row := from; row < to; row++ {
		entry, err := c.entry(row)
		if err != nil {
			return nil, err
		}
		result = append(result, entry)
	}
	return result, nil
}

func reversed(rows []int) []int {
	out := make([]int, len(rows))
	for i, row := range rows {
		out[len(rows)-1-i] = row
	}
	return out
}

// prefilter finds rows that might match a regex by searching a row group's
// content buffer for literals that every match contains. Go's regexp has no
// fast path for alternations or case-insensitive patterns, so this cuts a
// full search to about the cost of decoding the column.
type prefilter struct {
	literals [][]byte
	fold     bool // literals are lower case; compare against a lower-cased buffer
	folded   []byte
	marks    []bool
}

// newPrefilter returns nil when the pattern has no usable literals.
func newPrefilter(pattern string) *prefilter {
	parsed, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return nil
	}
	lits, fold, ok := requiredLiterals(parsed.Simplify())
	if !ok {
		return nil
	}
	p := &prefilter{fold: fold}
	for _, lit := range lits {
		if fold {
			lit = asciiLower(lit)
		}
		p.literals = append(p.literals, []byte(lit))
	}
	return p
}

// requiredLiterals returns strings at least one of which appears in every
// match of re. fold reports that the literals match case-insensitively.
func requiredLiterals(re *syntax.Regexp) (lits []string, fold, ok bool) {
	switch re.Op {
	case syntax.OpLiteral:
		lit := string(re.Rune)
		fold = re.Flags&syntax.FoldCase != 0
		// Only ASCII folds can be checked by lower-casing bytes, and Go's
		// regexp matches raw invalid UTF-8 bytes as utf8.RuneError.
		if lit == "" || (fold && !isASCII(lit)) || strings.ContainsRune(lit, utf8.RuneError) {
			return nil, false, false
		}
		return []string{lit}, fold, true
	case syntax.OpCapture:
		return requiredLiterals(re.Sub[0])
	case syntax.OpPlus:
		return requiredLiterals(re.Sub[0])
	case syntax.OpRepeat:
		if re.Min < 1 {
			return nil, false, false
		}
		return requiredLiterals(re.Sub[0])
	case syntax.OpAlternate:
		for _, sub := range re.Sub {
			subLits, subFold, subOK := requiredLiterals(sub)
			if !subOK {
				return nil, false, false
			}
			lits = append(lits, subLits...)
			fold = fold || subFold
		}
		return lits, fold, true
	case syntax.OpConcat:
		// Use the sub-expression whose shortest literal is longest.
		best := -1
		for _, sub := range re.Sub {
			subLits, subFold, subOK := requiredLiterals(sub)
			if !subOK {
				continue
			}
			shortest := len(subLits[0])
			for _, lit := range subLits {
				shortest = min(shortest, len(lit))
			}
			if shortest > best {
				best, lits, fold, ok = shortest, subLits, subFold, true
			}
		}
		return lits, fold, ok
	default:
		return nil, false, false
	}
}

// candidates returns the indexes of rows in content that might match, in
// order. A nil prefilter returns every row.
func (p *prefilter) candidates(content *array.String) []int {
	n := content.Len()
	all := func() []int {
		rows := make([]int, n)
		for i := range rows {
			rows[i] = i
		}
		return rows
	}
	if p == nil {
		return all()
	}

	offsets := content.ValueOffsets()
	base := int(offsets[0])
	data := content.ValueBytes()
	if p.fold {
		// The Kelvin sign and long s fold to ASCII k and s, which lower-casing bytes misses.
		if bytes.Contains(data, []byte("\u212a")) || bytes.Contains(data, []byte("\u017f")) {
			return all()
		}
		p.folded = append(p.folded[:0], data...)
		for i, c := range p.folded {
			if 'A' <= c && c <= 'Z' {
				p.folded[i] = c + 'a' - 'A'
			}
		}
		data = p.folded
	}

	p.marks = append(p.marks[:0], make([]bool, n)...)
	for _, lit := range p.literals {
		for pos := 0; pos < len(data); {
			j := bytes.Index(data[pos:], lit)
			if j < 0 {
				break
			}
			at := pos + j + base
			row := sort.Search(n, func(i int) bool { return int(offsets[i+1]) > at })
			p.marks[row] = true
			// Continue at the next row: this one is already a candidate.
			pos = int(offsets[row+1]) - base
		}
	}

	var rows []int
	for i, marked := range p.marks {
		if marked {
			rows = append(rows, i)
		}
	}
	return rows
}

func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}
