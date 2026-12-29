package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestDiscussionCommentLifecycle(t *testing.T) {
	const (
		name       = "example/project"
		prURL      = "https://git.example.org/git/example/project/pulls/42"
		key        = name + "#42"
		commentJob = "7-42-c5"
		formalJob  = "7-42-5"
		secret     = "integration-test-hook-secret"
		token      = "integration-test-worker-secret"
		body       = "Re-review passed."
	)
	baseSHA := strings.Repeat("a", 40)
	newSHA := strings.Repeat("b", 40)
	reviewer := identity{ID: 2, Login: "reviewer"}
	var head atomic.Value
	head.Store(baseSHA)
	var commentState atomic.Pointer[discussionComment]
	original := discussionComment{ID: 5, Body: body, User: reviewer, PullURL: prURL, URL: prURL + "#issuecomment-5"}
	commentState.Store(&original)
	git := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/repos/" + name + "/pulls/42":
			jsonResponse(w, map[string]any{
				"state": "open", "html_url": prURL, "user": identity{ID: 1, Login: "author"},
				"head": map[string]any{"ref": "work", "sha": head.Load(), "repo": map[string]int{"id": 7}},
			})
		case "/api/v1/repos/" + name + "/issues/comments/5", "/api/v1/repos/" + name + "/issues/comments/6":
			if current := commentState.Load(); current != nil {
				jsonResponse(w, current)
			} else {
				http.NotFound(w, r)
			}
		default:
			t.Errorf("unexpected Gitea request: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer git.Close()
	db, err := openStore(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.update(func(s *state) error {
		s.Repositories[name] = repository{ID: 7, Name: name, DefaultBranch: "main", Reviewers: []string{reviewer.Login}}
		s.Bindings[key] = binding{Repository: name, Number: 42, Branch: "work", Host: "workstation", Requested: true}
		s.Jobs[formalJob] = job{ID: formalJob, Binding: key, ReviewID: 5, BaseSHA: baseSHA, Status: "no_changes"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	c := &controller{db: db, git: gitea{git.URL, "token", git.Client()}, hookSecret: secret,
		workers: map[string]string{"workstation": token}, ui: http.NotFoundHandler()}
	handler := c.routes()
	send := func(method, path, payload, header, event string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(payload))
		if event != "" {
			digest := hmac.New(sha256.New, []byte(secret))
			digest.Write([]byte(payload))
			r.Header.Set("X-Gitea-Signature", hex.EncodeToString(digest.Sum(nil)))
			r.Header.Set(header, event)
		}
		r.Header.Set("X-Review-Host", "workstation")
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s returned %d, want %d: %s", method, path, w.Code, want, w.Body)
		}
		return w
	}
	const hook = "/webhooks/gitea"
	const details = "/worker/jobs/" + commentJob
	const legacy = `{"action":"created","is_pull":true,"issue":{"number":42},
		"repository":{"id":7,"full_name":"example/project"},"sender":{"id":2,"login":"reviewer"},
		"comment":{"id":5,"body":"Re-review passed."}}`
	modern := strings.Replace(legacy, `"issue":`, `"pull_request":{"number":42,"head":{"sha":"`+baseSHA+`"}},"issue":`, 1)
	send(http.MethodPost, hook, modern, "", "", http.StatusUnauthorized)
	for _, payload := range []string{
		strings.Replace(modern, `"is_pull":true`, `"is_pull":false`, 1),
		strings.Replace(modern, `"action":"created"`, `"action":"edited"`, 1),
		strings.Replace(modern, `"action":"created"`, `"action":"deleted"`, 1),
		strings.Replace(modern, `"id":2,"login":"reviewer"`, `"id":1,"login":"author"`, 1),
		strings.Replace(modern, `"login":"reviewer"`, `"login":"outsider"`, 1),
		strings.Replace(modern, baseSHA, newSHA, 1),
		strings.Replace(modern, body, "Mismatched payload", 1),
	} {
		send(http.MethodPost, hook, payload, "X-Gitea-Event-Type", "pull_request_comment", http.StatusNoContent)
	}
	moved := original
	moved.PullURL = strings.Replace(prURL, "42", "43", 1)
	commentState.Store(&moved)
	send(http.MethodPost, hook, modern, "X-Gitea-Event-Type", "pull_request_comment", http.StatusNoContent)
	commentState.Store(&original)
	send(http.MethodPost, hook, modern, "X-Gitea-Event-Type", "pull_request_comment", http.StatusAccepted)
	send(http.MethodPost, hook, legacy, "X-Gitea-Event", "issue_comment", http.StatusNoContent)
	if jobs := db.snapshot().Jobs; len(jobs) != 2 || jobs[formalJob].ReviewID != 5 || !validJobID(commentJob) {
		t.Fatalf("comment did not deduplicate separately from formal review: %+v", jobs)
	}
	send(http.MethodPost, "/worker/claim", "", "", "", http.StatusOK)
	w := send(http.MethodGet, details, "", "", "", http.StatusOK)
	var task feedback
	if err := json.Unmarshal(w.Body.Bytes(), &task); err != nil || task.Job.BaseSHA != baseSHA ||
		task.DiscussionComment == nil || task.DiscussionComment.Body != body || task.Review != nil {
		t.Fatalf("unexpected discussion task: %s (%v)", w.Body, err)
	}
	edited := original
	edited.Body = "The conclusion changed."
	commentState.Store(&edited)
	send(http.MethodGet, details, "", "", "", http.StatusConflict)
	commentState.Store(nil)
	send(http.MethodGet, details, "", "", "", http.StatusConflict)
	commentState.Store(&original)
	head.Store(newSHA)
	send(http.MethodGet, details, "", "", "", http.StatusConflict)
	head.Store(baseSHA)
	send(http.MethodPost, details+"/result", `{"Status":"no_changes"}`, "", "", http.StatusNoContent)
	if status := c.observeReviewHead(db.snapshot().Jobs[commentJob], newSHA).Status; status != "no_changes" {
		t.Fatalf("later push changed a completed discussion job to %q", status)
	}

	next := original
	next.ID = 6
	commentState.Store(&next)
	send(http.MethodPost, hook, strings.Replace(legacy, `"id":5`, `"id":6`, 1), "X-Gitea-Event", "issue_comment", http.StatusAccepted)
	queued := db.snapshot().Jobs["7-42-c6"]
	if queued.BaseSHA != baseSHA || c.observeReviewHead(queued, newSHA).Status != "stale" {
		t.Fatalf("legacy delivery did not queue against the verified head: %+v", queued)
	}
}
