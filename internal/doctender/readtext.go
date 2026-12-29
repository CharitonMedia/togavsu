package doctender

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/files"
)

// ErrNoWords says that a document holds only pictures of its pages.
var ErrNoWords = errors.New("the document has no words to read, only pictures of pages")

var readableKinds = []string{typeText, typeMarkdown, typeHTML, typeWord, typeSheet, typePDF}

// Readable says whether ReadText knows this kind of document.
func Readable(name, mediaType string) bool {
	return slices.Contains(readableKinds, fileKind(name, mediaType))
}

// ReadText reads a document's own words, as Doc Tender reads them, and asks no model for
// anything. Pages that are only pictures are named in the text; a document of nothing else is
// ErrNoWords.
func (s *Service) ReadText(ctx context.Context, name, mediaType string, data []byte) (string, error) {
	w := &work{job: &Job{}, file: files.FileView{Name: name, MediaType: mediaType}, data: data, kind: fileKind(name, mediaType)}
	defer w.cleanup()
	if !Readable(name, mediaType) {
		return "", errors.New("chat does not read this kind of file")
	}
	units, stopped, err := s.plan(ctx, w)
	if err != nil {
		return "", err
	}
	if stopped != nil {
		return "", errors.New(stopped.Detail)
	}
	if w.kind == typePDF {
		return w.pdfWords()
	}
	texts := make([]string, 0, len(units))
	for _, u := range units {
		got, err := u.Run(ctx, false)
		if err != nil {
			return "", err
		}
		texts = append(texts, got.Text)
	}
	text := strings.TrimSpace(strings.Join(texts, "\n\n"))
	if text == "" {
		return "", ErrNoWords
	}
	return text, nil
}

// pdfWords joins the text layers of the pages.
func (w *work) pdfWords() (string, error) {
	var out strings.Builder
	some := false
	for k := range w.pdf.pageCount() {
		layer, err := w.pdf.pageText(k)
		if errors.Is(err, errDecodeLimit) {
			return "", err
		}
		words := strings.TrimSpace(layer)
		if err != nil || words == "" {
			fmt.Fprintf(&out, "[%s is a picture. Its words are not here.]\n\n", pageName(k))
			continue
		}
		some = some || usableLayer(layer)
		fmt.Fprintf(&out, "[%s]\n%s\n\n", pageName(k), words)
	}
	if !some {
		return "", ErrNoWords
	}
	return strings.TrimSpace(out.String()), nil
}
