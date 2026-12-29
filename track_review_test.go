package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestTrackHistoricalReviewKeepsOriginalReviewer(t *testing.T) {
	t.Run("requests re-review after CI", func(t *testing.T) { checkHistoricalReviewLifecycle(t, false) })
	t.Run("fresh feedback supersedes historical review", func(t *testing.T) { checkHistoricalReviewLifecycle(t, true) })
}

func checkHistoricalReviewLifecycle(t *testing.T, newerFeedback bool) {
	t.Helper()
	const name = "example/project"
	const key = name + "#42"
	const id = "7-42-5"
	base := strings.Repeat("a", 40)
	latest := strings.Repeat("b", 40)
	var updated, ciPassed atomic.Bool
	var requests atomic.Int32
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, "/api/v1/repos/"+name) {
		case "/pulls/42":
			head := base
			if updated.Load() {
				head = latest
			}
			jsonResponse(w, map[string]any{
				"state": "open", "user": identity{1, "author"},
				"requested_reviewers": []identity{{2, "original-reviewer"}},
				"head":                map[string]any{"ref": "feature", "sha": head, "repo": map[string]int{"id": 7}},
			})
		case "/pulls/42/reviews/5":
			jsonResponse(w, review{ID: 5, User: identity{2, "original-reviewer"}, State: "COMMENT", CommitID: base})
		case "/commits/" + latest + "/status":
			state := "pending"
			if ciPassed.Load() {
				state = "success"
			}
			jsonResponse(w, map[string]string{"state": state})
		case "/pulls/42/requested_reviewers":
			var body struct{ Reviewers []string }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !slices.Equal(body.Reviewers, []string{"original-reviewer"}) {
				t.Errorf("re-review went to the wrong reviewer: %v, %v", body.Reviewers, err)
			}
			requests.Add(1)
			w.WriteHeader(http.StatusCreated)
		default:
			t.Errorf("unexpected Gitea request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer fake.Close()
	db, err := openStore(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.update(func(s *state) error {
		s.Repositories[name] = repository{ID: 7, Name: name, DefaultBranch: "main", Reviewers: []string{"delegate"}}
		s.Bindings[key] = binding{Repository: name, Number: 42, Branch: "feature", Host: "workstation", Reviewers: []string{"delegate"}, Requested: true}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	c := &controller{db: db, git: gitea{fake.URL, "fixture", fake.Client()}, requireCI: true,
		adminPassword: "fixture-admin", workers: map[string]string{"workstation": "fixture-worker"}, ui: http.NotFoundHandler()}
	handler := c.routes()
	send := func(path, body, access string, want int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		if access == "admin" {
			req.SetBasicAuth("admin", c.adminPassword)
		}
		if access == "worker" {
			req.Header.Set("Authorization", "Bearer fixture-worker")
			req.Header.Set("X-Review-Host", "workstation")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s returned %d, want %d: %s", path, w.Code, want, w.Body)
		}
	}
	const path = "/admin/track-review"
	const body = `{"Repository":"example/project","Number":42,"ReviewID":5,"Reviewer":"original-reviewer"}`
	send(path, body, "worker", http.StatusUnauthorized)
	send(path, strings.ReplaceAll(body, "original-reviewer", "delegate"), "admin", http.StatusConflict)
	send(path, body, "admin", http.StatusOK)
	send(path, body, "admin", http.StatusOK)
	send("/worker/claim", "", "worker", http.StatusNoContent)
	if s := db.snapshot(); len(s.Jobs) != 1 || s.Jobs[id].Status != "awaiting_update" ||
		!slices.Equal(s.Bindings[key].Reviewers, []string{"original-reviewer"}) || !slices.Equal(s.Repositories[name].Reviewers, []string{"delegate"}) {
		t.Fatal("the historical review did not establish one per-PR review task")
	}
	updated.Store(true)
	c.reconcile(t.Context())
	if j := db.snapshot().Jobs[id]; j.Status != "waiting_for_ci" || j.NewSHA != latest || requests.Load() != 0 {
		t.Fatalf("updated head should wait for CI: %+v", j)
	}
	wantStatus, wantRequests := "review_requested", int32(1)
	if newerFeedback {
		const newerID = "7-42-6"
		if err := db.update(func(s *state) error {
			s.Jobs[newerID] = job{ID: newerID, Binding: key, ReviewID: 6, Reviewer: "original-reviewer", BaseSHA: latest, Status: "queued"}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		wantStatus, wantRequests = "stale", 0
	}
	ciPassed.Store(true)
	c.reconcile(t.Context())
	c.reconcile(t.Context())
	if j := db.snapshot().Jobs[id]; j.Status != wantStatus || requests.Load() != wantRequests {
		t.Fatalf("wanted %s and %d re-review requests after CI, got %+v and %d", wantStatus, wantRequests, j, requests.Load())
	}
}
