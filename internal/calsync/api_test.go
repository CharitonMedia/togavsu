package calsync

import (
	"testing"

	"github.com/CharitonMedia/togavsu/internal/calendar"
)

func TestCalendarAndSyncRequestBodies(t *testing.T) {
	for _, body := range []string{"", " \n\t"} {
		if err := decodeStrict([]byte(body), &struct{}{}); err != nil {
			t.Fatalf("empty sync request: %v", err)
		}
		if calendar.DecodeStrict([]byte(body), &struct{}{}) == nil {
			t.Fatal("calendar accepted an empty body")
		}
	}
	if decodeStrict([]byte(`{"extra":true}`), &struct{}{}) == nil {
		t.Fatal("sync accepted an unknown field")
	}
}
