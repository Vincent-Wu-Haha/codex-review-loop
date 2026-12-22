package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFeishuAppListsGroupsAndSendsToSelection(t *testing.T) {
	var sent map[string]string
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/v3/tenant_access_token/internal":
			jsonResponse(w, map[string]any{"code": 0, "tenant_access_token": "test-token"})
		case "/im/v1/chats":
			if r.Header.Get("Authorization") != "Bearer test-token" {
				t.Error("missing Feishu token")
			}
			if r.URL.Query().Get("page_token") == "" {
				jsonResponse(w, map[string]any{"code": 0, "data": map[string]any{
					"items": []feishuGroup{{"oc_first", "First group"}}, "has_more": true, "page_token": "next",
				}})
			} else {
				jsonResponse(w, map[string]any{"code": 0, "data": map[string]any{
					"items": []feishuGroup{{"oc_second", "Second group"}}, "has_more": false,
				}})
			}
		case "/im/v1/messages":
			if r.URL.Query().Get("receive_id_type") != "chat_id" || r.Header.Get("Authorization") != "Bearer test-token" {
				t.Error("wrong Feishu destination type or authentication")
			}
			if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
				t.Error(err)
			}
			jsonResponse(w, map[string]int{"code": 0})
		default:
			http.NotFound(w, r)
		}
	}))
	defer fake.Close()

	n := feishuNotifier{client: fake.Client(), apiBase: fake.URL, appID: "test-app", appSecret: "test-secret"}
	groups, err := n.groups(context.Background())
	if err != nil || len(groups) != 2 || groups[1].ID != "oc_second" {
		t.Fatalf("wrong paginated group list: %v, %v", groups, err)
	}
	err = n.send(context.Background(), "https://git.example.org",
		binding{Repository: "sample/demo", Number: 42},
		job{ID: "1-42-5", Reviewer: "alex", NewSHA: strings.Repeat("a", 40)},
		"oc_second")
	if err != nil || sent["receive_id"] != "oc_second" || !strings.Contains(sent["content"], "sample/demo/pulls/42") {
		t.Fatalf("unexpected Feishu delivery: %v, %v", sent, err)
	}
}
