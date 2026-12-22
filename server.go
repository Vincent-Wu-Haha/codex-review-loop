package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

var (
	repoName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*/[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	userName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	threadID = regexp.MustCompile(`^[[:xdigit:]]{8}-[[:xdigit:]]{4}-[[:xdigit:]]{4}-[[:xdigit:]]{4}-[[:xdigit:]]{12}$`)
	commitID = regexp.MustCompile(`^[a-f0-9]{40}([a-f0-9]{24})?$`)
	errEmpty = errors.New("no dispatchable job")
)

type controller struct {
	db               *store
	git              gitea
	publicURL        string
	adminPassword    string
	hookSecret       string
	workers          map[string]string
	defaultReviewers []string
	requireCI        bool
	ui               http.Handler
}

type registerInput struct {
	Repository string
	Number     int
	Thread     string
}

type dispatch struct {
	Job     job
	Binding binding
}

type feedback struct {
	Job      job
	Binding  binding
	Review   review
	Comments []comment
}

func (c *controller) routes() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /", c.admin(c.ui))
	mux.Handle("GET /admin/state", c.admin(http.HandlerFunc(c.view)))
	mux.Handle("POST /admin/repositories", c.admin(http.HandlerFunc(c.addRepo)))
	mux.HandleFunc("POST /webhooks/gitea", c.webhook)
	mux.HandleFunc("POST /worker/bind", c.bind)
	mux.HandleFunc("POST /worker/claim", c.claim)
	mux.HandleFunc("GET /worker/jobs/{id}", c.details)
	mux.HandleFunc("POST /worker/jobs/{id}/result", c.result)
	return mux
}

func (c *controller) admin(next http.Handler) http.Handler {
	protected := http.NewCrossOriginProtection().Handler(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		user, password, ok := r.BasicAuth()
		if !ok || user != "admin" || !equalSecret(password, c.adminPassword) {
			w.Header().Set("WWW-Authenticate", `Basic realm="Review Loop"`)
			http.Error(w, "administrator authentication required", http.StatusUnauthorized)
			return
		}
		protected.ServeHTTP(w, r)
	})
}

func equalSecret(a, b string) bool {
	return b != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func (c *controller) authenticate(w http.ResponseWriter, r *http.Request) (string, bool) {
	host := r.Header.Get("X-Review-Host")
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !equalSecret(token, c.workers[host]) || !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		http.Error(w, "worker authentication required", http.StatusUnauthorized)
		return "", false
	}
	return host, true
}

func jsonResponse(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(value)
}

func readJSON(w http.ResponseWriter, r *http.Request, value any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil || decoder.Decode(new(any)) != io.EOF {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return false
	}
	return true
}

func bindingKey(repo string, number int) string {
	return fmt.Sprintf("%s#%d", repo, number)
}

func (c *controller) view(w http.ResponseWriter, _ *http.Request) {
	snapshot := c.db.snapshot()
	jobs := make([]job, 0, len(snapshot.Jobs))
	for _, j := range snapshot.Jobs {
		jobs = append(jobs, j)
	}
	slices.SortFunc(jobs, func(a, b job) int { return b.CreatedAt.Compare(a.CreatedAt) })
	if len(jobs) > 50 {
		jobs = jobs[:50]
	}
	jsonResponse(w, struct {
		Repositories map[string]repository
		Jobs         []job
		Bound        int
	}{snapshot.Repositories, jobs, len(snapshot.Bindings)})
}

func reviewersFrom(input string) ([]string, error) {
	var users []string
	for _, user := range strings.FieldsFunc(input, func(r rune) bool { return r == ',' || r == ' ' }) {
		if !userName.MatchString(user) {
			return nil, fmt.Errorf("invalid reviewer username %q", user)
		}
		if !loginIn(users, user) {
			users = append(users, user)
		}
	}
	return users, nil
}

func (c *controller) repoFrom(input string) string {
	input = strings.TrimSuffix(strings.TrimSpace(input), "/")
	if strings.HasPrefix(input, c.git.base+"/") {
		input = strings.TrimPrefix(input, c.git.base+"/")
	}
	return strings.ToLower(strings.TrimSuffix(input, ".git"))
}

