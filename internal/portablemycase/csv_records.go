package portablemycase

import (
	"context"
	"errors"
	"io"
)

const (
	maxCaseCSVRecord = 1 << 20
	maxCaseCSVFields = 1 << 8
)

var (
	errCSVRecordSize = errors.New("MyCase CSV record exceeds size limit")
	errCSVFieldCount = errors.New("MyCase CSV record exceeds column limit")
)

// csvRecordReader checks logical records before encoding/csv can allocate
// their fields. It keeps quote state across reads and embedded newlines.
type csvRecordReader struct {
	ctx          context.Context
	input        io.Reader
	recordBytes  int
	separators   int
	inField      bool
	quoted       bool
	closingQuote bool
	failure      error
}

func (r *csvRecordReader) Read(p []byte) (int, error) {
	if r.failure != nil {
		return 0, r.failure
	}
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := r.input.Read(p)
	for i, c := range p[:n] {
		r.recordBytes++
		if r.recordBytes > maxCaseCSVRecord {
			r.failure = errCSVRecordSize
			return i, r.failure
		}
		if r.quoted {
			if c == '"' {
				r.closingQuote = !r.closingQuote
				continue
			}
			if !r.closingQuote {
				continue
			}
			r.quoted, r.closingQuote = false, false
		}
		switch c {
		case '"':
			if !r.inField {
				r.quoted = true
				r.inField = true
			}
		case ',':
			r.separators++
			if r.separators >= maxCaseCSVFields {
				r.failure = errCSVFieldCount
				return i, r.failure
			}
			r.inField = false
		case '\n':
			r.recordBytes, r.separators = int(0), int(0)
			r.inField = false
		default:
			r.inField = true
		}
	}
	return n, err
}
