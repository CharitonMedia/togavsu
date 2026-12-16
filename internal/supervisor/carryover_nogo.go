package supervisor

import (
	"encoding/json"
	"slices"
)

// carryNoGoNeeds ties the rows of a No-Go transaction to its new sealed audit.
// The audit names the exact matter and client contact. Neither a shared contact
// nor a replay response that mentions another record identifies another matter
// as part of this decision.
func carryNoGoNeeds(evals []carryEval) map[*carryEval][]*carryEval {
	var audits []*carryEval
	for i := range evals {
		e := &evals[i]
		it := e.item
		if it.Table == "core.conflict_audit_records" && it.Op == CarryAdded &&
			carryRowVal(it.SavedColumns, it.Saved)("sealed_at") != "" {
			audits = append(audits, e)
		}
	}
	need := map[*carryEval][]*carryEval{}
	if len(audits) == 0 {
		return need
	}
	matters := map[string][]*carryEval{}
	logins := map[string][]*carryEval{}
	for i := range evals {
		e := &evals[i]
		it := e.item
		switch it.Table {
		case "core.matters":
			matters[it.RecordID] = append(matters[it.RecordID], e)
		case "core.practice_records":
			switch it.Kind {
			case "matter":
				matters[it.RecordID] = append(matters[it.RecordID], e)
			case "idem":
				for _, matter := range carryNoGoReplayMatters(it) {
					matters[matter] = append(matters[matter], e)
				}
			}
		case "core.users":
			val := carryRowVal(it.SavedColumns, it.Saved)
			if val("active") != "0" {
				continue
			}
			var roles []string
			if json.Unmarshal([]byte(val("roles")), &roles) == nil && slices.Equal(roles, []string{"client"}) {
				logins[val("contact_id")] = append(logins[val("contact_id")], e)
			}
		}
	}
	for _, audit := range audits {
		it := audit.item
		val := carryRowVal(it.SavedColumns, it.Saved)
		var decision struct {
			Contact string `json:"contact_id"`
			Outcome string `json:"account_lock_outcome"`
		}
		if json.Unmarshal([]byte(val("body")), &decision) != nil {
			continue
		}
		group := append([]*carryEval{audit}, matters[val("matter_id")]...)
		if decision.Outcome == "locked" && decision.Contact != "" {
			group = append(group, logins[decision.Contact]...)
		}
		for _, row := range group {
			for _, other := range group {
				if row != other && !slices.Contains(need[row], other) {
					need[row] = append(need[row], other)
				}
			}
		}
	}
	return need
}

// carryNoGoReplayMatters identifies practice responses whose intake fields were
// cleared. A response created after the backup can already contain the purge.
// Look only at each response object's own id and intake fields.
func carryNoGoReplayMatters(it CarryItem) []string {
	saved, ok := carryReplayResponse(it)
	if !ok {
		return nil
	}
	restored := it
	restored.SavedColumns, restored.Saved = it.RestoredColumns, it.Restored
	before, _ := carryReplayResponse(restored)
	uncleared := map[string]bool{}
	carryNoGoIntake(before, func(id string, cleared bool) {
		uncleared[id] = uncleared[id] || !cleared
	})
	var matters []string
	carryNoGoIntake(saved, func(id string, cleared bool) {
		if cleared && (it.Op == CarryAdded || uncleared[id]) && !slices.Contains(matters, id) {
			matters = append(matters, id)
		}
	})
	return matters
}

func carryNoGoIntake(doc any, visit func(string, bool)) {
	switch v := doc.(type) {
	case []any:
		for _, child := range v {
			carryNoGoIntake(child, visit)
		}
	case map[string]any:
		id, _ := v["id"].(string)
		if id == "" {
			id, _ = v["ID"].(string)
		}
		hasIntake, cleared := false, true
		for _, field := range []string{"IntakeDOB", "OpposingParty", "SituationBrief", "intake_dob", "opposing_party", "situation_brief"} {
			if value, ok := v[field]; ok {
				hasIntake, cleared = true, cleared && value == nil
			}
		}
		for _, field := range []string{"IntakeFlags", "intake_flags"} {
			if value, ok := v[field]; ok {
				flags, array := value.([]any)
				hasIntake, cleared = true, cleared && array && len(flags) == 0
			}
		}
		if id != "" && hasIntake {
			visit(id, cleared)
		}
		for _, child := range v {
			carryNoGoIntake(child, visit)
		}
	}
}

// carryNoGoHistory adds required replay and projection rows before dependency
// checking. A skipped or unready row stays missing so it holds back the bundle.
func carryNoGoHistory(chosen []*carryEval, need map[*carryEval][]*carryEval, seen, skipped, skippedRecords map[string]bool, force bool) []*carryEval {
	for _, e := range chosen {
		for _, row := range need[e] {
			it := row.item
			if !it.History || seen[it.Key] || skipped[it.Key] || skippedRecords[it.RecordID] {
				continue
			}
			if row.status == CarryPending || (force && it.Mirror && row.status == CarryConflict) {
				chosen = append(chosen, row)
				seen[it.Key] = true
			}
		}
	}
	return chosen
}
