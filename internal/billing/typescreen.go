package billing

import (
	"context"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// typeList is one list on the Activity and expense types screen.
type typeList struct {
	Slug     string // the URL segment: activity or expense
	Title    string // the list's heading
	Singular string // one type, lower case, for the Add label
	Expense  bool
	Rows     []NamedType
}

// typeSlug maps the {list} path segment to the expense flag.
func typeSlug(slug string) (bool, error) {
	switch slug {
	case "activity":
		return false, nil
	case "expense":
		return true, nil
	}
	return false, domain.NotFound("type list")
}

// typesPage is the admin screen for the activity and expense type lists the time and
// expense forms pick from. Admins only, like the API writes it backs.
func (h *Handler) typesPage(_ http.ResponseWriter, r *http.Request, p domain.Principal, pg *page) (string, error) {
	ctx := r.Context()
	if err := h.Svc.settingsWrite(ctx, p); err != nil {
		return "", err
	}
	pg.Title = "Activity and expense types"
	pg.MarkupOn = h.Svc.markupOn(ctx)
	for _, l := range []typeList{
		{Slug: "activity", Title: "Activity types", Singular: "activity type"},
		{Slug: "expense", Title: "Expense types", Singular: "expense type", Expense: true},
	} {
		rows, err := h.Svc.Types(ctx, p, l.Expense, nil)
		if err != nil {
			return "", err
		}
		byName(rows)
		l.Rows = rows
		pg.TypeLists = append(pg.TypeLists, l)
	}
	return "types.html", nil
}

func (h *Handler) typeRoutes(post func(string, func(*http.Request, domain.Principal) (string, string, error))) {
	post("POST /billing/types/{list}/add", func(r *http.Request, p domain.Principal) (string, string, error) {
		const back = "/billing/types"
		expense, err := typeSlug(r.PathValue("list"))
		if err != nil {
			return back, "", err
		}
		name := strings.TrimSpace(r.FormValue("name"))
		row, err := h.Svc.CreateType(r.Context(), p, expense, TypeInput{Name: &name})
		if err != nil {
			return back, "", err
		}
		return back, row.Name + " added.", nil
	})
	post("POST /billing/types/{list}", h.typesSave)
	post("POST /billing/types/{list}/{id}/delete", func(r *http.Request, p domain.Principal) (string, string, error) {
		const back = "/billing/types"
		expense, err := typeSlug(r.PathValue("list"))
		if err != nil {
			return back, "", err
		}
		id := domain.ID(r.PathValue("id"))
		row, err := h.Svc.Type(r.Context(), p, expense, id)
		if err != nil {
			return back, "", err
		}
		if err := h.Svc.DeleteType(r.Context(), p, expense, id); err != nil {
			return back, "", err
		}
		return back, row.Name + " deleted.", nil
	})
}

// typesSave saves one list's names, Active boxes and, for expense types while markup is
// on, each type's markup. Every row is checked first, then the changed types save in one
// write: all of them change, or none does.
func (h *Handler) typesSave(r *http.Request, p domain.Principal) (string, string, error) {
	const back = "/billing/types"
	ctx := r.Context()
	expense, err := typeSlug(r.PathValue("list"))
	if err != nil {
		return back, "", err
	}
	types, err := h.Svc.Types(ctx, p, expense, nil)
	if err != nil {
		return back, "", err
	}
	var edits []TypeEdit
	for _, t := range types {
		names, sent := r.PostForm["name."+string(t.ID)]
		if !sent || len(names) == 0 {
			continue // a type added since the page loaded
		}
		var in TypeInput
		changed := false
		if name := strings.TrimSpace(names[0]); name != t.Name {
			if name == "" {
				return back, "", domain.Invalid("name", "Every type needs a name. To take one off the forms, untick Active.")
			}
			in.Name, changed = &name, true
		}
		if active := r.PostForm.Get("active."+string(t.ID)) != ""; active != t.Active {
			in.Active, changed = &active, true
		}
		if expense {
			if v, ok := r.PostForm["markup."+string(t.ID)]; ok && len(v) > 0 {
				percent, err := markupBox(t.Name, v[0])
				if err != nil {
					return back, "", err
				}
				if !samePercent(t.MarkupPercent, percent) {
					in.SetMarkup, in.MarkupPercent, changed = true, percent, true
				}
			}
		}
		if changed {
			edits = append(edits, TypeEdit{ID: t.ID, In: in})
		}
	}
	if len(edits) == 0 {
		return back, "Nothing changed.", nil
	}
	if _, err := h.Svc.UpdateTypes(ctx, p, expense, edits); err != nil {
		return back, "", err
	}
	word := "Activity"
	if expense {
		word = "Expense"
	}
	return back, word + " types saved.", nil
}

// markupBox reads one type's Markup % box: blank clears the type's own markup.
func markupBox(name, text string) (*int, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, nil
	}
	n, err := strconv.Atoi(text)
	if err != nil {
		return nil, domain.Invalid("markup_percent", name+": enter a whole percent or leave it blank")
	}
	if err := checkMarkup(n); err != nil {
		return nil, err
	}
	return &n, nil
}

// canManageTypes reports whether p may open the types screen, for the links to it.
func (h *Handler) canManageTypes(ctx context.Context, p domain.Principal) bool {
	return h.Svc.settingsWrite(ctx, p) == nil
}

// byName puts types in name order for the screens; ids made in one instant don't sort
// in the order they were added.
func byName(rows []NamedType) {
	sort.SliceStable(rows, func(i, j int) bool { return strings.ToLower(rows[i].Name) < strings.ToLower(rows[j].Name) })
}
