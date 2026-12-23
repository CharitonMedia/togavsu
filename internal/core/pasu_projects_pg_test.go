package core

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// pasu_projects_pg_test.go is the PASU-10 focused two-user synthetic Postgres
// acceptance suite covering COLLAB-01, COLLAB-02, and COLLAB-04A.

func pasuProjectUploadVersion(t *testing.T, c *client, matterID, fileID, name string, data []byte) string {
	t.Helper()
	up := c.must(http.StatusCreated, "POST", "/api/v1/file-uploads", map[string]any{
		"file_name": name, "matter_id": matterID, "size_bytes": len(data), "media_type": "text/plain",
	}).json
	upID := str(t, up, "id")
	r := c.raw("PUT", "/api/v1/file-uploads/"+upID, data, "Content-Type", "application/octet-stream",
		"Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(data)-1, len(data)))
	if r.code != http.StatusOK {
		t.Fatalf("upload version chunk: %d %s", r.code, r.body)
	}
	c.must(http.StatusOK, "POST", "/api/v1/file-uploads/"+upID+"/complete", map[string]any{})
	ver := c.must(http.StatusCreated, "POST", "/api/v1/files/"+fileID+"/versions", map[string]any{"upload_id": upID}).json
	return str(t, ver, "id")
}

func pasuProjectUploadLibraryFile(t *testing.T, c *client, name string, data []byte) map[string]any {
	t.Helper()
	up := c.must(http.StatusCreated, "POST", "/api/v1/file-uploads", map[string]any{
		"file_name": name, "size_bytes": len(data), "media_type": "text/plain",
	}).json
	upID := str(t, up, "id")
	r := c.raw("PUT", "/api/v1/file-uploads/"+upID, data, "Content-Type", "application/octet-stream",
		"Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(data)-1, len(data)))
	if r.code != http.StatusOK {
		t.Fatalf("upload library chunk: %d %s", r.code, r.body)
	}
	c.must(http.StatusOK, "POST", "/api/v1/file-uploads/"+upID+"/complete", map[string]any{})
	return c.must(http.StatusCreated, "POST", "/api/v1/files", map[string]any{"upload_id": upID, "library": true}).json
}

func TestPGPasu10SharedMatterAndOfficeWorkspacePersistence(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	peer, peerID := enrollUser(t, d.app, d.srv.URL, d.admin, "Synthetic Collab Peer", "collab-peer@firm.example", domain.RoleStaff)

	matter, _ := d.matter("Synthetic Multi-Entity Matter", "client@firm.example", nil)
	folders := items(t, d.staff.must(http.StatusOK, "GET", "/api/v1/folders?matter_id="+matter, nil))
	if len(folders) < 2 {
		t.Fatalf("expected default folders on matter, got %d", len(folders))
	}
	folderA := str(t, folders[0], "id")
	folderB := str(t, folders[1], "id")

	// Staff A creates the firm-owned matter workspace with initial instructions.
	proj := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/projects", map[string]any{
		"scope_kind":   "matter",
		"matter_id":    matter,
		"title":        "Synthetic Multi-Entity Workspace",
		"description":  "Canonical shared engagement workspace for two entities.",
		"instructions": "Initial shared instruction: track Entity Alpha and Entity Beta filings separately.",
	}).json
	projID := str(t, proj, "id")
	projPath := "/api/v1/pasu/projects/" + projID
	if proj["scope_kind"] != "matter" || num(t, proj, "version") != 1 || num(t, proj, "instruction_revision") != 1 {
		t.Fatalf("unexpected initial project: %v", proj)
	}

	// Second active workspace for the same matter conflicts so staff never fork duplicate matter workspaces.
	d.staff.must(http.StatusConflict, "POST", "/api/v1/pasu/projects", map[string]any{
		"scope_kind": "matter", "matter_id": matter, "title": "Duplicate Matter Workspace",
	})

	// Staff A organizes Entity Alpha with its native folder and links native Document A (v1).
	afterEntityA := d.staff.must(http.StatusCreated, "POST", projPath+"/entities", map[string]any{
		"version": 1, "name": "Entity Alpha LLC", "folder_id": folderA, "notes": "Primary operating entity.",
	}).json
	entityAlphaID := str(t, afterEntityA["entity_groups"].([]any)[0].(map[string]any), "id")

	docA := d.upload(d.staff, matter, "alpha-operating-agreement.txt", "text/plain", []byte("Alpha v1 synthetic agreement"), nil)
	docAID := str(t, docA, "id")
	docAV1 := str(t, docA, "current_version_id")
	afterDocA := d.staff.must(http.StatusCreated, "POST", projPath+"/sources", map[string]any{
		"version":         num(t, afterEntityA, "version"),
		"file_id":         docAID,
		"version_id":      docAV1,
		"entity_group_id": entityAlphaID,
		"note":            "Pinned initial Alpha agreement",
	}).json

	// Staff B opens the exact same workspace, sees Document A + author + instruction revision 1,
	// adds Entity Beta, saves Document A v2 + Document B, and updates shared instructions.
	peerView := peer.must(http.StatusOK, "GET", projPath, nil).json
	if str(t, peerView, "id") != projID || num(t, peerView, "instruction_revision") != 1 || str(t, peerView, "instruction_updated_by") != d.staffID {
		t.Fatalf("peer did not see identical matter workspace: %v", peerView)
	}
	peerSources := peerView["sources"].([]any)
	if len(peerSources) != 1 || str(t, peerSources[0].(map[string]any), "version_id") != docAV1 || str(t, peerSources[0].(map[string]any), "selected_by") != d.staffID {
		t.Fatalf("peer did not see Staff A source reference and author: %v", peerSources)
	}

	afterEntityB := peer.must(http.StatusCreated, "POST", projPath+"/entities", map[string]any{
		"version": num(t, afterDocA, "version"), "name": "Entity Beta Holdings", "folder_id": folderB, "notes": "Holding subsidiary.",
	}).json
	entityBetaID := str(t, afterEntityB["entity_groups"].([]any)[1].(map[string]any), "id")

	docAV2 := pasuProjectUploadVersion(t, peer, matter, docAID, "alpha-operating-agreement.txt", []byte("Alpha v2 amended synthetic agreement"))
	afterDocAV2 := peer.must(http.StatusOK, "POST", projPath+"/sources", map[string]any{
		"version":    num(t, afterEntityB, "version"),
		"file_id":    docAID,
		"version_id": docAV2,
		"note":       "Updated to amended v2",
	}).json

	docB := d.upload(peer, matter, "beta-charter.txt", "text/plain", []byte("Beta synthetic charter"), nil)
	docBID := str(t, docB, "id")
	docBV1 := str(t, docB, "current_version_id")
	afterDocB := peer.must(http.StatusCreated, "POST", projPath+"/sources", map[string]any{
		"version":         num(t, afterDocAV2, "version"),
		"file_id":         docBID,
		"version_id":      docBV1,
		"entity_group_id": entityBetaID,
		"note":            "Added Beta charter",
	}).json

	afterInst2 := peer.must(http.StatusOK, "PATCH", projPath, map[string]any{
		"version":          num(t, afterDocB, "version"),
		"instructions":     "Updated shared instruction: use Alpha v2 and Beta charter v1 for closing checklist.",
		"instruction_note": "Incorporated Beta charter and Alpha v2",
	}).json
	if num(t, afterInst2, "instruction_revision") != 2 || str(t, afterInst2, "instruction_updated_by") != string(peerID) {
		t.Fatalf("instruction update did not advance revision/author: %v", afterInst2)
	}

	// Both users read identical current references, authors, source version histories, and instruction history.
	for name, who := range map[string]*client{"staff": d.staff, "peer": peer} {
		view := who.must(http.StatusOK, "GET", projPath, nil).json
		hist := view["instruction_history"].([]any)
		if len(hist) != 2 || str(t, hist[0].(map[string]any), "updated_by") != d.staffID || str(t, hist[1].(map[string]any), "updated_by") != string(peerID) {
			t.Fatalf("%s instruction history mismatch: %v", name, hist)
		}
		srcs := view["sources"].([]any)
		if len(srcs) != 2 {
			t.Fatalf("%s expected 2 sources without duplicates, got %d", name, len(srcs))
		}
		s0 := srcs[0].(map[string]any)
		s0Hist := s0["history"].([]any)
		if str(t, s0, "file_id") != docAID || str(t, s0, "version_id") != docAV2 || len(s0Hist) != 2 ||
			str(t, s0Hist[0].(map[string]any), "version_id") != docAV1 || str(t, s0Hist[1].(map[string]any), "version_id") != docAV2 ||
			str(t, s0, "selected_by") != d.staffID || str(t, s0, "updated_by") != string(peerID) {
			t.Fatalf("%s source A version history/authors mismatch: %v", name, s0)
		}
	}

	// Exercise general office workspace scope with a native firm library file.
	office := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/projects", map[string]any{
		"scope_kind":   "office",
		"title":        "Firm Intake SOP Workspace",
		"instructions": "Keep firm intake templates aligned across practice groups.",
	}).json
	officeID := str(t, office, "id")
	libFile := pasuProjectUploadLibraryFile(t, d.staff, "intake-sop.txt", []byte("Synthetic office SOP v1"))
	d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/projects/"+officeID+"/sources", map[string]any{
		"version": 1, "file_id": str(t, libFile, "id"), "note": "Canonical office SOP",
	})

	// Restart core and verify both matter and office project contexts persist intact.
	d.restart()
	reloadedMatter := d.staff.must(http.StatusOK, "GET", projPath, nil).json
	if num(t, reloadedMatter, "instruction_revision") != 2 || len(reloadedMatter["sources"].([]any)) != 2 || len(reloadedMatter["entity_groups"].([]any)) != 2 {
		t.Fatalf("matter workspace context did not persist across restart: %v", reloadedMatter)
	}
	reloadedOffice := peer.must(http.StatusOK, "GET", "/api/v1/pasu/projects/"+officeID, nil).json
	if reloadedOffice["scope_kind"] != "office" || len(reloadedOffice["sources"].([]any)) != 1 {
		t.Fatalf("office workspace context did not persist across restart: %v", reloadedOffice)
	}
}

