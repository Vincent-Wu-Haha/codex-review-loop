package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRepositoryCreateAndUpdate(t *testing.T) {
	var hookWrites atomic.Int32
	git := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /git/api/v1/repos/example/project":
			jsonResponse(w, map[string]int{"id": 7})
		case "GET /git/api/v1/repos/example/project/hooks":
			if hookWrites.Load() > 0 {
				jsonResponse(w, []any{map[string]any{
					"id": 9, "config": map[string]string{"url": "https://relay.example.org/webhooks/gitea"},
				}})
			} else {
				jsonResponse(w, []any{})
			}
		case "POST /git/api/v1/repos/example/project/hooks", "PATCH /git/api/v1/repos/example/project/hooks/9":
			hookWrites.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected Gitea request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer git.Close()

	db, err := openStore(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	c := &controller{
		db: db, git: gitea{git.URL + "/git", "gitea-test-token", git.Client()},
		webhookURL: "https://relay.example.org/webhooks/gitea", adminPassword: "local-test-admin",
		ui: http.NotFoundHandler(),
	}
	handler := c.routes()
	send := func(method, endpoint, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, endpoint, strings.NewReader(body))
		req.SetBasicAuth("admin", c.adminPassword)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response
	}
	const endpoint = "/admin/repositories"
	const update = `{"Mode":"update","Repository":"example/project","Reviewers":"editor"}`
	if got := send("POST", endpoint, update); got.Code != http.StatusNotFound {
		t.Fatalf("update of absent repository returned %d: %s", got.Code, got.Body)
	}

	results := make(chan int, 2)
	for _, name := range []string{"example/project", git.URL + "/git/Example/project.git"} {
		go func() {
			results <- send("POST", endpoint, `{"Mode":"create","Repository":"`+name+`","Reviewers":"reviewer"}`).Code
		}()
	}
	codes := []int{<-results, <-results}
	slices.Sort(codes)
	if !slices.Equal(codes, []int{http.StatusNoContent, http.StatusConflict}) || hookWrites.Load() != 1 {
		t.Fatalf("concurrent creates returned %v and performed %d webhook writes", codes, hookWrites.Load())
	}
	if got := send("POST", endpoint, update); got.Code != http.StatusNoContent {
		t.Fatalf("update returned %d: %s", got.Code, got.Body)
	}
	var dashboard struct {
		GiteaURL     string
		Repositories map[string]repository
	}
	response := send("GET", "/admin/state", "")
	if err := json.Unmarshal(response.Body.Bytes(), &dashboard); err != nil {
		t.Fatal(err)
	}
	if dashboard.GiteaURL != git.URL+"/git" || !slices.Equal(dashboard.Repositories["example/project"].Reviewers, []string{"editor"}) {
		t.Fatalf("dashboard did not include the Gitea base URL and updated repository: %+v", dashboard)
	}
}

