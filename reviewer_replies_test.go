package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestReviewerAuthorReplies(t *testing.T) {
	const (
		name   = "example/project"
		key    = name + "#42" + reviewerBindingSuffix
		prURL  = "https://git.example.org/example/project/pulls/42"
		thread = "01234567-0123-4123-8123-0123456789ab"
	)
	base, next := strings.Repeat("a", 40), strings.Repeat("b", 40)
	now := time.Now().UTC().Truncate(time.Second)
	author, reviewer := identity{1, "author"}, identity{2, "reviewer"}
	var phase atomic.Int32
	git := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		step := phase.Load()
		head := base
		if step >= 3 {
			head = next
		}
		reply := func(id int, user identity, age time.Duration) map[string]any {
			return map[string]any{
				"id": id, "user": user, "body": fmt.Sprintf("reply %d", id), "created_at": now.Add(-age),
				"pull_request_review_id": 5, "pull_request_url": prURL,
				"html_url": fmt.Sprintf("%s#issuecomment-%d", prURL, id), "path": "main.go",
			}
		}
		comments := []map[string]any{reply(10, reviewer, time.Hour), reply(11, author, 30*time.Minute)}
		if step == -1 {
			comments = append(comments, reply(15, author, time.Minute), reply(16, author, 0))
		}
		if step >= 1 {
			foreign := reply(14, author, time.Minute)
			foreign["pull_request_url"] = prURL + "0"
			foreign["html_url"] = prURL + "0#issuecomment-14"
			comments = append(comments, reply(12, reviewer, time.Minute), reply(13, identity{3, "author"}, time.Minute),
				foreign, reply(15, author, time.Minute), reply(16, author, time.Minute))
		}
		if step >= 2 {
			comments = append(comments, reply(17, author, 30*time.Second))
		}
		switch strings.TrimPrefix(r.URL.Path, "/api/v1/repos/"+name+"/pulls/42") {
		case "":
			jsonResponse(w, map[string]any{
				"state": "open", "html_url": prURL, "user": author,
				"head": map[string]any{"ref": "work", "sha": head, "repo": map[string]int{"id": 7}},
			})
		case "/reviews":
			jsonResponse(w, []map[string]any{
				{"id": 5, "state": "REQUEST_CHANGES", "user": reviewer, "commit_id": base,
					"submitted_at": now.Add(-time.Hour), "comments_count": len(comments)},
				{"id": 6, "state": "COMMENT", "user": reviewer, "commit_id": strings.Repeat("c", 40),
					"submitted_at": now.Add(-2 * time.Hour), "comments_count": 1},
			})
		case "/reviews/5/comments":
			jsonResponse(w, comments)
		case "/reviews/6/comments":
			old := reply(18, author, time.Minute)
			old["pull_request_review_id"] = 6
			jsonResponse(w, []any{old})
		default:
			t.Errorf("unexpected Gitea request: %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	defer git.Close()
	path := filepath.Join(t.TempDir(), "state.json")
	open := func() *controller {
		t.Helper()
		db, err := openStore(path)
		if err != nil {
			t.Fatal(err)
		}
		return &controller{db: db, git: gitea{git.URL, "fixture", git.Client()}, workers: map[string]string{"host": "token"}, ui: http.NotFoundHandler()}
	}
	c := open()
	if err := c.db.update(func(s *state) error {
		s.Repositories[name] = repository{ID: 7, Name: name, DefaultBranch: "main"}
		s.Bindings[key] = binding{Repository: name, Number: 42, Branch: "work", Host: "host", Thread: thread, ReviewHead: base}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	send := func(method, route, body string, want int) []byte {
		t.Helper()
		r := httptest.NewRequest(method, "/worker/"+route, strings.NewReader(body))
		r.Header.Set("X-Review-Host", "host")
		r.Header.Set("Authorization", "Bearer token")
		w := httptest.NewRecorder()
		c.routes().ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, route, w.Code, want, w.Body)
		}
		return w.Body.Bytes()
	}
	claim := func(sha string) string {
		t.Helper()
		var task dispatch
		if err := json.Unmarshal(send("POST", "claim", "", 200), &task); err != nil {
			t.Fatal(err)
		}
		if task.Binding.Thread != thread || task.Job.Binding != key || task.Job.BaseSHA != sha || !validJobID(task.Job.ID) {
			t.Fatalf("wrong reviewer dispatch: %+v", task)
		}
		return "jobs/" + task.Job.ID
	}
	checkReplies := func(endpoint string, want ...int) {
		t.Helper()
		var data struct {
			AuthorReplies []struct {
				ID   int
				Body string
			}
		}
		if err := json.Unmarshal(send("GET", endpoint, "", 200), &data); err != nil {
			t.Fatal(err)
		}
		var got []int
		for _, reply := range data.AuthorReplies {
			if reply.Body != fmt.Sprintf("reply %d", reply.ID) {
				t.Fatalf("unexpected reply: %+v", reply)
			}
			got = append(got, reply.ID)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("got reply IDs %v, want %v", got, want)
		}
	}

	// Upgrading an existing reviewer binding must not replay its historical replies.
	c.reconcile(t.Context())
	c = open()
	if c.db.snapshot().Bindings[key].RepliesSince == 0 || len(c.db.snapshot().Jobs) != 0 {
		t.Fatal("legacy binding must initialize its reply baseline without dispatching")
	}
	if err := c.db.update(func(s *state) error {
		b := s.Bindings[key]
		b.RepliesSince = now.Add(-5 * time.Minute).Unix()
		s.Bindings[key] = b
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Keep the whole batch together while the author is still posting.
	phase.Store(-1)
	c.reconcile(t.Context())
	send("POST", "claim", "", 204)
	phase.Store(1)
	c.reconcile(t.Context())
	c.reconcile(t.Context())
	first := claim(base)
	checkReplies(first, 15, 16)
	phase.Store(2)
	c.reconcile(t.Context())
	checkReplies(first, 15, 16)
	send("POST", "claim", "", 204)
	send("POST", first+"/result", `{"Status":"reviewed"}`, 204)
	c = open()
	c.reconcile(t.Context())
	if len(c.db.snapshot().Jobs) != 2 {
		t.Fatal("repeated polls or restart duplicated the reply batch")
	}

	second := claim(base)
	checkReplies(second, 17)
	phase.Store(1) // The only reply in this batch was deleted.
	send("GET", second, "", 409)
	phase.Store(3)
	c.reconcile(t.Context())
	send("GET", second, "", 409)
	send("POST", second+"/result", `{"Status":"reviewed"}`, 409)
	checkReplies(claim(next))
}
