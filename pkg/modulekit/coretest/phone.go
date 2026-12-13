package coretest

import (
	"encoding/json"
	"net/http"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// LookupPhone calls GET /api/v1/contacts/lookup-phone (CORE-43) with module's own token,
// outside every wall, as a texting module's matcher does. module needs contacts:read.
func (c *Core) LookupPhone(module, e164 string) []modulekit.PhoneLookupContact {
	c.T.Helper()
	r := c.ModuleClient(module).Must(http.StatusOK, "GET", modulekit.PhoneLookupPath(e164), nil)
	var result struct {
		Data []modulekit.PhoneLookupContact `json:"data"`
	}
	if err := json.Unmarshal([]byte(r.Body), &result); err != nil {
		c.T.Fatal(err)
	}
	return result.Data
}
