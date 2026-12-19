package portabledocuments

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestImportRejectsClosedShapes(t *testing.T) {
	matter := destID(t, 1)
	other := destID(t, 2)
	staff := domain.Principal{UserID: domain.ID(destID(t, 9)), Roles: []domain.Role{domain.RoleStaff}, Source: domain.SourceUI}
	one := planCase(t, planFile("file-1", "ver-1", "matter-1", "", ""), versionLine("ver-1", "file-1", 1, originalBody, false, false), "", map[string]string{
		"documents/file-1/ver-1/original": originalBody,
	})
	gap := planCase(t, planFile("file-1", "ver-3", "matter-1", "", ""), strings.Join([]string{
		versionLine("ver-1", "file-1", 1, originalBody, false, false),
		versionLine("ver-3", "file-1", 3, secondBody, false, false),
	}, "\n"), "", map[string]string{
		"documents/file-1/ver-1/original": originalBody,
		"documents/file-1/ver-3/original": secondBody,
	})
	notLast := planCase(t, planFile("file-1", "ver-1", "matter-1", "", ""), strings.Join([]string{
		versionLine("ver-1", "file-1", 1, originalBody, false, false),
		versionLine("ver-2", "file-1", 2, secondBody, false, false),
	}, "\n"), "", map[string]string{
		"documents/file-1/ver-1/original": originalBody,
		"documents/file-1/ver-2/original": secondBody,
	})
	numberTwo := planCase(t, planFile("file-1", "ver-2", "matter-1", "", ""), versionLine("ver-2", "file-1", 2, originalBody, false, false), "", map[string]string{
		"documents/file-1/ver-2/original": originalBody,
	})
	held := planCase(t, fileLine("file-1", "ver-1"), versionLine("ver-1", "file-1", 1, originalBody, false, false), "", map[string]string{
		"documents/file-1/ver-1/original": originalBody,
	})
	withContact := planCase(t, planFile("file-1", "ver-1", "matter-1", "contact-1", ""), versionLine("ver-1", "file-1", 1, originalBody, false, false), "", map[string]string{
		"documents/file-1/ver-1/original": originalBody,
	}, "contact-1")
	withRendition := archiveCase{
		completeness: "complete",
		streams: map[string]string{
			"matters":         `{"id":"matter-1"}`,
			"files":           planFile("file-1", "ver-1", "matter-1", "", ""),
			"file_versions":   versionLine("ver-1", "file-1", 1, originalBody, false, false),
			"file_renditions": renditionLine("rend-1", "ver-1", "file-1", renditionBody),
		},
		blobs: map[string]string{
			"documents/file-1/ver-1/original":          originalBody,
			"documents/file-1/ver-1/renditions/rend-1": renditionBody,
		},
	}.build(t)
	mapped := Mappings{Matters: []Mapping{{"matter-1", matter}}}
	review := Review{Confirmed: true, DisplayName: "Letter.pdf", MatterID: matter}
	id := Identity{InstallationID: "install-1", SourceSystem: "synthetic", DatasetID: "dataset-1"}

	cases := []struct {
		name     string
		body     []byte
		mappings Mappings
		review   Review
		identity Identity
		caller   domain.Principal
	}{
		{name: "missing name", body: one, mappings: mapped, review: Review{Confirmed: true, MatterID: matter}, identity: id, caller: staff},
		{name: "unconfirmed", body: one, mappings: mapped, review: Review{DisplayName: "Letter.pdf", MatterID: matter}, identity: id, caller: staff},
		{name: "held", body: held, mappings: mapped, review: review, identity: id, caller: staff},
		{name: "gap", body: gap, mappings: mapped, review: review, identity: id, caller: staff},
		{name: "current not last", body: notLast, mappings: mapped, review: review, identity: id, caller: staff},
		{name: "version two", body: numberTwo, mappings: mapped, review: review, identity: id, caller: staff},
		{name: "two files", body: readyPair(t), mappings: mapped, review: review, identity: id, caller: staff},
		{name: "contradictory mapping", body: one, mappings: Mappings{Matters: []Mapping{{"matter-1", matter}, {"matter-1", other}}}, review: review, identity: id, caller: staff},
		{name: "review mismatch", body: one, mappings: mapped, review: Review{Confirmed: true, DisplayName: "Letter.pdf", MatterID: other}, identity: id, caller: staff},
		{name: "contact", body: withContact, mappings: Mappings{Matters: []Mapping{{"matter-1", matter}}, Contacts: []Mapping{{"contact-1", other}}}, review: review, identity: id, caller: staff},
		{name: "rendition", body: withRendition, mappings: mapped, review: review, identity: id, caller: staff},
		{name: "missing identity", body: one, mappings: mapped, review: review, caller: staff},
		{name: "slash name", body: one, mappings: mapped, review: Review{Confirmed: true, DisplayName: "a/b.pdf", MatterID: matter}, identity: id, caller: staff},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Import(context.Background(), nil, tc.caller, ImportRequest{
				Archive: bytes.NewReader(tc.body), Size: int64(len(tc.body)), Mappings: tc.mappings, Identity: tc.identity, Review: tc.review,
			})
			if !errors.Is(err, ErrRejected) {
				t.Fatalf("err %v", err)
			}
		})
	}

	t.Run("client", func(t *testing.T) {
		client := staff
		client.Roles = []domain.Role{domain.RoleClient}
		_, err := Import(context.Background(), nil, client, ImportRequest{
			Archive: bytes.NewReader(one), Size: int64(len(one)), Mappings: mapped, Identity: id, Review: review,
		})
		if !isForbidden(err) {
			t.Fatalf("err %v", err)
		}
	})
	t.Run("system", func(t *testing.T) {
		system := staff
		system.Source = domain.SourceSystem
		_, err := Import(context.Background(), nil, system, ImportRequest{
			Archive: bytes.NewReader(one), Size: int64(len(one)), Mappings: mapped, Identity: id, Review: review,
		})
		if !isForbidden(err) {
			t.Fatalf("err %v", err)
		}
	})
	t.Run("attorney only", func(t *testing.T) {
		restricted := planCase(t, `{"id":"file-1","current_version":{"entity":"file_versions","id":"ver-1"},"matter":{"entity":"matters","id":"matter-1"},"contact":null,"folder":null,"attorney_only":true}`, versionLine("ver-1", "file-1", 1, originalBody, false, false), "", map[string]string{
			"documents/file-1/ver-1/original": originalBody,
		})
		_, err := Import(context.Background(), nil, staff, ImportRequest{
			Archive: bytes.NewReader(restricted), Size: int64(len(restricted)), Mappings: mapped, Identity: id, Review: review,
		})
		if !errors.Is(err, ErrRejected) {
			t.Fatalf("err %v", err)
		}
	})
	t.Run("module", func(t *testing.T) {
		module := staff
		module.Source = domain.SourceModule
		module.ModuleID = "synthetic-module"
		_, err := Import(context.Background(), nil, module, ImportRequest{
			Archive: bytes.NewReader(one), Size: int64(len(one)), Mappings: mapped, Identity: id, Review: review,
		})
		if !isForbidden(err) {
			t.Fatalf("err %v", err)
		}
	})
}

