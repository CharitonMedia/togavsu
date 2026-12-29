package core

import (
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Editing a message and asking for another answer both start a conversation over from one
// message. Nothing is erased: what stood there is marked as replaced, stays readable and in the
// filed transcript, and is never given to a model again.

// replaceFrom marks the message and everything after it as replaced.
func (rec *pasuChatRecord) replaceFrom(id domain.ID, role string, at int64) error {
	from := slices.IndexFunc(rec.Messages, func(m pasuChatMessageRecord) bool { return m.ID == id && m.Role == role })
	if from < none {
		return domain.NotFound("message")
	}
	if rec.Messages[from].replaced() {
		return domain.Conflict("a later version took the place of this message; reload the conversation")
	}
	seq := rec.Messages[from].Seq
	for _, m := range rec.Messages {
		if m.State == "pending" {
			return domain.Conflict("wait for the reply, or stop it first")
		}
	}
	for i := range rec.Messages {
		if m := &rec.Messages[i]; m.Seq >= seq && !m.replaced() {
			m.ReplacedAt = at
		}
	}
	return nil
}

// stepAside marks one failed or stopped reply as replaced. Two retries at once make one reply.
func (rec *pasuChatRecord) stepAside(id domain.ID, at int64) error {
	for i := range rec.Messages {
		if rec.Messages[i].ID != id {
			continue
		}
		if rec.Messages[i].replaced() {
			return domain.Conflict("this reply is already being asked for again")
		}
		rec.Messages[i].ReplacedAt = at
		return nil
	}
	return domain.NotFound("message")
}

// pasuChatRetryPick reads the model that a retry asks for. A retry with no body has none.
func pasuChatRetryPick(r *http.Request) (*pasuChatSendInput, error) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, int64(domain.PasuChatTextMaxChars)))
	if err != nil {
		return nil, domain.Invalid("body", "the request did not arrive whole")
	}
	if strings.TrimSpace(string(raw)) == "" {
		return nil, nil
	}
	var in struct {
		ConnectionID       string `json:"connection_id"`
		ConnectionRevision int64  `json:"connection_revision"`
		Model              string `json:"model"`
		Effort             string `json:"effort"`
	}
	if _, err := decodePasuObject(raw, &in); err != nil {
		return nil, err
	}
	if in.ConnectionID == "" || in.Model == "" || in.ConnectionRevision <= int64(none) {
		return nil, domain.Invalid("model", "choose an approved model")
	}
	return &pasuChatSendInput{ConnectionID: in.ConnectionID, ConnectionRevision: in.ConnectionRevision, Model: in.Model, Effort: in.Effort}, nil
}
