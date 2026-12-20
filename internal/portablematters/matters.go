// Package portablematters creates the Togavsu matters a migration's staged
// source matters need, and links each one to its source matter in the same
// transaction.
//
// A staged matter is keyed by its stable source id under one verified source
// (installation, source system, dataset), such as a MyCase
// "matters:<MyCase ID>". That key is the idempotency and provenance key: a
// source matter with a stored link in portable_matter_mapping is left
// unchanged across installation namespaces in the same database. A new
// matter and its link commit
// together or not at all. No matter is matched or linked by name or title.
//
// A matter is created through the practice service's CreateMatter with the
// staged title as its name and the Togavsu practice area whose configured
// name is exactly the staged source label. Nothing else is set: the status is
// the service default, and no client, party, date, attorney, custom value,
// or access grant is added. A staged matter with no title, no
// practice area, a label no active practice area carries exactly, a label two
// practice areas carry, or a field the practice service requires that the
// source does not supply, is reported with a fixed reason and not created.
// Unmatched labels are listed once each; nothing is guessed.
package portablematters

import (
	"context"
	"errors"
	"sort"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/portabledocuments"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// Reasons a staged matter was not created.
const (
	// TitleUnavailable means the source staged no title.
	TitleUnavailable = "title_unavailable"
	// PracticeAreaUnavailable means the source staged no practice area.
	PracticeAreaUnavailable = "practice_area_unavailable"
	// PracticeAreaUnmapped means no Togavsu practice area is named exactly
	// as the source label.
	PracticeAreaUnmapped = "practice_area_unmapped"
	// PracticeAreaAmbiguous means more than one Togavsu practice area is
	// named exactly as the source label.
	PracticeAreaAmbiguous = "practice_area_ambiguous"
	// PracticeAreaInactive means the one practice area with that name is
	// inactive, and the practice service opens no matter in it.
	PracticeAreaInactive = "practice_area_inactive"
	// MatterRejected means the practice service refused the matter, for
	// example a custom field the practice area requires that the source does
	// not supply. No value is invented for it.
	MatterRejected = "matter_rejected"
	// SourceIDUnusable means the source matter id cannot key a stored link,
	// so a matter created for it could not be found again.
	SourceIDUnusable = "source_id_unusable"
)

// one is the single exact practice-area match a staged label needs. It is a
// matching rule, not a firm setting.
const one = len([1]struct{}{})

// ErrUnavailable means a dependency is missing or the caller is not an
// acting user the migration keeps.
var ErrUnavailable = errors.New("portable matter creation is unavailable")

// Request is one verified source and the matters its archive staged.
type Request struct {
	Source  files.PortableSource
	Matters []portabledocuments.StagedMatter
	// Excluded lists source matters this run must neither create nor count,
	// such as those whose requested link to an existing matter was refused.
	// They are reported by the caller, and a later run creates or links them.
	Excluded []string
}

// Created is a source matter and the new Togavsu matter it is linked to.
type Created struct {
	SourceMatterID string
	MatterID       domain.ID
}

// Problem is a source matter that was not created, with a fixed reason.
type Problem struct {
	SourceMatterID string
	Reason         string
}

// Outcome reports one run. AlreadyLinked counts source matters whose stored
// link was kept unchanged. UnmappedAreas lists, sorted and once each, the
// source practice area labels no Togavsu practice area carries exactly.
type Outcome struct {
	Created       []Created
	AlreadyLinked int
	NotCreated    []Problem
	UnmappedAreas []string
}

// Service creates and links migrated matters.
type Service struct {
	store    *practice.Durable
	practice *practice.Service
	files    *files.Service
}

// New requires the durable practice store, the practice service it backs,
// and the file service on the same database.
func New(store *practice.Durable, svc *practice.Service, documents *files.Service) (*Service, error) {
	if store == nil || store.Pool() == nil || svc == nil || documents == nil {
		return nil, ErrUnavailable
	}
	return &Service{store: store, practice: svc, files: documents}, nil
}

// rejected carries the source matter the practice service refused, so the
// batch is rolled back and run again without it.
type rejected struct {
	sourceID string
}

func (r rejected) Error() string { return "portable matter rejected" }

// Create creates and links every staged matter of req that has no stored
// link. The whole batch is one practice transaction: each matter row and its
// link are written together, after the stored links are read again inside
// that transaction. When the practice service refuses one matter, the batch
// rolls back, that matter is reported, and the batch runs again without it,
// so a refusal never leaves a matter without its link. Any other failure
// creates nothing and is returned.
//
// ponytail: practice areas match by exact configured name only, and each
// refusal reruns the batch. Upgrade path and trigger are in PONYTAIL-DEBT.md
// under Practice ceilings: more than a handful of unmatched labels, or more
// than ten refused matters in one run.
func (s *Service) Create(ctx context.Context, p domain.Principal, req Request) (Outcome, error) {
	if s == nil {
		return Outcome{}, ErrUnavailable
	}
	if err := ctx.Err(); err != nil {
		return Outcome{}, err
	}
	if p.UserID.IsZero() || p.UserID == domain.SystemUserID || p.ModuleID != "" || p.PublicWorkflowID != "" {
		return Outcome{}, ErrUnavailable
	}
	if len(req.Matters) == 0 {
		return Outcome{Created: []Created{}, NotCreated: []Problem{}, UnmappedAreas: []string{}}, nil
	}
	refused := map[string]struct{}{}
	excluded := make(map[string]struct{}, len(req.Excluded))
	for _, id := range req.Excluded {
		excluded[id] = struct{}{}
	}
	kept := make([]portabledocuments.StagedMatter, 0, len(req.Matters))
	for _, staged := range req.Matters {
		if _, skip := excluded[staged.SourceID]; !skip {
			kept = append(kept, staged)
		}
	}
	req.Matters = kept
	if len(req.Matters) == 0 {
		return Outcome{Created: []Created{}, NotCreated: []Problem{}, UnmappedAreas: []string{}}, nil
	}
	for {
		out, err := s.attempt(ctx, p, req, refused)
		var r rejected
		if errors.As(err, &r) {
			refused[r.sourceID] = struct{}{}
			continue
		}
		if err != nil {
			return Outcome{}, err
		}
		return out, nil
	}
}

func (s *Service) attempt(ctx context.Context, p domain.Principal, req Request, refused map[string]struct{}) (Outcome, error) {
	var out Outcome
	err := s.store.Transact(ctx, s.practice, func(ctx context.Context, local *practice.Service) error {
		out = Outcome{Created: []Created{}, NotCreated: []Problem{}, UnmappedAreas: []string{}}
		stored, err := s.files.PortableMatterMappings(ctx, req.Source)
		if err != nil {
			return err
		}
		linked := make(map[string]struct{}, len(stored))
		for _, row := range stored {
			linked[row.SourceMatterID] = struct{}{}
		}
		areas, err := local.ListAreas(ctx, p)
		if err != nil {
			return err
		}
		byName := map[string][]domain.PracticeArea{}
		for _, area := range areas {
			byName[area.Name] = append(byName[area.Name], area)
		}
		unmapped := map[string]struct{}{}
		matters := append([]portabledocuments.StagedMatter(nil), req.Matters...)
		sort.Slice(matters, func(i, j int) bool { return matters[i].SourceID < matters[j].SourceID })
		for _, staged := range matters {
			if err := ctx.Err(); err != nil {
				return err
			}
			if _, ok := linked[staged.SourceID]; ok {
				out.AlreadyLinked++
				continue
			}
			if !files.ValidPortableSourceMatterID(staged.SourceID) {
				out.NotCreated = append(out.NotCreated, Problem{SourceMatterID: staged.SourceID, Reason: SourceIDUnusable})
				continue
			}
			_, refusedLink := refused[staged.SourceID]
			if refusedLink || staged.Rejected {
				out.NotCreated = append(out.NotCreated, Problem{SourceMatterID: staged.SourceID, Reason: MatterRejected})
				continue
			}
			area, reason := practiceArea(byName, staged)
			if reason == PracticeAreaUnmapped {
				unmapped[strings.TrimSpace(staged.PracticeArea)] = struct{}{}
			}
			if reason == "" && strings.TrimSpace(staged.Title) == "" {
				reason = TitleUnavailable
			}
			if reason != "" {
				out.NotCreated = append(out.NotCreated, Problem{SourceMatterID: staged.SourceID, Reason: reason})
				continue
			}
			matter, err := local.CreateMatter(ctx, p, practice.MatterInput{Name: staged.Title, PracticeAreaID: area})
			var api *domain.APIError
			if errors.As(err, &api) && api.Code == domain.CodeValidation {
				return rejected{sourceID: staged.SourceID}
			}
			if err != nil {
				return err
			}
			sourceID := staged.SourceID
			if err := practice.AfterRows(ctx, func(ctx context.Context) error {
				return s.files.LinkNewPortableMatter(ctx, p, req.Source, sourceID, matter.ID)
			}); err != nil {
				return err
			}
			out.Created = append(out.Created, Created{SourceMatterID: sourceID, MatterID: matter.ID})
		}
		for label := range unmapped {
			out.UnmappedAreas = append(out.UnmappedAreas, label)
		}
		sort.Strings(out.UnmappedAreas)
		return nil
	})
	return out, err
}

// practiceArea finds the one practice area whose configured name is exactly
// the staged label, with surrounding whitespace removed. It returns a reason
// instead when there is none, more than one, or it is inactive.
func practiceArea(byName map[string][]domain.PracticeArea, staged portabledocuments.StagedMatter) (domain.ID, string) {
	label := strings.TrimSpace(staged.PracticeArea)
	if label == "" {
		return "", PracticeAreaUnavailable
	}
	matches := byName[label]
	switch {
	case len(matches) == 0:
		return "", PracticeAreaUnmapped
	case len(matches) > one:
		return "", PracticeAreaAmbiguous
	case !matches[0].Active:
		return "", PracticeAreaInactive
	}
	return matches[0].ID, ""
}
