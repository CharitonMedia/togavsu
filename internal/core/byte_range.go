package core

import (
	"fmt"
	"regexp"
	"strconv"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// byteRange holds inclusive, nonnegative offsets. A last offset of -1 means EOF.
type byteRange struct{ first, last int64 }

var rangeHeader = regexp.MustCompile(`^bytes=([0-9]{1,19})-([0-9]{0,19})$`)

func parseByteRange(header string) (byteRange, error) {
	m := rangeHeader.FindStringSubmatch(header)
	if m != nil {
		first, startErr := strconv.ParseInt(m[1], 10, 64)
		last, endErr := int64(-1), error(nil)
		if m[2] != "" {
			last, endErr = strconv.ParseInt(m[2], 10, 64)
		}
		if startErr == nil && endErr == nil && (last == -1 || last >= first) {
			return byteRange{first, last}, nil
		}
	}
	return byteRange{}, domain.Invalid("Range", "Range must be one byte range, such as bytes=0-8388607 or bytes=8388608-")
}

func (r byteRange) within(size int64) (byteRange, bool) {
	if r.first >= size {
		return byteRange{}, false
	}
	if r.last < 0 || r.last >= size {
		r.last = size - 1
	}
	return r, true
}

func (r byteRange) length() int64 { return r.last - r.first + 1 }

// fromStart reports whether the range starts at the archive's first byte.
func (r byteRange) fromStart() bool { return r.first == int64(len("")) }

func (r byteRange) contentRange(size int64) string {
	return fmt.Sprintf("bytes %d-%d/%d", r.first, r.last, size)
}

func parseContentRange(header string) (byteRange, int64, bool) {
	var r byteRange
	var size int64
	_, err := fmt.Sscanf(header, "bytes %d-%d/%d", &r.first, &r.last, &size)
	ok := err == nil && r.first >= 0 && r.last >= r.first && r.last < size && r.contentRange(size) == header
	return r, size, ok
}
