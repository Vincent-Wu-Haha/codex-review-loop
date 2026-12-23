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
		repository{FeishuChatID: "oc_second", ReviewerLinks: map[string]string{"ou_alex": "alex"}})
	if err != nil || sent["receive_id"] != "oc_second" || !strings.Contains(sent["content"], "sample/demo/pulls/42") {
		t.Fatalf("unexpected Feishu delivery: %v, %v", sent, err)
	}
}

func TestInitialReviewNotificationForAnAlreadyAssignedPR(t *testing.T) {
	var sent []map[string]string
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/v3/tenant_access_token/internal":
			jsonResponse(w, map[string]any{"code": 0, "tenant_access_token": "test-token"})
		case "/im/v1/messages":
			var input map[string]string
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Error(err)
			}
			sent = append(sent, input)
			jsonResponse(w, map[string]any{"code": 0, "data": map[string]any{
				"message_id": "om_test", "mentions": []any{map[string]string{"key": "@one"}, map[string]string{"key": "@two"}},
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer fake.Close()
	db, err := openStore(t.TempDir() + "/state.json")
	if err != nil {
		t.Fatal(err)
	}
	b := binding{Repository: "example/project", Number: 42, Requested: true, Reviewers: []string{"alice", "bob"}}
	repo := repository{
		Name: b.Repository, FeishuChatID: "oc_review",
		ReviewerLinks: map[string]string{"ou_alice": "alice", "ou_bob": "BOB"},
	}
	key := bindingKey(b.Repository, b.Number)
	if err := db.update(func(s *state) error {
		s.Repositories[repo.Name], s.Bindings[key] = repo, b
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	c := controller{db: db, git: gitea{base: "https://git.example.org"},
		feishu: &feishuNotifier{client: fake.Client(), apiBase: fake.URL, appID: "test"}}
	for range 2 {
		c.notifyInitialReview(t.Context(), key, db.snapshot().Bindings[key], repo, strings.Repeat("a", 40))
	}
	if len(sent) != 1 {
		t.Fatalf("sent %d initial notifications, expected one", len(sent))
	}
	if sent[0]["receive_id"] != "oc_review" || sent[0]["msg_type"] != "post" ||
		!strings.Contains(sent[0]["content"], `"tag":"at","user_id":"ou_alice"`) ||
		!strings.Contains(sent[0]["content"], `"tag":"at","user_id":"ou_bob"`) ||
		!strings.Contains(sent[0]["content"], "example/project/pulls/42") {
		t.Fatal("notification did not mention both reviewers in the selected group and link to the PR")
	}
	if got := db.snapshot().Bindings[key].InitialNotice; got != (feishuDelivery{"sent", "om_test", 2}) {
		t.Fatalf("unexpected persisted receipt: %+v", got)
	}
}
