package coretest_test

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

func TestCoreUpdate2ILinkedNavigation(t *testing.T) {
	c := coretest.New(t)
	const provider = "navigation-phone"
	const consumer = "navigation-intake"
	const contract = "phone.provider.v1"
	install2d(t, c, provider, []string{"contracts:provide"}, "provides:\n  - contract: "+contract+"\n    operations:\n      - name: call\n        path: /call\n")
	install2d(t, c, consumer, []string{"contracts:call"}, "consumes:\n  - contract: "+contract+"\n", func(files map[string][]byte) {
		// Add a second home tab with an explicit param declaration.
		text := string(files[modulekit.ManifestFile])
		text = strings.Replace(text, "tabs:\n", "tabs:\n  - id: matter-start\n    title: Start on matter\n    placement: matter\n    path: /matter-start\n    params: [phone]\n  - id: start\n    title: Start intake\n    placement: home\n    path: /start\n    params: [phone]\n  - id: client-only\n    title: Client only\n    placement: client\n    path: /client-only\n", 1)
		files[modulekit.ManifestFile] = []byte(text)
	})
	nav := func(who *coretest.User, source, page string, params map[string]string, status int) coretest.Resp {
		t.Helper()
		b, _ := json.Marshal(params)
		q := url.Values{"page": {page}, "params": {string(b)}}
		return who.Must(status, "GET", "/modules/"+source+"/navigate?"+q.Encode(), nil)
	}
	target := "/modules/" + consumer + "/tabs/start"
	params := map[string]string{"phone": "+15555550123", "secret": "drop", "matter_id": c.Open}
	nav(c.Staff, provider, target, params, 403)
	link := c.Admin.Must(201, "POST", "/api/v1/modules/contract-links", map[string]any{"contract": contract, "provider_id": provider, "consumer_id": consumer})
	result := nav(c.Staff, provider, target+"?bad=drop&phone=old", params, 200)
	if result.JSON["url"] != target+"?phone=%2B15555550123" {
		t.Fatalf("params not filtered: %v", result.JSON)
	}
	nav(c.Staff, consumer, "/modules/"+provider+"/tabs/hours", nil, 200)
	matterTarget := "/modules/" + consumer + "/tabs/matter-start"
	for _, source := range []string{"query", "params"} {
		page := matterTarget
		supplied := map[string]string{"phone": "123", "secret": "drop"}
		if source == "query" {
			page += "?matter_id=" + c.Open
		} else {
			supplied["matter_id"] = c.Open
		}
		result := nav(c.Staff, provider, page, supplied, 200)
		resolved, err := url.Parse(result.JSON["url"].(string))
		if err != nil || resolved.Query().Get("matter_id") != c.Open || resolved.Query().Get("phone") != "123" || len(resolved.Query()) != 2 {
			t.Fatalf("matter context lost (%s): %v %v", source, result.JSON, err)
		}
		c.Staff.Must(200, "GET", resolved.String(), nil)
	}
	other, _ := c.Matter("Estate of Quist", "", nil)
	for _, who := range []*coretest.User{c.Staff, c.Attorney} {
		result = nav(who, provider, matterTarget, map[string]string{"matter_id": other}, 200)
		if !strings.Contains(result.JSON["url"].(string), "matter_id="+other) {
			t.Fatal(result.JSON)
		}
	}
	for _, missing := range []string{"", "bad", "019b6968-4600-7001-8000-000000000009"} {
		nav(c.Staff, provider, matterTarget, map[string]string{"matter_id": missing}, 403)
	}
	// Message params override query matter context before the visibility check.
	nav(c.Staff, provider, matterTarget+"?matter_id="+c.Open, map[string]string{"matter_id": "019b6968-4600-7001-8000-000000000009"}, 403)

	nav(c.Client, provider, target, params, 403)
	nav(c.Accountant, provider, target, params, 403)
	nav(c.Staff, "missing-source", target, params, 403)
	for _, page := range []string{
		"/modules/missing-target/tabs/start",
		"/modules/" + consumer + "/widgets/hours", "/modules/" + consumer + "/matter-items/missing",
		"/modules/" + consumer + "/tabs/missing", "/modules/" + consumer + "/tabs/client-only",
		"/modules/" + consumer + "/tabs/start/../../other", "/modules/" + consumer + "/tabs/%73tart",
		"/modules/" + consumer + "/tabs/start#fragment", "//evil.example/path", "https://evil.example/path",
		"/modules/" + consumer + "/tabs/start\\evil",
	} {
		nav(c.Staff, provider, page, params, 403)
	}
	frame := c.Staff.Must(200, "GET", "/modules/"+provider+"/tabs/hours", nil)
	if !strings.Contains(frame.Body, "/navigate?") {
		t.Fatal("frame bridge does not use live navigation check")
	}
	c.Admin.Must(200, "POST", "/api/v1/modules/"+consumer+"/disable", nil)
	nav(c.Staff, provider, target, params, 403)
	c.Admin.Must(200, "POST", "/api/v1/modules/"+consumer+"/enable", nil)
	nav(c.Staff, provider, target, params, 200)
	c.Admin.Must(200, "POST", "/api/v1/modules/"+provider+"/disable", nil)
	nav(c.Staff, provider, target, params, 403)
	c.Admin.Must(200, "POST", "/api/v1/modules/"+provider+"/enable", nil)
	nav(c.Staff, provider, target, params, 200)
	c.Admin.Must(204, "DELETE", "/api/v1/modules/contract-links/"+str(t, link.JSON, "id"), nil)
	nav(c.Staff, provider, target, params, 403)
}
