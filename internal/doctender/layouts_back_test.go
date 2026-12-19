package doctender

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAdminLayoutReturnsToTheGetPage(t *testing.T) {
	naming := httptest.NewRequest(http.MethodPost, "/admin/doc-tender/naming", nil)
	if got := screenBack(naming); got != "/admin/doc-tender" {
		t.Fatalf("naming form returns to %s", got)
	}
	cats := httptest.NewRequest(http.MethodPost, "/admin/doc-tender/categories?notice=kept", nil)
	if got := screenBack(cats); got != "/admin/doc-tender" {
		t.Fatalf("category form returns to %s", got)
	}
	review := httptest.NewRequest(http.MethodGet, "/doc-tender/review?status=open&edit=1&error=x", nil)
	if got := screenBack(review); got != "/doc-tender/review?status=open" {
		t.Fatalf("review returns to %s", got)
	}
}
