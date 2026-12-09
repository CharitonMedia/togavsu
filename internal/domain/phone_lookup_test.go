package domain

import "testing"

// CU3-04: stored numbers in the forms people type match their E.164 form.
func TestNormalizePhoneCU304(t *testing.T) {
	for in, want := range map[string]string{
		"+15555550100":     "+15555550100",
		"(555) 555-0100":   "+15555550100",
		"555.555.0100":     "+15555550100",
		"1 555 555 0100":   "+15555550100",
		"+44 20 7946 0958": "+442079460958",
	} {
		got, ok := NormalizePhone(in)
		if !ok || got != want {
			t.Errorf("NormalizePhone(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "555-0100", "+0123456789", "ext 12", "+1 555 555 0100 x2", "++15555550100"} {
		if got, ok := NormalizePhone(in); ok {
			t.Errorf("NormalizePhone(%q) = %q; want no match", in, got)
		}
	}
	if ValidLookupE164("15555550100") || ValidLookupE164("+1555") || !ValidLookupE164("+15555550100") {
		t.Fatal("ValidLookupE164 accepts only a full E.164 number")
	}
}
