package domain

import (
	"errors"
	"fmt"
	"strings"
)

// MatterNumberParts reads a matter number format (firm.matter_number_format) for
// year: the text before and after the matter's four-digit number. YYYY becomes the
// year and NNNN marks the number; a format without both is refused.
func MatterNumberParts(format string, year int) (head, tail string, err error) {
	if !strings.Contains(format, "YYYY") || !strings.Contains(format, "NNNN") {
		return "", "", errors.New("the format needs YYYY for the year and NNNN for the number, such as YYYY-NNNN")
	}
	before, after, _ := strings.Cut(format, "YYYY")
	head, tail, _ = strings.Cut(before+fmt.Sprintf("%04d", year)+after, "NNNN")
	return head, tail, nil
}
