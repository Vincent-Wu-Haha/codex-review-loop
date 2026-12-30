package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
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
					"events": []string{"release", "pull_request_review"}, "branch_filter": "main",
				}})
			} else {
				jsonResponse(w, []any{})
			}
		case "POST /git/api/v1/repos/example/project/hooks", "PATCH /git/api/v1/repos/example/project/hooks/9":
			var received struct {
				Events       []string
				BranchFilter string `json:"branch_filter"`
			}
			if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
				t.Error(err)
			}
			expected := []string{"pull_request_review", "pull_request_sync", "pull_request_comment"}
			filter := ""
			if r.Method == "PATCH" {
				expected = append(expected, "release")
				filter = "main"
			}
			if !slices.Equal(received.Events, expected) || received.BranchFilter != filter {
				t.Errorf("unexpected hook %s configuration: %+v", r.Method, received)
			}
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
	t.Run("after assignment", func(t *testing.T) { checkReviewLifecycle(t, false) })
	t.Run("before first poll", func(t *testing.T) { checkReviewLifecycle(t, true) })
}

func checkReviewLifecycle(t *testing.T, beforeFirstPoll bool) {
	t.Helper()
	const (
		thread = "01234567-0123-4123-8123-0123456789ab"
		hook   = "integration-test-hook-secret"
		token  = "integration-test-worker-secret"
	)
	baseSHA := strings.Repeat("a", 40)
	newSHA := strings.Repeat("b", 40)
	feedback := review{ID: 5, User: identity{2, "reviewer"}, State: "REQUEST_CHANGES", CommitID: baseSHA, Body: "Please cover the edge case."}
	approval := review{ID: 6, User: identity{2, "reviewer"}, State: "APPROVED", CommitID: newSHA, Body: "Looks good."}
	head, ci, draft := baseSHA, "pending", !beforeFirstPoll
	var reviews []review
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
			jsonResponse(w, reviews)
		case "/issues/42/comments":
			jsonResponse(w, []any{})
		case "/pulls/42/reviews/5":
			jsonResponse(w, feedback)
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
		case "webhook", "approval":
			sig := hmac.New(sha256.New, []byte(hook))
			sig.Write([]byte(body))
			req.Header.Set("X-Gitea-Signature", hex.EncodeToString(sig.Sum(nil)))
			req.Header.Set("X-Gitea-Event-Type", "pull_request_review_rejected")
			if access == "approval" {
				req.Header.Set("X-Gitea-Event-Type", "pull_request_review_approved")
			}
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s returned %d, want %d: %s", method, endpoint, w.Code, want, w.Body)
		}
		return w
	}

	send("POST", "/admin/repositories", `{"Repository":"example/project","Reviewers":"assigned-reviewer"}`, "admin", 204)
	if hooks != 1 {
		t.Fatal("expected one Gitea webhook")
	}
	send("POST", "/worker/bind", `{"Repository":"example/project","Number":42,"Thread":"`+thread+`"}`, "worker", 204)
	initialRequests := 0
	if !beforeFirstPoll {
		c.reconcile(t.Context())
		if reviewRequests != 0 {
			t.Fatal("a draft received a review request")
		}
		draft = false
		c.reconcile(t.Context())
		initialRequests = 1
		if reviewRequests != initialRequests {
			t.Fatal("a ready PR should be assigned one reviewer")
		}
	}

	payload := `{"action":"reviewed","number":42,"repository":{"id":7,"full_name":"example/project"},
		"sender":{"id":2,"login":"reviewer"},"review":{"content":"Please cover the edge case."}}`
	reviews = append(reviews, feedback)
	send("POST", "/webhooks/gitea", payload, "", 401)
	send("POST", "/webhooks/gitea", strings.ReplaceAll(payload, `"login":"reviewer"`, `"login":"outsider"`), "webhook", 204)
	send("POST", "/webhooks/gitea", strings.ReplaceAll(payload, `"id":2,"login":"reviewer"`, `"id":1,"login":"author"`), "webhook", 204)
	send("POST", "/worker/claim", "", "worker", 204)
	send("POST", "/webhooks/gitea", payload, "webhook", 202)
	send("POST", "/webhooks/gitea", payload, "webhook", 202)

	// Polling discovers the same review and must preserve the queued author job.
	c.reconcile(t.Context())
	restored, err := openStore(path)
	if err != nil || len(restored.snapshot().Jobs) != 1 {
		t.Fatalf("expected one persisted job from duplicate deliveries: %v", err)
	}
	w := send("POST", "/worker/claim", "", "worker", 200)
	var task dispatch
	if err := json.Unmarshal(w.Body.Bytes(), &task); err != nil || task.Binding.Thread != thread {
		t.Fatalf("job did not resolve to the original Codex thread: %v", err)
	}
	checkCodexSkill(t, task, "gitea-commit-loop")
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
	if reviewRequests != initialRequests {
		t.Fatal("re-review was requested before CI passed")
	}
	ci = "success"
	c.reconcile(context.Background())
	c.reconcile(context.Background())
	if reviewRequests != initialRequests+1 || c.db.snapshot().Jobs[task.Job.ID].Status != "review_requested" {
		t.Fatal("expected one re-review request after passing CI")
	}
	send("POST", "/webhooks/gitea", payload, "webhook", 204)
	reviews = append(reviews, approval)
	send("POST", "/webhooks/gitea", strings.ReplaceAll(payload, feedback.Body, approval.Body), "approval", 202)
	w = send("POST", "/worker/claim", "", "worker", 200)
	if err := json.Unmarshal(w.Body.Bytes(), &task); err != nil || task.Job.ReviewID != approval.ID ||
		task.Job.BaseSHA != newSHA || task.Binding.Thread != thread {
		t.Fatalf("approval on the new head did not reach the same authoring session: %+v, %v", task, err)
	}
}

