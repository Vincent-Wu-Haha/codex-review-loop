package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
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
	if err != nil || sent["receive_id"] != "oc_second" || sent["msg_type"] != "post" ||
		!strings.Contains(sent["content"], "代码已更新") ||
		!strings.Contains(sent["content"], `"tag":"at","user_id":"ou_alex"`) ||
		!strings.Contains(sent["content"], "麻烦再看一下") ||
		!strings.Contains(sent["content"], "sample/demo#42") ||
		!strings.Contains(sent["content"], "https://git.example.org/sample/demo/pulls/42") ||
		strings.Contains(sent["content"], strings.Repeat("a", 40)) {
		t.Fatalf("unexpected Feishu delivery: %v, %v", sent, err)
	}
}

func TestFeishuReReviewText(t *testing.T) {
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var sent struct {
			Content struct{ Text string }
		}
		if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
			t.Error(err)
		}
		const want = "alex，sample/demo#42 的代码已更新，麻烦再看一下，谢谢！\nhttps://git.example.org/sample/demo/pulls/42"
		if sent.Content.Text != want {
			t.Errorf("got %q, want %q", sent.Content.Text, want)
		}
		jsonResponse(w, map[string]int{"code": 0})
	}))
	defer fake.Close()

	n := feishuNotifier{client: fake.Client(), hookURL: fake.URL}
	err := n.send(t.Context(), "https://git.example.org", binding{Repository: "sample/demo", Number: 42},
		job{Reviewer: "alex", NewSHA: strings.Repeat("a", 40)}, repository{})
	if err != nil {
		t.Fatal(err)
	}
}

func TestInitialReviewRequestsGiteaWithoutNotifyingFeishu(t *testing.T) {
	const name = "example/project"
	for _, tc := range []struct {
		name   string
		chatID string
	}{
		{name: "app group", chatID: "oc_review"},
		{name: "webhook fallback"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + strings.TrimPrefix(r.URL.Path, "/api/v1/repos/"+name) {
				case "GET /pulls/42":
					jsonResponse(w, map[string]any{"state": "open", "user": identity{1, "author"},
						"head": map[string]any{"ref": "work", "sha": strings.Repeat("a", 40), "repo": map[string]int{"id": 7}}})
				case "GET /pulls/42/reviews":
					jsonResponse(w, []review{})
				case "POST /pulls/42/requested_reviewers":
					requests.Add(1)
					w.WriteHeader(http.StatusCreated)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer fake.Close()
			db, err := openStore(t.TempDir() + "/state.json")
			if err != nil {
				t.Fatal(err)
			}
			key := bindingKey(name, 42)
			if err := db.update(func(s *state) error {
				s.Repositories[name] = repository{ID: 7, Name: name, Reviewers: []string{"alice", "bob"}, FeishuChatID: tc.chatID}
				s.Bindings[key] = binding{Repository: name, Number: 42, Branch: "work"}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			c := controller{db: db, git: gitea{fake.URL, "token", fake.Client()},
				feishu: &feishuNotifier{client: fake.Client(), apiBase: fake.URL, appID: "test", hookURL: fake.URL + "/feishu"}}
			for range 2 {
				c.reconcileBinding(t.Context(), key)
			}
			if !db.snapshot().Bindings[key].Requested || requests.Load() != 1 {
				t.Fatalf("expected one persisted Gitea review request, got %d requests", requests.Load())
			}
		})
	}
}
