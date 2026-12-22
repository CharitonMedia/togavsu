package core

import (
	"net/http"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestPasuChatFilingRequiresReadAndFileWrite(t *testing.T) {
	for _, tc := range []struct {
		name   string
		scopes []string
		ok     bool
	}{
		{"chat write only", []string{"pasu_chat:write"}, false},
		{"chat and file write only", []string{"pasu_chat:write", "files:write"}, false},
		{"chat write and read only", []string{"pasu_chat:write", "pasu_chat:read"}, false},
		{"both operations permitted", []string{"pasu_chat:read", "pasu_chat:write", "files:write"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if ok := pasuChatFilingScopes(domain.Principal{Source: domain.SourceAPIToken, Scopes: tc.scopes}) == nil; ok != tc.ok {
				t.Fatalf("access granted = %v, want %v", ok, tc.ok)
			}
		})
	}
}

func TestPasuChatFilingIdentityTracksTranscriptAndFolder(t *testing.T) {
	folder := domain.ID("selected-folder")
	if pasuChatDestinationID(&folder, "other-folder") || pasuChatDestinationID(nil, folder) || !pasuChatDestinationID(&folder, folder) {
		t.Fatal("a moved or differently filed transcript matched the selected folder")
	}
	record := pasuChatRecord{ID: "test-conversation", CreatedAt: 100, UpdatedAt: 200}
	messages := []pasuChatMessageView{{Role: "user", Body: "first", State: "complete"}}
	first := pasuChatTranscript(record, messages)
	record.DraftText = "unpublished"
	record.Visibility = "shared"
	record.UpdatedAt = 300
	if pasuChatTranscript(record, messages) != first {
		t.Fatal("draft or visibility altered the filed transcript")
	}
	messages[0].Body = "changed"
	if pasuChatTranscript(record, messages) == first {
		t.Fatal("changed message did not change the transcript")
	}
}

func TestPGPasuChatFilesIntoSelectedMatterFolder(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	matter, _ := d.matter("Synthetic chat filing", "", nil)
	folders := items(t, d.staff.must(http.StatusOK, "GET", "/api/v1/folders?matter_id="+matter, nil))
	if len(folders) == 0 {
		t.Fatal("expected default folders for a new synthetic matter")
	}
	folder := str(t, folders[len(folders)-1], "id")
	const convs = "/api/v1/pasu/chat/conversations"
	created := d.staff.must(http.StatusCreated, "POST", convs, map[string]any{"matter_id": matter}).json
	id := str(t, created, "id")
	thread := convs + "/" + id
	d.staff.must(http.StatusOK, "PATCH", thread, map[string]any{"version": created["version"], "draft_text": "Synthetic unsent draft"})
	reopened := d.staff.must(http.StatusOK, "GET", thread, nil).json
	if reopened["draft"].(map[string]any)["text"] != "Synthetic unsent draft" {
		t.Fatal("saved draft did not reopen")
	}
	d.admin.must(http.StatusNotFound, "GET", thread, nil)
	dest := map[string]any{"destination": "matter", "matter_id": matter, "folder_id": folder}
	first := d.staff.must(http.StatusOK, "POST", thread+"/filing", dest).json
	filing := first["filing"].(map[string]any)
	file := str(t, filing, "file_id")
	placed := d.staff.must(http.StatusOK, "GET", "/api/v1/files/"+file, nil).json
	if placed["folder_id"] != folder || placed["matter_id"] != matter || placed["shared_with_client"] == true {
		t.Fatalf("file was not private and in the selected folder: %v", placed)
	}
	current := d.staff.must(http.StatusOK, "GET", thread, nil).json
	d.staff.must(http.StatusOK, "PATCH", thread, map[string]any{"version": current["version"], "draft_text": "Edited only the draft"})
	repeat := d.staff.must(http.StatusOK, "POST", thread+"/filing", dest).json
	same := repeat["filing"].(map[string]any)
	if repeat["created"] != false || same["file_id"] != file || same["version_id"] != filing["version_id"] {
		t.Fatalf("repeat filing created a new file or version: %v", repeat)
	}
}