func TestPGPasu10SharedConversationCanonicalTaskHandoffAndPrivateIsolation(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	peer, peerID := enrollUser(t, d.app, d.srv.URL, d.admin, "Synthetic Handoff Peer", "handoff-peer@firm.example", domain.RoleStaff)

	matter, _ := d.matter("Synthetic Shared Handoff Matter", "", nil)
	doc := d.upload(d.staff, matter, "closing-memo.txt", "text/plain", []byte("Synthetic closing memo v1"), nil)
	docID := str(t, doc, "id")
	docV1 := str(t, doc, "current_version_id")

	// Staff A also owns an unrelated private Pasu chat conversation that must stay strictly isolated.
	privChat := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/chat/conversations", map[string]any{"matter_id": matter}).json
	privChatID := str(t, privChat, "id")
	d.staff.must(http.StatusOK, "PATCH", "/api/v1/pasu/chat/conversations/"+privChatID, map[string]any{
		"version": privChat["version"], "draft_text": "PRIVATE_UNRELATED_SCRATCHPAD_SECRET",
	})

	proj := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/projects", map[string]any{
		"scope_kind":   "matter",
		"matter_id":    matter,
		"title":        "Shared Handoff Workspace",
		"instructions": "Cite closing-memo.txt v1 on all closing tasks.",
	}).json
	projID := str(t, proj, "id")
	projPath := "/api/v1/pasu/projects/" + projID

	withSrc := d.staff.must(http.StatusCreated, "POST", projPath+"/sources", map[string]any{
		"version": 1, "file_id": docID, "version_id": docV1, "note": "Shared closing memo",
	}).json
	srcID := str(t, withSrc["sources"].([]any)[0].(map[string]any), "id")

	// Staff A creates one canonical task inside the shared project pinned to the shared source version.
	createdTask := d.staff.must(http.StatusCreated, "POST", projPath+"/tasks", map[string]any{
		"version":     num(t, withSrc, "version"),
		"title":       "Verify closing schedule against memo",
		"assignee_id": d.staffID,
		"priority":    "high",
		"source_id":   srcID,
	}).json
	taskID := str(t, createdTask["task"].(map[string]any), "id")

	// Staff A contributes to the shared project conversation and hands off the canonical task to Staff B.
	msg1 := d.staff.must(http.StatusCreated, "POST", projPath+"/messages", map[string]any{
		"body": "Pinned closing-memo.txt v1 and opened closing verification task.", "source_ids": []string{srcID}, "task_id": taskID,
	}).json
	if str(t, msg1, "author_id") != d.staffID || num(t, msg1, "instruction_revision") != 1 {
		t.Fatalf("unexpected project message 1: %v", msg1)
	}
	handoff1 := d.staff.must(http.StatusCreated, "POST", projPath+"/tasks/"+taskID+"/handoff", map[string]any{
		"recipient_id": string(peerID), "request_key": "pasu10-handoff-1",
	}).json
	// Idempotent handoff replay returns 200 and the exact same inbox receipt.
	handoffReplay := d.staff.must(http.StatusOK, "POST", projPath+"/tasks/"+taskID+"/handoff", map[string]any{
		"recipient_id": string(peerID), "request_key": "pasu10-handoff-1",
	}).json
	receiptID := str(t, handoff1, "id")
	if str(t, handoffReplay, "id") != receiptID {
		t.Fatalf("handoff replay created duplicate receipt: %v vs %v", handoff1, handoffReplay)
	}

	// Recipient's Inbox is independent (sender does not see it); accepting moves the single canonical task to peer's My Board.
	if strings.Contains(d.staff.must(http.StatusOK, "GET", "/pasu?view=inbox", nil).body, receiptID) {
		t.Fatal("sender saw recipient's private inbox receipt")
	}
	peerInbox := items(t, peer.must(http.StatusOK, "GET", pasuInboxPath, nil))
	if len(peerInbox) != 1 || str(t, peerInbox[0], "id") != receiptID || str(t, peerInbox[0], "task_id") != taskID {
		t.Fatalf("recipient inbox missing canonical handoff: %v", peerInbox)
	}
	boardForm(t, peer, "accept", "inbox", url.Values{"inbox_id": {receiptID}, "version": {"2"}})

	// My Board remains independent per user while pointing to the single canonical task.
	if !strings.Contains(peer.must(http.StatusOK, "GET", "/pasu?view=my", nil).body, `data-task-id="`+taskID+`"`) {
		t.Fatal("accepted canonical task did not appear on recipient My Board")
	}
	if strings.Contains(d.staff.must(http.StatusOK, "GET", "/pasu?view=my", nil).body, `data-task-id="`+taskID+`"`) {
		t.Fatal("handed-off task remained on sender My Board")
	}

	// Recipient continues from the shared project conversation and shared source without duplicating sources/tasks or seeing private chat.
	peer.must(http.StatusCreated, "POST", projPath+"/messages", map[string]any{
		"body": "Accepted handoff and continuing review from closing-memo.txt v1.", "source_ids": []string{srcID}, "task_id": taskID,
	})
	page1 := peer.must(http.StatusOK, "GET", projPath+"/messages?limit=1", nil).json
	nextCursor := str(t, page1["page"].(map[string]any), "next_cursor")
	page2 := peer.must(http.StatusOK, "GET", projPath+"/messages?limit=1&cursor="+nextCursor, nil).json
	if len(page1["messages"].([]any)) != 1 || len(page2["messages"].([]any)) != 1 {
		t.Fatalf("unexpected paginated project messages: %v / %v", page1, page2)
	}

	peerProjRaw := peer.must(http.StatusOK, "GET", projPath, nil).body
	if strings.Contains(peerProjRaw, privChatID) || strings.Contains(peerProjRaw, "PRIVATE_UNRELATED_SCRATCHPAD_SECRET") {
		t.Fatal("shared project leaked unrelated private chat conversation")
	}
	peer.must(http.StatusNotFound, "GET", "/api/v1/pasu/chat/conversations/"+privChatID, nil)

	if n := d.count(`SELECT count(*) FROM pasu_tasks WHERE id=$1`, taskID); n != 1 {
		t.Fatalf("expected exactly 1 canonical task row, got %d", n)
	}
}

