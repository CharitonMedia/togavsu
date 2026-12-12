package coretest_test

import (
	"net/http"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

func TestWallLiftsAndRewalls(t *testing.T) {
	c := coretest.New(t)
	// Roles can have changed since New; Wall must restore the actual role lists.
	c.Admin.Must(http.StatusOK, "PATCH", "/api/v1/users/"+c.Staff.ID,
		map[string]any{"roles": []string{"staff", "attorney"}})
	roles := wallRoles(t, c)
	path := "/api/v1/matters/" + c.Walled
	check := func(admin, attorney, staff int, wallReader *coretest.User, members ...*coretest.User) {
		t.Helper()
		for user, status := range map[*coretest.User]int{c.Admin: admin, c.Attorney: attorney, c.Staff: staff} {
			user.Must(status, "GET", path, nil)
		}
		ids := make([]string, len(members))
		for i, user := range members {
			ids[i] = user.ID
		}
		got, ok := wallReader.Must(http.StatusOK, "GET", path+"/wall", nil).JSON["user_ids"].([]any)
		if !ok {
			t.Fatal("wall user_ids is not an array")
		}
		actual := make([]string, len(got))
		for i, id := range got {
			var ok bool
			actual[i], ok = id.(string)
			if !ok {
				t.Fatalf("wall member is not a string: %v", id)
			}
		}
		// Membership is a set, not an insertion-ordered list.
		slices.Sort(ids)
		slices.Sort(actual)
		if !slices.Equal(actual, ids) {
			t.Fatalf("wall members: got %v, want %v", actual, ids)
		}
		if got := wallRoles(t, c); !reflect.DeepEqual(got, roles) {
			t.Fatalf("Wall changed roles: got %v, want %v", got, roles)
		}
	}
	// No wall keeps the admin out; only an admin changes a wall.
	refuse := func(user *coretest.User) {
		t.Helper()
		user.Must(http.StatusForbidden, "PUT", path+"/wall", map[string]any{"user_ids": []string{}})
	}
	refuse(c.Staff)
	check(200, 200, 404, c.Attorney, c.Attorney)
	c.Wall(c.Walled)
	check(200, 200, 200, c.Admin)
	c.Wall(c.Walled, c.Staff)
	refuse(c.Attorney)
	check(200, 404, 200, c.Staff, c.Staff)
	c.Wall(c.Walled, c.Attorney)
	refuse(c.Staff)
	check(200, 200, 404, c.Attorney, c.Attorney)

	// Rewall directly from New's attorney wall to staff, then lift a staff wall.
	c.Wall(c.Walled, c.Staff)
	check(200, 404, 200, c.Staff, c.Staff)
	c.Wall(c.Walled)
	check(200, 200, 200, c.Admin)

	// Even a wall member whose ordinary role cannot read matters can edit as a
	// temporary admin. Role permissions still apply after Wall restores the roles.
	for _, user := range []*coretest.User{c.Accountant, c.Client} {
		c.Wall(c.Walled, user)
		status := http.StatusForbidden
		if user == c.Client {
			status = http.StatusNotFound // This matter has no party linked to the client.
		}
		user.Must(status, "GET", path, nil)
		c.Admin.Must(http.StatusOK, "GET", path, nil)
		c.Wall(c.Walled, c.Attorney)
		check(200, 200, 404, c.Attorney, c.Attorney)
	}
	// The admin changes a wall they are not on.
	c.Admin.Must(http.StatusOK, "PUT", path+"/wall", map[string]any{"user_ids": []string{c.Attorney.ID, c.Staff.ID}})
	check(200, 200, 200, c.Attorney, c.Attorney, c.Staff)
	c.Wall(c.Walled, c.Attorney)
	c.Wall(c.Walled, c.Admin)
	check(200, 404, 404, c.Admin, c.Admin)
	c.Wall(c.Walled)
	check(200, 200, 200, c.Admin)
}

func wallRoles(t *testing.T, c *coretest.Core) map[string]any {
	t.Helper()
	roles := map[string]any{}
	for _, user := range c.Users {
		roles[user.ID] = c.Admin.Must(http.StatusOK, "GET", "/api/v1/users/"+user.ID, nil).JSON["roles"]
	}
	return roles
}

// Wall fails its testing.T on fixture errors. Run those calls in a child test
// process so the parent can check the diagnostic and the deferred role restoration.
func TestWallFailures(t *testing.T) {
	const key = "TOGAVSU_CORETEST_WALL_FAILURE"
	if mode := os.Getenv(key); mode != "" {
		c := coretest.New(t)
		roles := wallRoles(t, c)
		t.Cleanup(func() {
			if got := wallRoles(t, c); !reflect.DeepEqual(got, roles) {
				t.Errorf("Wall changed roles: got %v, want %v", got, roles)
			} else {
				t.Log("Wall failure left roles unchanged")
			}
		})
		switch mode {
		case "no member":
			outsider := c.Admin.Must(http.StatusCreated, "POST", "/api/v1/users", map[string]any{
				"name": "Outside harness", "email": "outside@firm.example", "roles": []string{"staff"},
				"password": "synthetic-wall-member-password",
			})
			c.Admin.Must(http.StatusOK, "PUT", "/api/v1/matters/"+c.Open+"/wall",
				map[string]any{"user_ids": []any{outsider.JSON["id"]}})
			c.Wall(c.Open)
		case "invalid member":
			c.Wall(c.Walled, &coretest.User{ID: "00000000-0000-7000-8000-000000000001"})
		}
		t.Fatal("Wall returned after a fixture error")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for mode, diagnostic := range map[string]string{
		"no member":      "no current wall member the harness can act as",
		"invalid member": "unknown user",
	} {
		t.Run(mode, func(t *testing.T) {
			cmd := exec.Command(executable, "-test.run=^TestWallFailures$", "-test.v", "-test.timeout=0")
			cmd.Env = append(os.Environ(), key+"="+mode)
			output, err := cmd.CombinedOutput()
			if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 {
				t.Fatalf("expected a failed child test: %v\n%s", err, output)
			}
			if !strings.Contains(string(output), diagnostic) || !strings.Contains(string(output), "Wall failure left roles unchanged") || strings.Contains(string(output), "Wall changed roles") {
				t.Fatalf("missing diagnostic or roles were not restored:\n%s", output)
			}
		})
	}
}
