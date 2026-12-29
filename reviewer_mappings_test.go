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
		case "/api/v1/users/search":
			if r.URL.Query().Get("q") != "vin" || r.Header.Get("Authorization") != "" {
				t.Error("expected a public Gitea directory search")
			}
			jsonResponse(w, map[string]any{"data": []reviewerAccount{{Login: "Vincent", Name: "Vincent Example"}}})
		case "/api/v1/users/vincent", "/api/v1/users/Vincent":
			jsonResponse(w, identity{ID: 1, Login: "Vincent"})
		case "/api/v1/users/Other":
			jsonResponse(w, identity{ID: 2, Login: "Other"})
		case "/api/v1/users/unknown":
			http.NotFound(w, r)
		case "/auth/v3/tenant_access_token/internal":
			jsonResponse(w, map[string]any{"code": 0, "tenant_access_token": "fixture"})
		case "/im/v1/chats":
			if r.Header.Get("Authorization") != "Bearer fixture" {
				t.Error("expected the configured Feishu application's token")
			}
			if r.URL.Query().Get("page_token") == "" {
				jsonResponse(w, map[string]any{"code": 0, "data": map[string]any{
					"items": []feishuGroup{{ID: "oc_first"}}, "has_more": true, "page_token": "next",
				}})
			} else {
				jsonResponse(w, map[string]any{"code": 0, "data": map[string]any{
					"items": []feishuGroup{{ID: "oc_second"}},
				}})
			}
		case "/im/v1/chats/oc_first/members":
			jsonResponse(w, map[string]any{"code": 0, "data": map[string]any{"items": []groupMember{
				{ID: "ou_first", Name: "First member"}, {ID: "ou_bot", Name: "Bot", IsAgent: true},
			}}})
		case "/im/v1/chats/oc_second/members":
			jsonResponse(w, map[string]any{"code": 0, "data": map[string]any{"items": []groupMember{
				{ID: "ou_first", Name: "First member"}, {ID: "ou_second", Name: "Second member"},
			}}})
		case "/contact/v3/users/batch_get_id":
			var body struct{ Emails []string }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Emails) != 1 || r.URL.Query().Get("user_id_type") != "open_id" {
				t.Errorf("expected an exact email lookup returning an open ID: %v", err)
				http.Error(w, "invalid lookup", http.StatusBadRequest)
				return
			}
			email := body.Emails[0]
			user := map[string]string{"email": email}
			switch email {
			case "first@example.invalid":
				user["user_id"] = "ou_first"
			case "second@example.invalid":
				user["user_id"] = "ou_second"
			}
			jsonResponse(w, map[string]any{"code": 0, "data": map[string]any{"user_list": []map[string]string{user}}})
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
	const input = `{"FeishuEmail":"first@example.invalid"}`
	send("GET", path+"/gitea-users?q=vin", "", false, http.StatusUnauthorized)
	if w := send("GET", path+"/gitea-users?q=vin", "", true, http.StatusOK); !strings.Contains(w.Body.String(), `"id":"Vincent"`) {
		t.Fatalf("Gitea dropdown should contain the verified user: %s", w.Body)
	}
	w := send("POST", path+"/feishu-users", `{"Query":""}`, true, http.StatusOK)
	if got := strings.TrimSpace(w.Body.String()); got != `[{"id":"ou_first","label":"First member"},{"id":"ou_second","label":"Second member"}]` {
		t.Fatalf("expected all unique named users across the bot's groups without prior mappings: %s", got)
	}
	if w := send("POST", path+"/feishu-users", `{"Query":"first@example.invalid"}`, true, http.StatusOK); !strings.Contains(w.Body.String(), `"id":"ou_first"`) {
		t.Fatalf("Feishu dropdown should contain the verified user: %s", w.Body)
	}
	if w := send("POST", path+"/feishu-users", `{"Query":"missing@example.invalid"}`, true, http.StatusOK); strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatalf("unknown Feishu accounts must stay out of the dropdown: %s", w.Body)
	}
	send("PUT", path+"/vincent", input, false, http.StatusUnauthorized)
	send("PUT", path+"/unknown", input, true, http.StatusBadGateway)
	send("PUT", path+"/vincent", strings.ReplaceAll(input, "first@", "missing@"), true, http.StatusNotFound)
	send("PUT", path+"/vincent", `{"FeishuEmail":"invalid"}`, true, http.StatusBadRequest)
	send("PUT", path+"/vincent", `{"FeishuEmail":"first@example.invalid","SelectedMemberID":"ou_second"}`, true, http.StatusConflict)
	send("PUT", path+"/vincent", `{"SelectedMemberID":"ou_bot"}`, true, http.StatusNotFound)
	const selection = `{"SelectedMemberID":"ou_first"}`
	send("PUT", path+"/vincent", selection, true, http.StatusOK)
	send("PUT", path+"/Other", selection, true, http.StatusConflict)
	listed := send("GET", path, "", true, http.StatusOK)
	var mappings []reviewerMapping
	if err := json.Unmarshal(listed.Body.Bytes(), &mappings); err != nil || len(mappings) != 1 || mappings[0].Login != "Vincent" ||
		mappings[0].FeishuEmail != "" || mappings[0].MemberID != "ou_first" || mappings[0].MemberName != "First member" {
		t.Fatalf("unexpected saved mapping: %+v, %v", mappings, err)
	}
	n := c.notifier()
	if n.reviewerOpenID("VINCENT", legacy) != "ou_first" || n.reviewerOpenID("other", legacy) != "" || !n.canNotify("Vincent", "") {
		t.Fatal("central link should override legacy routing and reserve the linked Feishu identity")
	}
	const edit = `{"SelectedMemberID":"ou_second","PreviousMemberID":"ou_first"}`
	send("PUT", path+"/Vincent", edit, true, http.StatusOK)
	send("DELETE", path+"/vincent?member=ou_first", "", true, http.StatusConflict)
	send("DELETE", path+"/vincent?member=ou_second", "", true, http.StatusNoContent)
	if n := c.notifier(); n.reviewerOpenID("Vincent", legacy) != "ou_old" || !strings.Contains(send("GET", path, "", true, http.StatusOK).Body.String(), "[]") {
		t.Fatal("removing the central mapping should restore legacy routing")
	}
}