func TestReviewerSessionTracksLatestHead(t *testing.T) {
	const name = "example/project"
	const reviewerThread = "01234567-0123-4123-8123-0123456789ab"
	const authorThread = "11234567-0123-4123-8123-0123456789ab"
	const token = "fixture-worker-token-123456"
	base := strings.Repeat("a", 40)
	first := strings.Repeat("b", 40)
	second := strings.Repeat("c", 40)
	var head atomic.Value
	head.Store(base)
	git := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/repos/"+name+"/pulls/42/reviews" {
			jsonResponse(w, []review{})
			return
		}
		if r.URL.Path != "/api/v1/repos/"+name+"/pulls/42" {
			t.Errorf("unexpected Gitea request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		jsonResponse(w, map[string]any{
			"state": "open", "user": identity{1, "author"},
			"head": map[string]any{"ref": "work", "sha": head.Load(), "repo": map[string]int{"id": 7}},
		})
	}))
	defer git.Close()
	path := filepath.Join(t.TempDir(), "state.json")
	db, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.update(func(s *state) error {
		s.Repositories[name] = repository{ID: 7, Name: name, DefaultBranch: "main"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	c := &controller{db: db, git: gitea{git.URL, "fixture", git.Client()}, hookSecret: "fixture-hook",
		workers: map[string]string{"reviewer": token, "author": "author-token"}, ui: http.NotFoundHandler(), requireCI: true}
	relay := httptest.NewServer(c.routes())
	defer relay.Close()
	t.Setenv("REVIEW_PUBLIC_URL", relay.URL)
	t.Setenv("REVIEW_HOST_ID", "reviewer")
	t.Setenv("REVIEW_WORKER_TOKEN", token)
	t.Setenv("CODEX_THREAD_ID", reviewerThread)
	if err := run(t.Context(), []string{"bind", "--reviewer", "--repo", name, "--pr", "42"}); err != nil {
		t.Fatal(err)
	}
	send := func(method, path, body, host string, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if host != "" {
			req.Header.Set("X-Review-Host", host)
			req.Header.Set("Authorization", "Bearer "+c.workers[host])
		} else {
			signature := hmac.New(sha256.New, []byte(c.hookSecret))
			signature.Write([]byte(body))
			req.Header.Set("X-Gitea-Signature", hex.EncodeToString(signature.Sum(nil)))
			req.Header.Set("X-Gitea-Event-Type", "pull_request_sync")
		}
		w := httptest.NewRecorder()
		c.routes().ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s %s from %q returned %d, want %d: %s", method, path, host, w.Code, status, w.Body)
		}
		return w
	}
	c.reconcile(t.Context())
	send("POST", "/worker/claim", "", "reviewer", 204)
	payload := `{"action":"synchronized","number":42,"repository":{"id":7,"full_name":"example/project"},"sender":{"id":1},"commit_id":"` + base + `"}`
	head.Store(first)
	send("POST", "/webhooks/gitea", payload, "", 202)
	c.reconcileQueued(t.Context())
	send("POST", "/worker/bind", `{"Repository":"example/project","Number":42,"Thread":"`+authorThread+`"}`, "author", 204)
	send("POST", "/webhooks/gitea", payload, "", 202)
	c.reconcileQueued(t.Context())
	send("POST", "/worker/claim", "", "author", 204)
	claim := func(expected string) dispatch {
		t.Helper()
		w := send("POST", "/worker/claim", "", "reviewer", 200)
		var task dispatch
		if err := json.Unmarshal(w.Body.Bytes(), &task); err != nil || task.Binding.Thread != reviewerThread ||
			task.Job.BaseSHA != expected || !validJobID(task.Job.ID) {
			t.Fatalf("unexpected reviewer task: %+v, %v", task, err)
		}
		return task
	}
	task := claim(first)
	checkCodexSkill(t, task, "gitea-review-loop")
	endpoint := "/worker/jobs/" + task.Job.ID
	send("GET", endpoint, "", "author", 404)
	send("GET", endpoint, "", "reviewer", 200)
	send("POST", endpoint+"/result", `{"Status":"updated","SHA":"`+first+`"}`, "reviewer", 400)

	head.Store(second)
	c.reconcile(t.Context())
	send("GET", endpoint, "", "reviewer", 409)
	send("POST", endpoint+"/result", `{"Status":"reviewed"}`, "reviewer", 409)
	send("POST", endpoint+"/result", `{"Status":"stale"}`, "reviewer", 204)
	fresh := claim(second)
	finish := "/worker/jobs/" + fresh.Job.ID + "/result"
	send("POST", finish, `{"Status":"reviewed"}`, "reviewer", 204)
	send("POST", finish, `{"Status":"reviewed"}`, "reviewer", 204)
	send("POST", "/worker/claim", "", "reviewer", 204)

	restored, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if state := restored.snapshot(); len(state.Bindings) != 2 || len(state.Jobs) != 2 || state.Jobs[fresh.Job.ID].Status != "reviewed" {
		t.Fatalf("unexpected persisted review loop state: %+v", state)
	}
}

func checkCodexSkill(t *testing.T, task dispatch, skill string) {
	t.Helper()
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		jsonResponse(w, task)
	}))
	defer relay.Close()
	dir := t.TempDir()
	codex := filepath.Join(dir, "codex")
	args := filepath.Join(dir, "args")
	t.Setenv("REVIEW_TEST_CODEX_ARGS", args)
	if err := os.WriteFile(codex, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$REVIEW_TEST_CODEX_ARGS\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	worker := workerClient{base: relay.URL, token: "fixture-worker", client: relay.Client()}
	if err := worker.dispatch(t.Context(), codex, ""); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(args)
	if err != nil || !strings.Contains(string(data), "queue\n--thread\n"+task.Binding.Thread+"\n--resume") ||
		!strings.Contains(string(data), "Use the "+skill+" skill.") {
		t.Fatalf("wrong Codex dispatch: %s (%v)", data, err)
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
		case "/pulls/42/reviews", "/issues/42/comments":
			jsonResponse(w, []any{})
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

func TestReReviewChecksGiteaBeforeSending(t *testing.T) {
	const name = "example/project"
	const key = name + "#42"
	base := strings.Repeat("a", 40)
	head := "c3e0c5b" + strings.Repeat("b", 33)
	reviewer := identity{2, "eleven"}
	approval := review{ID: 6, User: reviewer, State: "APPROVED", CommitID: head}
	oldApproval := review{ID: 6, User: reviewer, State: "APPROVED", CommitID: base}
	for _, tc := range []struct {
		name            string
		reviews         []review
		comment         string
		commentUser     identity
		commentsOffline bool
		pendingFeishu   bool
		wantStatus      string
		wantFeishu      string
		wantRequests    int32
		wantMessages    int32
	}{
		{name: "formal approval without a webhook", reviews: []review{approval}, wantStatus: "reviewed"},
		{name: "approval in PR conversation", comment: "✅ 复审通过（c3e0c5b）。上轮两条行评均已解决。", commentUser: reviewer, wantStatus: "reviewed"},
		{name: "approval after request but before Feishu", comment: "✅ 复审通过（c3e0c5b）。", commentUser: reviewer, pendingFeishu: true,
			wantStatus: "review_requested", wantFeishu: "superseded"},
		{name: "older commit was approved", reviews: []review{oldApproval}, comment: "✅ 复审通过（aaaaaaa）。", commentUser: reviewer,
			wantStatus: "review_requested", wantFeishu: "sent", wantRequests: 1, wantMessages: 1},
		{name: "comment from a different user", comment: "复审通过（c3e0c5b）。", commentUser: identity{3, "another-reviewer"},
			wantStatus: "review_requested", wantFeishu: "sent", wantRequests: 1, wantMessages: 1},
		{name: "quoted approval is not a conclusion", comment: "> 复审通过（c3e0c5b）。\n\n还有问题。", commentUser: reviewer,
			wantStatus: "review_requested", wantFeishu: "sent", wantRequests: 1, wantMessages: 1},
		{name: "comments unavailable", commentsOffline: true, wantStatus: "waiting_for_ci"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests, messages atomic.Int32
			fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + strings.TrimPrefix(r.URL.Path, "/api/v1/repos/"+name) {
				case "GET /pulls/42":
					jsonResponse(w, map[string]any{"state": "open", "user": identity{1, "author"},
						"head": map[string]any{"ref": "work", "sha": head, "repo": map[string]int{"id": 7}}})
				case "GET /commits/" + head + "/status":
					jsonResponse(w, map[string]string{"state": "success"})
				case "GET /pulls/42/reviews":
					jsonResponse(w, tc.reviews)
				case "GET /issues/42/comments":
					if tc.commentsOffline {
						w.WriteHeader(http.StatusBadGateway)
						return
					}
					var comments []map[string]any
					if tc.comment != "" {
						comments = append(comments, map[string]any{"id": 13, "body": tc.comment, "user": tc.commentUser})
					}
					jsonResponse(w, comments)
				case "POST /pulls/42/requested_reviewers":
					requests.Add(1)
					w.WriteHeader(http.StatusCreated)
				case "POST /feishu":
					messages.Add(1)
					jsonResponse(w, map[string]int{"code": 0})
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer fake.Close()
			db, err := openStore(filepath.Join(t.TempDir(), "state.json"))
			if err != nil {
				t.Fatal(err)
			}
			j := job{ID: "7-42-5", Binding: key, ReviewID: 5, Reviewer: reviewer.Login, BaseSHA: base, NewSHA: head, Status: "waiting_for_ci"}
			if tc.pendingFeishu {
				j.Status, j.FeishuStatus = "review_requested", "pending"
			}
			if err := db.update(func(s *state) error {
				s.Repositories[name] = repository{ID: 7, Name: name, DefaultBranch: "main"}
				s.Bindings[key] = binding{Repository: name, Number: 42, Branch: "work", Requested: true}
				s.Jobs[j.ID] = j
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			c := &controller{db: db, git: gitea{fake.URL, "token", fake.Client()}, requireCI: true,
				feishu: &feishuNotifier{client: fake.Client(), hookURL: fake.URL + "/feishu"}}
			for range 3 {
				c.reconcile(t.Context())
			}
			got := db.snapshot().Jobs[j.ID]
			if got.Status != tc.wantStatus || got.FeishuStatus != tc.wantFeishu || requests.Load() != tc.wantRequests || messages.Load() != tc.wantMessages {
				t.Errorf("got status %q, Feishu %q, %d requests and %d messages. Want %q, %q, %d and %d",
					got.Status, got.FeishuStatus, requests.Load(), messages.Load(), tc.wantStatus, tc.wantFeishu, tc.wantRequests, tc.wantMessages)
			}
		})
	}
}

func TestSyncWebhookChecksBoundPRBeforePoll(t *testing.T) {
	const repo = "example/project"
	key := bindingKey(repo, 42)
	base := strings.Repeat("a", 40)
	latest := strings.Repeat("b", 40)
	var checks, pendingChecks, requests atomic.Int32
	var green atomic.Bool
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, "/api/v1/repos/"+repo) {
		case "/pulls/42":
			checks.Add(1)
			jsonResponse(w, map[string]any{"state": "open", "head": map[string]any{
				"ref": "work", "sha": latest, "repo": map[string]int{"id": 7},
			}})
		case "/commits/" + latest + "/status":
			status := "pending"
			if green.Load() {
				status = "success"
			} else {
				pendingChecks.Add(1)
			}
			jsonResponse(w, map[string]string{"state": status})
		case "/pulls/42/reviews", "/issues/42/comments":
			jsonResponse(w, []any{})
		case "/pulls/42/requested_reviewers":
			requests.Add(1)
			w.WriteHeader(http.StatusCreated)
		default:
			t.Errorf("unexpected Gitea request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer fake.Close()
	db, err := openStore(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.update(func(s *state) error {
		s.Repositories[repo] = repository{ID: 7, Name: repo, DefaultBranch: "main"}
		s.Bindings[key] = binding{Repository: repo, Number: 42, Branch: "work", Requested: true}
		s.Jobs["job"] = job{ID: "job", Binding: key, Reviewer: "reviewer", BaseSHA: base, Status: "dispatched"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	c := &controller{db: db, git: gitea{fake.URL, "token", fake.Client()}, requireCI: true,
		hookSecret: "fixture-secret", reconcileWake: make(chan struct{}, 1)}
	send := func(payload string, signed bool, want int) {
		t.Helper()
		req := httptest.NewRequest("POST", "/webhooks/gitea", strings.NewReader(payload))
		req.Header.Set("X-Gitea-Event", "pull_request")
		req.Header.Set("X-Gitea-Event-Type", "pull_request_sync")
		if signed {
			digest := hmac.New(sha256.New, []byte(c.hookSecret))
			digest.Write([]byte(payload))
			req.Header.Set("X-Gitea-Signature", hex.EncodeToString(digest.Sum(nil)))
		}
		w := httptest.NewRecorder()
		c.webhook(w, req)
		if w.Code != want {
			t.Fatalf("sync webhook returned %d, want %d: %s", w.Code, want, w.Body)
		}
	}
	payload := `{"action":"synchronized","number":42,"repository":{"id":7,"full_name":"example/project"},
		"sender":{"id":1,"login":"author"},"commit_id":"` + base + `"}`
	send(payload, false, http.StatusUnauthorized)
	send(strings.ReplaceAll(payload, `"id":7`, `"id":9`), true, http.StatusNoContent)
	send(strings.ReplaceAll(payload, `"number":42`, `"number":43`), true, http.StatusNoContent)
	send(strings.ReplaceAll(payload, `"action":"synchronized"`, `"action":"edited"`), true, http.StatusNoContent)
	if len(c.reconcilePending) != 0 {
		t.Fatal("invalid or unrelated deliveries queued a reconciliation")
	}
	send(payload, true, http.StatusAccepted)
	send(payload, true, http.StatusAccepted)
	if len(c.reconcilePending) != 1 {
		t.Fatal("duplicate sync deliveries should coalesce")
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.runReconciler(ctx, time.Hour)
	}()
	defer func() { cancel(); <-done }()
	await := func(status string, minimumChecks int32) {
		t.Helper()
		timeout := time.Now().Add(3 * time.Second)
		for time.Now().Before(timeout) {
			if j := db.snapshot().Jobs["job"]; j.Status == status && j.NewSHA == latest &&
				checks.Load() >= minimumChecks && pendingChecks.Load() > 0 {
				return
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatalf("wanted %s on verified latest head, got %+v", status, db.snapshot().Jobs["job"])
	}
	await("waiting_for_ci", 1)
	if requests.Load() != 0 {
		t.Fatal("requested re-review while CI was pending")
	}
	green.Store(true)
	send(payload, true, http.StatusAccepted)
	await("review_requested", 3)
	send(payload, true, http.StatusAccepted)
	await("review_requested", 4)
	if requests.Load() != 1 {
		t.Fatalf("duplicate deliveries produced %d re-review requests", requests.Load())
	}
}