func TestImportSelectsContiguousHistory(t *testing.T) {
	matter := destID(t, 1)
	body := planCase(t, planFile("file-1", "ver-2", "matter-1", "", ""), strings.Join([]string{
		versionLine("ver-2", "file-1", 2, secondBody, false, false),
		versionLine("ver-1", "file-1", 1, originalBody, false, false),
	}, "\n"), "", map[string]string{
		"documents/file-1/ver-1/original": originalBody,
		"documents/file-1/ver-2/original": secondBody,
	})
	review := Review{Confirmed: true, DisplayName: "Letter.pdf", MatterID: matter}
	handoff, err := Plan(context.Background(), bytes.NewReader(body), int64(len(body)), Mappings{Matters: []Mapping{{"matter-1", matter}}})
	if err != nil {
		t.Fatal(err)
	}
	document, versions, err := selectedOriginals(handoff, review)
	if err != nil {
		t.Fatal(err)
	}
	if document.CurrentVersion != "ver-2" || len(versions) != 2 || versions[0].SourceID != "ver-1" || versions[1].SourceID != "ver-2" {
		t.Fatalf("selected %+v", versions)
	}
	if versions[0].Number != 1 || versions[1].Number != 2 || versions[0].SHA256 != digest(originalBody) || versions[1].SHA256 != digest(secondBody) {
		t.Fatalf("versions %+v", versions)
	}
	if versions[0].MediaType != "application/pdf" || versions[1].SizeBytes != uint64(len(secondBody)) {
		t.Fatalf("metadata %+v", versions)
	}
	prep, err := Prepare(context.Background(), bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	if err := sameHistory(prep, document, versions); err != nil {
		t.Fatal(err)
	}
	one := planCase(t, planFile("file-1", "ver-1", "matter-1", "", ""), versionLine("ver-1", "file-1", 1, originalBody, false, false), "", map[string]string{
		"documents/file-1/ver-1/original": originalBody,
	})
	single, err := Plan(context.Background(), bytes.NewReader(one), int64(len(one)), Mappings{Matters: []Mapping{{"matter-1", matter}}})
	if err != nil {
		t.Fatal(err)
	}
	_, only, err := selectedOriginals(single, review)
	if err != nil || len(only) != 1 || only[0].SourceID != "ver-1" || only[0].Number != 1 {
		t.Fatalf("single %+v %v", only, err)
	}
}

func isForbidden(err error) bool {
	var api *domain.APIError
	return errors.As(err, &api) && api.Code == domain.CodeForbidden
}
