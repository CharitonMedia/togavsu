package supervisor

import "io"

// Stand-ins for ParseDump and CarryDiff, which carryover_dump.go defines. This file is
// removed when that file is merged.

// ParseDump reads the COPY data and primary keys out of a plain pg_dump.
func ParseDump(r io.Reader, keep func(table string) bool) (CarryData, error) {
	return nil, nil
}

// CarryDiff compares the safety backup's data with the restored data.
func CarryDiff(saved, restored CarryData) []CarryItem {
	return nil
}
