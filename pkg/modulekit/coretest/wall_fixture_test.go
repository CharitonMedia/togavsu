package coretest_test

import (
	"net/http"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// The fixture attorney is on these walls. Grant admin only around the wall edit,
// through the users API, so the read/role assertions keep their original actors.
func wallAsAttorney(t *testing.T, c *coretest.Core, matter string, allowed ...*coretest.User) {
	t.Helper()
	path := "/api/v1/users/" + c.Attorney.ID
	c.Admin.Must(http.StatusOK, "PATCH", path, map[string]any{"roles": []string{"attorney", "admin"}})
	defer c.Admin.Must(http.StatusOK, "PATCH", path, map[string]any{"roles": []string{"attorney"}})
	ids := make([]string, len(allowed))
	for i, user := range allowed {
		ids[i] = user.ID
	}
	c.Attorney.Must(http.StatusOK, "PUT", "/api/v1/matters/"+matter+"/wall", map[string]any{"user_ids": ids})
}
