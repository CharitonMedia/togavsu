package doctender

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestReadTextReadsWithoutAModel(t *testing.T) {
	s := &Service{}
	line := "The settlor signs the trust in front of a notary and two witnesses who are of age. "
	for name, data := range map[string][]byte{
		"trust.pdf": textPDF(line, line), "trust.txt": []byte(line), "trust.csv": []byte("who,what\nsettlor,signs"), "trust.html": []byte("<p>The settlor signs</p><script>no()</script>"),
	} {
		text, err := s.ReadText(context.Background(), name, "", data)
		if err != nil || !strings.Contains(text, "settlor") || strings.Contains(text, "no()") {
			t.Errorf("%s: %q, %v", name, text, err)
		}
	}
	if _, err := s.ReadText(context.Background(), "scan.pdf", "", scannedPDF(t, 2)); !errors.Is(err, ErrNoWords) {
		t.Errorf("a scan: %v", err)
	}
	if _, err := s.ReadText(context.Background(), "song.mp3", "audio/mpeg", []byte("ID3")); err == nil || Readable("song.mp3", "audio/mpeg") {
		t.Error("a song was read")
	}
}
