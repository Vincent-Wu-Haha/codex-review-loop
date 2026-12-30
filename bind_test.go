package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestBindingCheckAndReopen(t *testing.T) {
	const thread = "01234567-0123-4123-8123-0123456789ab"
	const name = "example/project"
	const token = "fixture-worker-token-123456"
	head := strings.Repeat("a", 40)
	git := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/v1/repos/example/project/pulls/42" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		jsonResponse(w, map[string]any{"state": "open", "head": map[string]any{
			"ref": "work", "sha": head, "repo": map[string]int{"id": 7},
		}})
	}))
	defer git.Close()
	db, err := openStore(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	db.data.Repositories[name] = repository{ID: 7, Name: name, DefaultBranch: "main"}
	c := &controller{db: db, git: gitea{git.URL, "fixture", git.Client()},
		workers: map[string]string{"host": token}, ui: http.NotFoundHandler()}
	relay := httptest.NewServer(c.routes())
	defer relay.Close()
	t.Setenv("REVIEW_PUBLIC_URL", relay.URL)
	t.Setenv("REVIEW_HOST_ID", "host")
	t.Setenv("REVIEW_WORKER_TOKEN", token)
	t.Setenv("CODEX_THREAD_ID", thread)

	for _, role := range []string{"author", "reviewer"} {
		key := bindingKey(name, 42)
		args := []string{"bind", "--repo", name, "--pr", "42"}
		if role == "reviewer" {
			key += reviewerBindingSuffix
			args = append(args, "--reviewer")
		}
		if err := run(t.Context(), append(args, "--check")); err != nil {
			t.Fatal(err)
		}
		if _, exists := db.snapshot().Bindings[key]; exists {
			t.Fatal("check created a binding")
		}
		if err := run(t.Context(), args); err != nil {
			t.Fatal(err)
		}
		original := db.snapshot().Bindings[key]
		head = strings.Repeat("b", 40)
		if role == "reviewer" {
			head = strings.Repeat("c", 40)
		}
		if err := run(t.Context(), args); err != nil || db.snapshot().Bindings[key].ReviewHead != original.ReviewHead {
			t.Fatalf("retry changed the baseline: %v", err)
		}
		c.closeBinding(key)
		if err := run(t.Context(), append(args, "--check")); err != nil || !db.snapshot().Bindings[key].Closed {
			t.Fatalf("check reopened binding: %v", err)
		}
		for _, extra := range [][]string{nil, {"--check"}} {
			other := append(args, "--thread", "11234567-0123-4123-8123-0123456789ab")
			if err := run(t.Context(), append(other, extra...)); err == nil || !strings.Contains(err.Error(), "another session") {
				t.Fatalf("expected conflict for another thread, got %v", err)
			}
		}
		if err := run(t.Context(), args); err != nil {
			t.Fatal(err)
		}
		b := db.snapshot().Bindings[key]
		if b.Closed || b.Thread != thread || (role == "reviewer" && b.ReviewHead != head) {
			t.Fatalf("binding did not reopen: %+v", b)
		}
	}
	if len(db.snapshot().Bindings) != 2 || len(db.snapshot().Jobs) != 0 {
		t.Fatal("expected exactly two bindings and no jobs")
	}
}

func TestLegacyControllerRejectsReviewer(t *testing.T) {
	legacy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Repository, Thread string
			Number             int
		}
		if readJSON(w, r, &input) {
			t.Error("reviewer bind fell back to author")
		}
	}))
	defer legacy.Close()
	t.Setenv("REVIEW_PUBLIC_URL", legacy.URL)
	t.Setenv("REVIEW_HOST_ID", "host")
	t.Setenv("REVIEW_WORKER_TOKEN", "fixture-worker-token-123456")
	t.Setenv("CODEX_THREAD_ID", "01234567-0123-4123-8123-0123456789ab")
	err := run(t.Context(), []string{"bind", "--reviewer", "--repo", "example/project", "--pr", "42"})
	if err == nil || !strings.Contains(err.Error(), "upgrade the controller") {
		t.Fatalf("expected actionable version mismatch, got %v", err)
	}
}
