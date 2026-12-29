package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestReviewerMappingsVerifyIdentitiesAndOverrideLegacyLinks(t *testing.T) {
	const repo = "example/project"
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/repos/example/project/reviewers":
			jsonResponse(w, []reviewerAccount{{Login: "Vincent"}, {Login: "Other"}})
		case "/auth/v3/tenant_access_token/internal":
			jsonResponse(w, map[string]any{"code": 0, "tenant_access_token": "fixture"})
		case "/im/v1/chats/oc_team/members":
			jsonResponse(w, map[string]any{"code": 0, "data": map[string]any{"items": []groupMember{
				{ID: "ou_first", Name: "First member"}, {ID: "ou_second", Name: "Second member"},
				{ID: "ou_bot", Name: "Bot", IsAgent: true},
			}}})
		default:
			t.Errorf("unexpected directory request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer remote.Close()
	db, err := openStore(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	legacy := repository{Name: repo, ReviewerLinks: map[string]string{"ou_old": "Vincent", "ou_first": "Other"}}
	if err := db.update(func(s *state) error { s.Repositories[repo] = legacy; return nil }); err != nil {
		t.Fatal(err)
	}
	c := &controller{db: db, adminPassword: "fixture-admin", ui: http.NotFoundHandler(),
		git:    gitea{remote.URL, "gitea-fixture", remote.Client()},
		feishu: &feishuNotifier{apiBase: remote.URL, appID: "cli_fixture", client: remote.Client()}}
	const path = "/admin/reviewer-mappings"
	handler := c.routes()
	send := func(method, url, body string, authorized bool, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, url, strings.NewReader(body))
		if authorized {
			r.SetBasicAuth("admin", c.adminPassword)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, url, w.Code, want, w.Body)
		}
		return w
	}
	const input = `{"Repository":"example/project","GroupID":"oc_team","MemberID":"ou_first"}`
	send("PUT", path+"/vincent", input, false, http.StatusUnauthorized)
	send("PUT", path+"/unknown", input, true, http.StatusConflict)
	send("PUT", path+"/vincent", strings.ReplaceAll(input, "ou_first", "ou_bot"), true, http.StatusConflict)
	send("PUT", path+"/vincent", input, true, http.StatusOK)
	send("PUT", path+"/Other", input, true, http.StatusConflict)
	listed := send("GET", path, "", true, http.StatusOK)
	var mappings []reviewerMapping
	if err := json.Unmarshal(listed.Body.Bytes(), &mappings); err != nil || len(mappings) != 1 || mappings[0].Login != "Vincent" || mappings[0].MemberName != "First member" {
		t.Fatalf("unexpected saved mapping: %+v, %v", mappings, err)
	}
	n := c.notifier()
	if n.reviewerOpenID("VINCENT", legacy) != "ou_first" || n.reviewerOpenID("other", legacy) != "" || !n.canNotify("Vincent", "") {
		t.Fatal("central link should override legacy routing and reserve the linked Feishu identity")
	}
	const edit = `{"Repository":"example/project","GroupID":"oc_team","MemberID":"ou_second","PreviousMemberID":"ou_first"}`
	send("PUT", path+"/Vincent", edit, true, http.StatusOK)
	send("DELETE", path+"/vincent?member=ou_first", "", true, http.StatusConflict)
	send("DELETE", path+"/vincent?member=ou_second", "", true, http.StatusNoContent)
	if n := c.notifier(); n.reviewerOpenID("Vincent", legacy) != "ou_old" || !strings.Contains(send("GET", path, "", true, http.StatusOK).Body.String(), "[]") {
		t.Fatal("removing the central mapping should restore legacy routing")
	}
}
