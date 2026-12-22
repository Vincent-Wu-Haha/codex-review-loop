package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestSelectedFeishuMembersResolveOnlyToEligibleReviewers(t *testing.T) {
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/v3/tenant_access_token/internal":
			jsonResponse(w, map[string]any{"code": 0, "tenant_access_token": "test-token"})
		case "/im/v1/chats/oc_group/members":
			items := []groupMember{{ID: "ou_one", Name: "One"}, {ID: "ou_two", Name: "Two"}, {ID: "ou_agent", Name: "Agent", IsAgent: true}}
			jsonResponse(w, map[string]any{"code": 0, "data": map[string]any{"items": items}})
		case "/api/v1/repos/example/project/reviewers":
			jsonResponse(w, []reviewerAccount{{Login: "one"}, {Login: "two"}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer fake.Close()
	db, err := openStore(t.TempDir() + "/state.json")
	if err != nil {
		t.Fatal(err)
	}
	c := controller{
		db: db, git: gitea{base: fake.URL, client: fake.Client()},
		feishu: &feishuNotifier{client: fake.Client(), apiBase: fake.URL, appID: "test"},
	}
	result, err := c.resolveReviewerLinks(context.Background(), "example/project", "oc_group",
		map[string]string{"ou_one": "ONE", "ou_two": "two"}, []string{"one"})
	if err != nil || !reflect.DeepEqual(result, []string{"one", "two"}) {
		t.Fatalf("resolve reviewers: %v, %v", result, err)
	}
	for id, login := range map[string]string{"ou_one": "not-eligible", "ou_agent": "two", "ou_unknown": "two"} {
		if _, err := c.resolveReviewerLinks(context.Background(), "example/project", "oc_group", map[string]string{id: login}, nil); err == nil {
			t.Fatalf("accepted invalid mapping %s => %s", id, login)
		}
	}
}
