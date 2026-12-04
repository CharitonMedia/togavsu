package practice

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func purgedIntakeField(field string) bool {
	switch field {
	case "intake_dob", "opposing_party", "situation_brief", "intake_flags":
		return true
	}
	return false
}

// Replay bodies are either domain records (Go field names), API documents, or
// wrappers containing them. Match the matter id before clearing its intake only.
func purgeIntakeDocument(raw []byte, matches func(string) bool) ([]byte, error) {
	var doc any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	changed := false
	var walk func(any)
	walk = func(v any) {
		switch row := v.(type) {
		case map[string]any:
			id, _ := row["id"].(string)
			if id == "" {
				id, _ = row["ID"].(string)
			}
			if id != "" && matches(id) {
				for _, field := range []string{"intake_dob", "opposing_party", "situation_brief", "IntakeDOB", "OpposingParty", "SituationBrief"} {
					if _, ok := row[field]; ok {
						changed = changed || row[field] != nil
						row[field] = nil
					}
				}
				for _, field := range []string{"intake_flags", "IntakeFlags"} {
					if _, ok := row[field]; ok {
						flags, _ := row[field].([]any)
						changed = changed || len(flags) != 0
						row[field] = []any{}
					}
				}
			}
			for _, child := range row {
				walk(child)
			}
		case []any:
			for _, child := range row {
				walk(child)
			}
		}
	}
	walk(doc)
	if !changed {
		return raw, nil
	}
	return json.Marshal(doc)
}

func (m *Memory) purgeIntakeReplays(matter domain.ID) ([]record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var records []record
	for key, rec := range m.idem {
		if rec.Pending {
			continue
		}
		raw, err := purgeIntakeDocument(rec.Body, func(id string) bool { return id == string(matter) })
		if err != nil {
			return nil, err
		}
		if bytes.Equal(raw, rec.Body) {
			continue
		}
		rec.Body = raw
		records = append(records, record{kind: "idem", id: key, body: rec})
	}
	for _, row := range records {
		m.idem[row.id] = row.body.(idemRecord)
	}
	return records, nil
}

func (m *Memory) PurgeIntakeReplays(_ context.Context, matter domain.ID) error {
	_, err := m.purgeIntakeReplays(matter)
	return err
}

// Join the same transaction as the live purge, portal lock and seal. These
// mutable replay documents are not the append-only audit or event ledgers.
func (d *Durable) PurgeIntakeReplays(ctx context.Context, matter domain.ID) error {
	var rows []record
	return d.write(ctx, func() error {
		var err error
		rows, err = d.Memory.purgeIntakeReplays(matter)
		return err
	}, func() []record { return rows }, nil)
}