func TestReviewLifecycle(t *testing.T) {
	const (
		thread = "01234567-0123-4123-8123-0123456789ab"
		hook   = "integration-test-hook-secret"
		token  = "integration-test-worker-secret"
	)
	baseSHA := strings.Repeat("a", 40)
	newSHA := strings.Repeat("b", 40)
	head, ci, draft := baseSHA, "pending", true
	reviewRequests := 0
	hooks := 0
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "token gitea-test-token" {
			http.Error(w, "wrong credential", http.StatusUnauthorized)
			return
		}
		path := strings.TrimPrefix(r.URL.Path, "/api/v1/repos/example/project")
		switch path {
		case "":
			jsonResponse(w, map[string]int{"id": 7})
		case "/hooks":
			if r.Method == "GET" {
				jsonResponse(w, []any{})
			} else {
				hooks++
				w.WriteHeader(http.StatusCreated)
			}
		case "/pulls/42":
			jsonResponse(w, map[string]any{
				"state": "open", "draft": draft, "user": identity{1, "author"},
				"head": map[string]any{"ref": "work", "sha": head, "repo": map[string]int{"id": 7}},
			})
		case "/pulls/42/requested_reviewers":
			reviewRequests++
			w.WriteHeader(http.StatusCreated)
		case "/pulls/42/reviews":
			jsonResponse(w, []review{{ID: 5, User: identity{2, "reviewer"}, State: "REQUEST_CHANGES", CommitID: baseSHA, Body: "Please cover the edge case."}})
		case "/pulls/42/reviews/5":
			jsonResponse(w, review{ID: 5, User: identity{2, "reviewer"}, State: "REQUEST_CHANGES", CommitID: baseSHA, Body: "Please cover the edge case."})
		case "/pulls/42/reviews/5/comments":
			jsonResponse(w, []comment{{Path: "example.go", Body: "Exercise the empty argument."}})
		case "/commits/" + newSHA + "/status":
			jsonResponse(w, struct{ State string }{ci})
		default:
			t.Errorf("unexpected Gitea request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer fake.Close()

	path := filepath.Join(t.TempDir(), "state.json")
	db, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	c := &controller{
		db: db, git: gitea{fake.URL, "gitea-test-token", httpClient()}, hookSecret: hook,
		webhookURL: "https://relay.example.org/webhooks/gitea", adminPassword: "local-test-admin",
		workers: map[string]string{"workstation": token}, requireCI: true,
		ui: http.NotFoundHandler(),
	}
	handler := c.routes()

	send := func(method, endpoint, body, access string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, endpoint, strings.NewReader(body))
		switch access {
		case "admin":
			req.SetBasicAuth("admin", c.adminPassword)
		case "worker":
			req.Header.Set("X-Review-Host", "workstation")
			req.Header.Set("Authorization", "Bearer "+token)
		case "webhook":
			sig := hmac.New(sha256.New, []byte(hook))
			sig.Write([]byte(body))
			req.Header.Set("X-Gitea-Signature", hex.EncodeToString(sig.Sum(nil)))
			req.Header.Set("X-Gitea-Event-Type", "pull_request_review_rejected")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s returned %d, want %d: %s", method, endpoint, w.Code, want, w.Body)
		}
		return w
	}

	send("POST", "/admin/repositories", `{"Repository":"example/project","Reviewers":"reviewer"}`, "admin", 204)
	if hooks != 1 {
		t.Fatal("expected one Gitea webhook")
	}
	send("POST", "/worker/bind", `{"Repository":"example/project","Number":42,"Thread":"`+thread+`"}`, "worker", 204)
	c.reconcile(context.Background())
	if reviewRequests != 0 {
		t.Fatal("a draft received a review request")
	}
	draft = false
	c.reconcile(context.Background())
	if reviewRequests != 1 {
		t.Fatal("a ready PR should be assigned one reviewer")
	}

	payload := `{"action":"reviewed","number":42,"repository":{"id":7,"full_name":"example/project"},
		"sender":{"id":2,"login":"reviewer"},"review":{"content":"Please cover the edge case."}}`
	send("POST", "/webhooks/gitea", payload, "", 401)
	send("POST", "/webhooks/gitea", strings.ReplaceAll(payload, `"login":"reviewer"`, `"login":"outsider"`), "webhook", 204)
	send("POST", "/worker/claim", "", "worker", 204)
	send("POST", "/webhooks/gitea", payload, "webhook", 202)
	send("POST", "/webhooks/gitea", payload, "webhook", 202)

	restored, err := openStore(path)
	if err != nil || len(restored.snapshot().Jobs) != 1 {
		t.Fatalf("expected one persisted job from duplicate deliveries: %v", err)
	}
	w := send("POST", "/worker/claim", "", "worker", 200)
	var task dispatch
	if err := json.Unmarshal(w.Body.Bytes(), &task); err != nil || task.Binding.Thread != thread {
		t.Fatalf("job did not resolve to the original Codex thread: %v", err)
	}
	send("POST", "/worker/claim", "", "worker", 204)
	w = send("GET", "/worker/jobs/"+task.Job.ID, "", "worker", 200)
	if !strings.Contains(w.Body.String(), "Exercise the empty argument.") {
		t.Fatal("missing inline feedback")
	}
	endpoint := "/worker/jobs/" + task.Job.ID + "/result"
	send("POST", endpoint, `{"Status":"updated","SHA":"`+newSHA+`"}`, "worker", 409)
	head = newSHA
	send("POST", endpoint, `{"Status":"updated","SHA":"`+newSHA+`"}`, "worker", 204)
	send("POST", endpoint, `{"Status":"updated","SHA":"`+newSHA+`"}`, "worker", 204)
	c.reconcile(context.Background())
	if reviewRequests != 1 {
		t.Fatal("re-review was requested before CI passed")
	}
	ci = "success"
	c.reconcile(context.Background())
	c.reconcile(context.Background())
	if reviewRequests != 2 || c.db.snapshot().Jobs[task.Job.ID].Status != "review_requested" {
		t.Fatal("expected one re-review request after passing CI")
	}
}

func TestAuthorPushWaitsForLatestHeadCI(t *testing.T) {
	const name = "example/project"
	const key = name + "#42"
	base := strings.Repeat("a", 40)
	first := strings.Repeat("b", 40)
	latest := strings.Repeat("c", 40)
	var head atomic.Value
	head.Store(base)
	var green atomic.Bool
	var requests atomic.Int32
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, "/api/v1/repos/"+name) {
		case "/pulls/42":
			jsonResponse(w, map[string]any{
				"state": "open", "user": identity{1, "author"},
				"head": map[string]any{"ref": "work", "sha": head.Load(), "repo": map[string]int{"id": 7}},
			})
		case "/commits/" + first + "/status":
			jsonResponse(w, map[string]string{"state": "pending"})
		case "/commits/" + latest + "/status":
			status := "pending"
			if green.Load() {
				status = "success"
			}
			jsonResponse(w, map[string]string{"state": status})
		case "/pulls/42/requested_reviewers":
			var body struct{ Reviewers []string }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !slices.Equal(body.Reviewers, []string{"reviewer"}) {
				t.Errorf("unexpected reviewers: %v, %v", body.Reviewers, err)
			}
			requests.Add(1)
			w.WriteHeader(http.StatusCreated)
		default:
			t.Errorf("unexpected Gitea request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer fake.Close()
	path := filepath.Join(t.TempDir(), "state.json")
	db, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	err = db.update(func(s *state) error {
		s.Repositories[name] = repository{ID: 7, Name: name, DefaultBranch: "main"}
		s.Bindings[key] = binding{Repository: name, Number: 42, Branch: "work", Requested: true}
		s.Jobs["old"] = job{ID: "old", Binding: key, ReviewID: 4, Reviewer: "reviewer", BaseSHA: base, Status: "queued"}
		s.Jobs["new"] = job{ID: "new", Binding: key, ReviewID: 5, Reviewer: "reviewer", BaseSHA: base, Status: "dispatched"}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	c := &controller{db: db, git: gitea{fake.URL, "token", fake.Client()}, requireCI: true}
	c.reconcile(t.Context())
	if got := db.snapshot().Jobs["new"].Status; got != "dispatched" {
		t.Fatalf("unchanged head changed job to %q", got)
	}
	head.Store(first)
	c.reconcile(t.Context())
	if got := db.snapshot().Jobs["new"]; got.Status != "waiting_for_ci" || got.NewSHA != first || requests.Load() != 0 {
		t.Fatalf("first push did not wait for CI: %+v, %d requests", got, requests.Load())
	}
	head.Store(latest)
	c.reconcile(t.Context())
	if got := db.snapshot().Jobs["new"]; got.Status != "waiting_for_ci" || got.NewSHA != latest || requests.Load() != 0 {
		t.Fatalf("second push did not switch CI heads: %+v, %d requests", got, requests.Load())
	}
	green.Store(true)
	c.reconcile(t.Context())
	c.reconcile(t.Context())
	if got := db.snapshot().Jobs["new"]; got.Status != "review_requested" || requests.Load() != 1 || db.snapshot().Jobs["old"].Status != "stale" {
		t.Fatalf("latest head should receive one re-review: %+v, %d requests", got, requests.Load())
	}
}
