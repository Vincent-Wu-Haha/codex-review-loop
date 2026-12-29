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
	"time"
)

func TestTrackHistoricalReviewKeepsOriginalReviewer(t *testing.T) {
	for _, scenario := range []string{"manual tracking", "fresh feedback", "review before binding"} {
		t.Run(scenario, func(t *testing.T) { checkHistoricalReviewLifecycle(t, scenario) })
	}
}

func checkHistoricalReviewLifecycle(t *testing.T, scenario string) {
	t.Helper()
	automatic := scenario == "review before binding"
	const name = "example/project"
	const key = name + "#42"
	const id = "7-42-5"
	base := strings.Repeat("a", 40)
	latest := strings.Repeat("b", 40)
	submitted := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	historical := review{ID: 5, User: identity{2, "original-reviewer"}, State: "COMMENT", CommitID: base, SubmittedAt: submitted}
	var updated, ciPassed, reviewsUnavailable atomic.Bool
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
			jsonResponse(w, historical)
		case "/pulls/42/reviews":
			if reviewsUnavailable.Load() {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			jsonResponse(w, []review{
				historical,
				{ID: 6, User: identity{3, "delegate"}, State: "REQUEST_REVIEW", CommitID: base},
				{ID: 7, User: identity{3, "delegate"}, State: "COMMENT", CommitID: base, Dismissed: true, SubmittedAt: submitted},
				{ID: 8, User: identity{1, "author"}, State: "COMMENT", CommitID: base, SubmittedAt: submitted},
				{ID: 9, User: identity{3, "delegate"}, State: "COMMENT", CommitID: base, SubmittedAt: submitted.Add(-time.Hour)},
			})
		case "/issues/42/comments":
			jsonResponse(w, []any{})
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
		if !automatic {
			s.Bindings[key] = binding{Repository: name, Number: 42, Branch: "feature", Host: "workstation", Reviewers: []string{"delegate"}, Requested: true}
		}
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
	if automatic {
		send("/worker/bind", `{"Repository":"example/project","Number":42,"Thread":"01234567-0123-4123-8123-0123456789ab"}`, "worker", http.StatusNoContent)
		reviewsUnavailable.Store(true)
		c.reconcile(t.Context())
		if requests.Load() != 0 || db.snapshot().Bindings[key].Requested {
			t.Fatal("review history must be checked before assigning a reviewer")
		}
		reviewsUnavailable.Store(false)
		c.reconcile(t.Context())
	} else {
		send(path, body, "worker", http.StatusUnauthorized)
		send(path, strings.ReplaceAll(body, "original-reviewer", "delegate"), "admin", http.StatusConflict)
		send(path, body, "admin", http.StatusOK)
		send(path, body, "admin", http.StatusOK)
		if b := db.snapshot().Bindings[key]; b.ReviewerOverride != "original-reviewer" || !slices.Equal(b.Reviewers, []string{"original-reviewer"}) {
			t.Fatal("manual tracking did not pin the original reviewer")
		}
	}
	send("/worker/claim", "", "worker", http.StatusNoContent)
	if s := db.snapshot(); len(s.Jobs) != 1 || s.Jobs[id].Status != "awaiting_update" || s.Jobs[id].Reviewer != "original-reviewer" ||
		!s.Bindings[key].Requested || !slices.Equal(s.Repositories[name].Reviewers, []string{"delegate"}) || requests.Load() != 0 {
		t.Fatal("the historical review did not establish one per-PR review task")
	}
	updated.Store(true)
	c.reconcile(t.Context())
	if j := db.snapshot().Jobs[id]; j.Status != "waiting_for_ci" || j.NewSHA != latest || requests.Load() != 0 {
		t.Fatalf("updated head should wait for CI: %+v", j)
	}
	wantStatus, wantRequests := "review_requested", int32(1)
	if scenario == "fresh feedback" {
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
