package billing

import (
	"context"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// typeList is one type list on the Activity, expense, and fee types screen.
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
// expense forms pick from, and the fee items invoices pick from. Admins only, like the API
// writes it backs.
func (h *Handler) typesPage(_ http.ResponseWriter, r *http.Request, p domain.Principal, pg *page) (string, error) {
	ctx := r.Context()
	if err := h.Svc.settingsWrite(ctx, p); err != nil {
		return "", err
	}
	pg.Title = "Activity, expense, and fee types"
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
	items, err := h.Svc.FeeItems(ctx, p, nil)
	if err != nil {
		return "", err
	}
	sort.SliceStable(items, func(i, j int) bool { return strings.ToLower(items[i].Name) < strings.ToLower(items[j].Name) })
	pg.FeeItems, pg.PracticeAreas = items, h.Svc.d.Practice.Areas()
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
	post("POST /billing/types/fee/add", h.feeItemAdd)
	post("POST /billing/types/fee", h.feeItemsSave)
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

// feeItemAdd adds a fee item from the types screen.
func (h *Handler) feeItemAdd(r *http.Request, p domain.Principal) (string, string, error) {
	const back = "/billing/types"
	name, desc := strings.TrimSpace(r.FormValue("name")), strings.TrimSpace(r.FormValue("description"))
	amount, err := formCents(r, "amount")
	if err != nil {
		return back, "", err
	}
	area := domain.ID(r.FormValue("practice_area_id"))
	if err := h.feeArea(area); err != nil {
		return back, "", err
	}
	row, err := h.Svc.CreateFeeItem(r.Context(), p, FeeItemInput{Name: &name, Description: &desc, DefaultAmountCents: &amount, PracticeAreaID: &area})
	if err != nil {
		return back, "", err
	}
	return back, row.Name + " added.", nil
}

// feeItemsSave saves the fee item list as typesSave saves a type list: every row is
// checked first, then the changed items save in one write, so all change or none does.
func (h *Handler) feeItemsSave(r *http.Request, p domain.Principal) (string, string, error) {
	const back = "/billing/types"
	ctx := r.Context()
	if err := h.Svc.settingsWrite(ctx, p); err != nil {
		return back, "", err
	}
	items, err := h.Svc.FeeItems(ctx, p, nil)
	if err != nil {
		return back, "", err
	}
	var edits []FeeItemEdit
	for _, it := range items {
		id := string(it.ID)
		if _, sent := r.PostForm["name."+id]; !sent {
			continue // an item added since the page loaded
		}
		var in FeeItemInput
		changed := false
		if name := strings.TrimSpace(r.PostForm.Get("name." + id)); name != it.Name {
			if name == "" {
				return back, "", domain.Invalid("name", "Every fee item needs a name. To take one off invoices, untick Active.")
			}
			in.Name, changed = &name, true
		}
		if desc := strings.TrimSpace(r.PostForm.Get("description." + id)); desc != it.Description {
			in.Description, changed = &desc, true
		}
		amount, err := formCents(r, "amount."+id)
		if err != nil || negative(int64(amount)) {
			return back, "", domain.Invalid("default_amount_cents", it.Name+": enter an amount such as 1500.00.")
		}
		if amount != it.DefaultAmountCents {
			in.DefaultAmountCents, changed = &amount, true
		}
		if area := domain.ID(r.PostForm.Get("practice_area_id." + id)); area != it.PracticeAreaID {
			if err := h.feeArea(area); err != nil {
				return back, "", err
			}
			in.PracticeAreaID, changed = &area, true
		}
		if active := r.PostForm.Get("active."+id) != ""; active != it.Active {
			in.Active, changed = &active, true
		}
		if changed {
			edits = append(edits, FeeItemEdit{ID: it.ID, In: in})
		}
	}
	if len(edits) == 0 {
		return back, "Nothing changed.", nil
	}
	if _, err := h.Svc.UpdateFeeItems(ctx, p, edits); err != nil {
		return back, "", err
	}
	return back, "Fee items saved.", nil
}

// feeArea checks that a fee item's practice area is one the firm has. Blank is any area.
func (h *Handler) feeArea(id domain.ID) error {
	if id.IsZero() {
		return nil
	}
	for _, a := range h.Svc.d.Practice.Areas() {
		if a.ID == id {
			return nil
		}
	}
	return domain.Invalid("practice_area_id", "That practice area doesn't exist.")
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