func TestPGPasu10ConcurrencyAuditRelatedMattersAndNegativeAuth(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	peer, peerID := enrollUser(t, d.app, d.srv.URL, d.admin, "Synthetic Auth Peer", "auth-peer@firm.example", domain.RoleStaff)
	clientUser, _ := enrollUser(t, d.app, d.srv.URL, d.admin, "Synthetic Client", "pasu-client@example.test", domain.RoleClient)

	matterA, _ := d.matter("Synthetic Primary Matter A", "", nil)
	matterB, _ := d.matter("Synthetic Related Matter B", "", nil)
	fileA := d.upload(d.staff, matterA, "matter-a-doc.txt", "text/plain", []byte("Matter A synthetic doc"), nil)
	fileB := d.upload(d.staff, matterB, "matter-b-doc.txt", "text/plain", []byte("Matter B synthetic doc"), nil)
	attyOnly := d.upload(d.atty, matterA, "attorney-strategy.txt", "text/plain", []byte("Attorney-only strategy"), map[string]any{"attorney_only": true})
	foldersB := items(t, d.staff.must(http.StatusOK, "GET", "/api/v1/folders?matter_id="+matterB, nil))
	folderB := str(t, foldersB[0], "id")

	proj := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/projects", map[string]any{
		"scope_kind": "matter", "matter_id": matterA, "title": "Primary Matter A Workspace", "instructions": "v1",
	}).json
	projID := str(t, proj, "id")
	projPath := "/api/v1/pasu/projects/" + projID

	// Optimistic concurrency protection: simultaneous stale writes conflict with 409 without silent overwrite.
	updated := d.staff.must(http.StatusOK, "PATCH", projPath, map[string]any{
		"version": 1, "instructions": "Staff A authoritative revision 2", "instruction_note": "staff A edit",
	}).json
	if num(t, updated, "version") != 2 {
		t.Fatalf("expected version 2 after update, got %v", updated["version"])
	}
	peer.must(http.StatusConflict, "PATCH", projPath, map[string]any{
		"version": 1, "instructions": "Peer stale overwrite attempt",
	})
	peer.must(http.StatusConflict, "POST", projPath+"/sources", map[string]any{
		"version": 1, "file_id": str(t, fileA, "id"),
	})
	peer.must(http.StatusConflict, "POST", projPath+"/entities", map[string]any{
		"version": 1, "name": "Stale Entity",
	})
	if got := peer.must(http.StatusOK, "GET", projPath, nil).json; got["instructions"] != "Staff A authoritative revision 2" {
		t.Fatalf("stale write silently overwrote instructions: %v", got)
	}

	// Cross-matter denial: unlinked Matter B file and folder are refused; Matter A file refused in office workspace.
	peer.must(http.StatusForbidden, "POST", projPath+"/sources", map[string]any{
		"version": 2, "file_id": str(t, fileB, "id"),
	})
	peer.must(http.StatusNotFound, "POST", projPath+"/entities", map[string]any{
		"version": 2, "name": "Cross-Matter Folder Attempt", "folder_id": folderB,
	})
	office := d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/projects", map[string]any{
		"scope_kind": "office", "title": "General Office Workspace",
	}).json
	d.staff.must(http.StatusForbidden, "POST", "/api/v1/pasu/projects/"+str(t, office, "id")+"/sources", map[string]any{
		"version": 1, "file_id": str(t, fileA, "id"),
	})

	// Explicit authorized related-matter link permits attaching Matter B document; unlinking revokes access & visibility.
	linkedRel := peer.must(http.StatusCreated, "POST", projPath+"/related-matters", map[string]any{
		"version": 2, "matter_id": matterB, "reason": "Companion corporate restructuring matter",
	}).json
	withFileB := peer.must(http.StatusCreated, "POST", projPath+"/sources", map[string]any{
		"version": num(t, linkedRel, "version"), "file_id": str(t, fileB, "id"), "note": "Linked related-matter exhibit",
	}).json
	if len(withFileB["sources"].([]any)) != 1 {
		t.Fatalf("expected related-matter source to attach after explicit link: %v", withFileB)
	}
	unlinked := peer.must(http.StatusOK, "DELETE", fmt.Sprintf("%s/related-matters/%s?version=%d", projPath, matterB, num(t, withFileB, "version")), nil).json
	if len(unlinked["sources"].([]any)) != 0 {
		t.Fatalf("unlinked related-matter source remained visible on live revalidation: %v", unlinked["sources"])
	}
	peer.must(http.StatusForbidden, "POST", projPath+"/sources", map[string]any{
		"version": num(t, unlinked, "version"), "file_id": str(t, fileB, "id"),
	})

	// Main's staff-full-access rule permits signed-in staff to attach and read
	// attorney-only matter documents, while a token without files:read is
	// denied source attachment and sees no source metadata on live revalidation.
	noFileReadTok := d.token(map[string]any{"name": "pasu-projects-no-files", "scopes": []string{"pasu_projects:read", "pasu_projects:write"}})
	noFileReadTok.must(http.StatusForbidden, "POST", projPath+"/sources", map[string]any{
		"version": num(t, unlinked, "version"), "file_id": str(t, attyOnly, "id"),
	})
	attyAttached := d.atty.must(http.StatusCreated, "POST", projPath+"/sources", map[string]any{
		"version": num(t, unlinked, "version"), "file_id": str(t, attyOnly, "id"), "note": "Attorney work product",
	}).json
	if len(attyAttached["sources"].([]any)) != 1 {
		t.Fatalf("attorney did not see own attached attorney-only source: %v", attyAttached["sources"])
	}
	staffAfterAtty := d.staff.must(http.StatusOK, "GET", projPath, nil).json
	if len(staffAfterAtty["sources"].([]any)) != 1 {
		t.Fatalf("signed-in staff did not see readable matter source under FirmPerson policy: %v", staffAfterAtty["sources"])
	}
	noFileReadAfter := noFileReadTok.must(http.StatusOK, "GET", projPath, nil).json
	if len(noFileReadAfter["sources"].([]any)) != 0 {
		t.Fatalf("token without files:read saw project source metadata: %v", noFileReadAfter["sources"])
	}

	// Client and accountant roles are denied across every project surface.
	for name, denied := range map[string]*client{"accountant": d.acct, "client": clientUser} {
		denied.must(http.StatusForbidden, "GET", "/api/v1/pasu/projects", nil)
		denied.must(http.StatusForbidden, "GET", projPath, nil)
		denied.must(http.StatusForbidden, "POST", "/api/v1/pasu/projects", map[string]any{"scope_kind": "office", "title": "Denied " + name})
		denied.must(http.StatusForbidden, "PATCH", projPath, map[string]any{"version": num(t, attyAttached, "version"), "title": "Denied"})
		denied.must(http.StatusForbidden, "POST", projPath+"/messages", map[string]any{"body": "Denied"})
	}

	// API token scope boundary: read-only token reads project, denied on writes.
	readTok := d.token(map[string]any{"name": "pasu-projects-ro", "scopes": []string{"pasu_projects:read"}})
	readTok.must(http.StatusOK, "GET", projPath, nil)
	readTok.must(http.StatusForbidden, "PATCH", projPath, map[string]any{"version": num(t, attyAttached, "version"), "title": "Read-only token write"})

	// Audit ledger carries actor-attributed records for both Staff A and Peer B.
	if n := d.count(`SELECT count(*) FROM core.audit_log WHERE entity='pasu_project' AND entity_id=$1 AND actor_id=$2`, projID, d.staffID); n < 2 {
		t.Fatalf("missing staff A audit rows for pasu_project: %d", n)
	}
	if n := d.count(`SELECT count(*) FROM core.audit_log WHERE entity='pasu_project' AND entity_id=$1 AND actor_id=$2`, projID, string(peerID)); n < 3 {
		t.Fatalf("missing peer B audit rows for pasu_project: %d", n)
	}
}