func (c *controller) addRepo(w http.ResponseWriter, r *http.Request) {
	var input struct{ Repository, Reviewers string }
	if !readJSON(w, r, &input) {
		return
	}
	name := c.repoFrom(input.Repository)
	users, err := reviewersFrom(input.Reviewers)
	if !repoName.MatchString(name) || err != nil {
		http.Error(w, "use owner/repository and comma-separated Gitea usernames", http.StatusBadRequest)
		return
	}
	var result struct {
		ID            int64
		DefaultBranch string `json:"default_branch"`
	}
	if err := c.git.call(r.Context(), "GET", name, nil, &result); err != nil || result.ID <= 0 {
		http.Error(w, "Gitea repository unavailable", http.StatusBadGateway)
		return
	}
	if err := c.git.enableHook(r.Context(), name, c.publicURL+"/webhooks/gitea", c.hookSecret); err != nil {
		http.Error(w, "unable to configure Gitea webhook", http.StatusBadGateway)
		log.Printf("configure webhook: %v", err)
		return
	}
	if err := c.db.update(func(s *state) error {
		s.Repositories[name] = repository{ID: result.ID, Name: name, Reviewers: users, DefaultBranch: result.DefaultBranch}
		return nil
	}); err != nil {
		http.Error(w, "unable to save repository", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func validPull(pr pullRequest, repo repository, branch string) bool {
	return pr.State == "open" && pr.Head.Repo.ID == repo.ID && pr.Head.Ref != "" &&
		pr.Head.Ref != repo.DefaultBranch &&
		(branch == "" || pr.Head.Ref == branch) && commitID.MatchString(pr.Head.SHA)
}

func (c *controller) bind(w http.ResponseWriter, r *http.Request) {
	host, ok := c.authenticate(w, r)
	if !ok {
		return
	}
	var input registerInput
	if !readJSON(w, r, &input) {
		return
	}
	name := c.repoFrom(input.Repository)
	repo, configured := c.db.snapshot().Repositories[name]
	if !configured || input.Number < 1 || !threadID.MatchString(input.Thread) {
		http.Error(w, "an enabled repository, PR number and Codex session UUID are required", http.StatusBadRequest)
		return
	}
	b := binding{Repository: name, Number: input.Number, Host: host, Thread: input.Thread}
	pr, err := c.git.pull(r.Context(), b)
	if err != nil {
		http.Error(w, "unable to verify pull request", http.StatusBadGateway)
		return
	}
	if !validPull(pr, repo, "") {
		http.Error(w, "an open pull request from a non-default branch in the same repository is required", http.StatusConflict)
		return
	}
	b.Branch = pr.Head.Ref
	key := bindingKey(name, input.Number)
	if err := c.db.update(func(s *state) error {
		if existing, found := s.Bindings[key]; found {
			if existing.Host != host || !strings.EqualFold(existing.Thread, b.Thread) || existing.Branch != b.Branch {
				return errors.New("pull request is already bound to another session or branch")
			}
			return nil
		}
		s.Bindings[key] = b
		return nil
	}); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (c *controller) webhook(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		http.Error(w, "invalid webhook body", http.StatusBadRequest)
		return
	}
	digest := hmac.New(sha256.New, []byte(c.hookSecret))
	digest.Write(body)
	if !equalSecret(r.Header.Get("X-Gitea-Signature"), hex.EncodeToString(digest.Sum(nil))) {
		http.Error(w, "invalid webhook signature", http.StatusUnauthorized)
		return
	}
	event := r.Header.Get("X-Gitea-Event-Type")
	if event == "" {
		event = r.Header.Get("X-Gitea-Event")
	}
	expected := map[string]string{
		"pull_request_review_comment":  "COMMENT",
		"pull_request_comment":         "COMMENT",
		"pull_request_review_rejected": "REQUEST_CHANGES",
		"pull_request_rejected":        "REQUEST_CHANGES",
	}[event]
	if expected == "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var payload struct {
		Action     string
		Number     int
		CommitID   string `json:"commit_id"`
		Repository struct {
			ID       int64
			FullName string `json:"full_name"`
		}
		Sender identity
		Review struct{ Content string }
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		http.Error(w, "invalid webhook payload", http.StatusBadRequest)
		return
	}
	if payload.Action != "reviewed" || payload.Number < 1 || payload.Sender.ID <= 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	name := strings.ToLower(payload.Repository.FullName)
	key := bindingKey(name, payload.Number)
	snapshot := c.db.snapshot()
	repo := snapshot.Repositories[name]
	b, found := snapshot.Bindings[key]
	if !found || b.Closed || repo.ID != payload.Repository.ID || !loginIn(b.Reviewers, payload.Sender.Login) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	pr, err := c.git.pull(r.Context(), b)
	if err != nil {
		http.Error(w, "unable to read pull request", http.StatusBadGateway)
		return
	}
	if !validPull(pr, repo, b.Branch) || pr.Draft || pr.User.ID == payload.Sender.ID ||
		(payload.CommitID != "" && payload.CommitID != pr.Head.SHA) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var reviews []review
	if err := c.git.call(r.Context(), "GET", pullPath(name, b.Number)+"/reviews?limit=50", nil, &reviews); err != nil {
		http.Error(w, "unable to read reviews", http.StatusBadGateway)
		return
	}
	err = c.db.update(func(s *state) error {
		for _, rev := range reviews {
			if rev.ID <= 0 || rev.Dismissed || rev.User.ID != payload.Sender.ID ||
				rev.State != expected || rev.CommitID != pr.Head.SHA || rev.Body != payload.Review.Content {
				continue
			}
			id := fmt.Sprintf("%d-%d-%d", repo.ID, b.Number, rev.ID)
			if _, exists := s.Jobs[id]; !exists {
				s.Jobs[id] = job{
					ID: id, Binding: key, ReviewID: rev.ID, Reviewer: rev.User.Login,
					BaseSHA: pr.Head.SHA, Status: "queued", CreatedAt: time.Now().UTC(),
				}
			}
		}
		return nil
	})
	if err != nil {
		http.Error(w, "unable to persist review", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func (c *controller) claim(w http.ResponseWriter, r *http.Request) {
	host, ok := c.authenticate(w, r)
	if !ok {
		return
	}
	var next dispatch
	err := c.db.update(func(s *state) error {
		busy := make(map[string]bool)
		for _, j := range s.Jobs {
			if j.Status == "dispatched" {
				b := s.Bindings[j.Binding]
				busy[b.Host+"/"+b.Thread] = true
			}
		}
		for _, j := range s.Jobs {
			b := s.Bindings[j.Binding]
			if j.Status != "queued" || b.Host != host || b.Closed || busy[b.Host+"/"+b.Thread] {
				continue
			}
			if next.Job.ID == "" || j.CreatedAt.Before(next.Job.CreatedAt) {
				next = dispatch{j, b}
			}
		}
		if next.Job.ID == "" {
			return errEmpty
		}
		next.Job.Status = "dispatched"
		s.Jobs[next.Job.ID] = next.Job
		return nil
	})
	if errors.Is(err, errEmpty) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err != nil {
		http.Error(w, "unable to claim review", http.StatusInternalServerError)
		return
	}
	jsonResponse(w, next)
}

func (c *controller) jobFor(w http.ResponseWriter, r *http.Request) (job, binding, bool) {
	host, ok := c.authenticate(w, r)
	if !ok {
		return job{}, binding{}, false
	}
	s := c.db.snapshot()
	j, found := s.Jobs[r.PathValue("id")]
	b := s.Bindings[j.Binding]
	if !found || b.Host != host || b.Closed {
		http.NotFound(w, r)
		return job{}, binding{}, false
	}
	return j, b, true
}

func (c *controller) details(w http.ResponseWriter, r *http.Request) {
	j, b, ok := c.jobFor(w, r)
	if !ok {
		return
	}
	repo := c.db.snapshot().Repositories[b.Repository]
	pr, err := c.git.pull(r.Context(), b)
	if err != nil {
		http.Error(w, "unable to read pull request", http.StatusBadGateway)
		return
	}
	if j.Status != "dispatched" || !validPull(pr, repo, b.Branch) || pr.Draft || pr.Head.SHA != j.BaseSHA {
		http.Error(w, "review task no longer matches the active pull request head", http.StatusConflict)
		return
	}
	path := fmt.Sprintf("%s/reviews/%d", pullPath(b.Repository, b.Number), j.ReviewID)
	out := feedback{Job: j, Binding: b}
	if err := c.git.call(r.Context(), "GET", path, nil, &out.Review); err != nil {
		http.Error(w, "unable to load the review", http.StatusBadGateway)
		return
	}
	if out.Review.Dismissed || out.Review.CommitID != j.BaseSHA || !strings.EqualFold(out.Review.User.Login, j.Reviewer) {
		http.Error(w, "review no longer matches the recorded task", http.StatusConflict)
		return
	}
	if err := c.git.call(r.Context(), "GET", path+"/comments", nil, &out.Comments); err != nil {
		http.Error(w, "unable to load review comments", http.StatusBadGateway)
		return
	}
	jsonResponse(w, out)
}

func (c *controller) result(w http.ResponseWriter, r *http.Request) {
	j, b, ok := c.jobFor(w, r)
	if !ok {
		return
	}
	var input struct{ Status, SHA string }
	if !readJSON(w, r, &input) {
		return
	}
	switch input.Status {
	case "updated":
		repo := c.db.snapshot().Repositories[b.Repository]
		pr, err := c.git.pull(r.Context(), b)
		if err != nil {
			http.Error(w, "unable to verify pushed commit", http.StatusBadGateway)
			return
		}
		if !validPull(pr, repo, b.Branch) || pr.Head.SHA != input.SHA || input.SHA == j.BaseSHA {
			http.Error(w, "commit must be the new pull request head", http.StatusConflict)
			return
		}
	case "needs_attention", "stale":
		input.SHA = ""
	default:
		http.Error(w, "invalid result", http.StatusBadRequest)
		return
	}
	err := c.db.update(func(s *state) error {
		current := s.Jobs[j.ID]
		if current.Status != "dispatched" {
			return errors.New("job no longer accepts a result")
		}
		current.Status = input.Status
		if input.Status == "updated" {
			current.Status = "waiting_for_ci"
			current.NewSHA = input.SHA
		}
		s.Jobs[j.ID] = current
		return nil
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func parseBase(value string) (string, error) {
	u, err := url.Parse(value)
	if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", errors.New("expected an HTTP(S) base URL without credentials, a query or a fragment")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func (c *controller) reconcile(ctx context.Context) {
	snapshot := c.db.snapshot()
	for key, b := range snapshot.Bindings {
		if b.Closed {
			continue
		}
		pr, err := c.git.pull(ctx, b)
		if err != nil {
			log.Printf("inspect %s: %v", key, err)
			continue
		}
		if !validPull(pr, snapshot.Repositories[b.Repository], b.Branch) {
			c.closeBinding(key)
			continue
		}
		if pr.Draft {
			continue
		}
		if !b.Requested {
			c.assign(ctx, key, b, pr, snapshot.Repositories[b.Repository])
		}
		for _, j := range snapshot.Jobs {
			if j.Binding == key && j.Status == "waiting_for_ci" {
				c.rereview(ctx, b, pr, j)
			}
		}
	}
}

func (c *controller) closeBinding(key string) {
	err := c.db.update(func(s *state) error {
		b := s.Bindings[key]
		b.Closed = true
		s.Bindings[key] = b
		for id, j := range s.Jobs {
			if j.Binding == key && (j.Status == "queued" || j.Status == "waiting_for_ci" || j.Status == "dispatched") {
				j.Status = "stale"
				s.Jobs[id] = j
			}
		}
		return nil
	})
	if err != nil {
		log.Printf("close %s: %v", key, err)
	}
}

func (c *controller) assign(ctx context.Context, key string, b binding, pr pullRequest, repo repository) {
	users := slices.Clone(repo.Reviewers)
	if len(users) == 0 {
		for _, u := range pr.RequestedReviewers {
			users = append(users, u.Login)
		}
	}
	if len(users) == 0 {
		users = slices.Clone(c.defaultReviewers)
	}
	users = slices.DeleteFunc(users, func(user string) bool { return user == "" || strings.EqualFold(user, pr.User.Login) })
	if len(users) == 0 {
		return
	}
	// Save eligible reviewers before sending the request, so early feedback can be accepted.
	if err := c.db.update(func(s *state) error {
		current := s.Bindings[key]
		current.Reviewers = users
		s.Bindings[key] = current
		return nil
	}); err != nil {
		log.Printf("persist reviewers for %s: %v", key, err)
		return
	}
	needed := slices.DeleteFunc(slices.Clone(users), func(login string) bool {
		return slices.ContainsFunc(pr.RequestedReviewers, func(u identity) bool { return strings.EqualFold(u.Login, login) })
	})
	if err := c.git.requestReview(ctx, b, needed); err != nil {
		log.Printf("request review for %s: %v", key, err)
		return
	}
	if err := c.db.update(func(s *state) error {
		current := s.Bindings[key]
		current.Requested = true
		s.Bindings[key] = current
		return nil
	}); err != nil {
		log.Printf("record review request for %s: %v", key, err)
	}
}

func (c *controller) rereview(ctx context.Context, b binding, pr pullRequest, j job) {
	if pr.Head.SHA != j.NewSHA {
		c.finishJob(j.ID, "stale")
		return
	}
	if c.requireCI {
		var combined struct{ State string }
		if err := c.git.call(ctx, "GET", b.Repository+"/commits/"+j.NewSHA+"/status", nil, &combined); err != nil {
			log.Printf("inspect CI for %s: %v", j.ID, err)
			return
		}
		if combined.State != "success" {
			return
		}
	}
	alreadyRequested := slices.ContainsFunc(pr.RequestedReviewers, func(u identity) bool {
		return strings.EqualFold(j.Reviewer, u.Login)
	})
	if !alreadyRequested {
		if err := c.git.requestReview(ctx, b, []string{j.Reviewer}); err != nil {
			log.Printf("request re-review for %s: %v", j.ID, err)
			return
		}
	}
	c.finishJob(j.ID, "review_requested")
}

func (c *controller) finishJob(id, status string) {
	if err := c.db.update(func(s *state) error {
		j := s.Jobs[id]
		if j.Status == "waiting_for_ci" {
			j.Status = status
			s.Jobs[id] = j
		}
		return nil
	}); err != nil {
		log.Printf("persist completion of %s: %v", id, err)
	}
}
