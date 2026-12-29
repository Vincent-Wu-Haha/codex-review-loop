package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

var (
	repoName     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*/[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	userName     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	threadID     = regexp.MustCompile(`^[[:xdigit:]]{8}-[[:xdigit:]]{4}-[[:xdigit:]]{4}-[[:xdigit:]]{4}-[[:xdigit:]]{12}$`)
	commitID     = regexp.MustCompile(`^[a-f0-9]{40}([a-f0-9]{24})?$`)
	jobIDPattern = regexp.MustCompile(`^[0-9]+-[0-9]+-(c?[0-9]+|r[A-Z2-7]+)$`)
	errEmpty     = errors.New("no dispatchable job")
)

type controller struct {
	secureAdmin      bool
	pilotRepository  string
	db               *store
	git              gitea
	webhookURL       string
	adminPassword    string
	hookSecret       string
	workers          map[string]string
	defaultReviewers []string
	requireCI        bool
	ui               http.Handler
	feishu           *feishuNotifier
	repositoryWrites sync.Mutex
	reconcileMu      sync.Mutex
	reconcilePending map[string]struct{}
	reconcileWake    chan struct{}
}

type registerInput struct {
	Repository string
	Number     int
	Thread     string
	Reviewer   bool `json:",omitempty"`
}

type dispatch struct {
	Job     job
	Binding binding
}

type feedback struct {
	Job               job
	Binding           binding
	Review            *review `json:",omitempty"`
	Comments          []comment
	DiscussionComment *discussionComment `json:",omitempty"`
}

func (c *controller) routes() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /", c.admin(c.ui))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.Handle("GET /admin/state", c.admin(http.HandlerFunc(c.view)))
	mux.Handle("GET /admin/feishu/groups", c.admin(http.HandlerFunc(c.feishuGroups)))
	mux.Handle("GET /admin/reviewer-options", c.admin(http.HandlerFunc(c.reviewerOptions)))
	mux.Handle("POST /admin/settings", c.admin(http.HandlerFunc(c.saveSettings)))
	mux.Handle("POST /admin/repositories", c.admin(http.HandlerFunc(c.addRepo)))
	mux.Handle("POST /admin/track-review", c.admin(http.HandlerFunc(c.trackReview)))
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
		if !c.secureRequest(r) {
			http.Error(w, "use the HTTPS dashboard or an SSH tunnel", http.StatusForbidden)
			return
		}
		user, password, ok := r.BasicAuth()
		if !ok || user != "admin" || !equalSecret(password, c.adminPassword) {
			w.Header().Set("WWW-Authenticate", `Basic realm="Review Loop"`)
			http.Error(w, "administrator authentication required", http.StatusUnauthorized)
			return
		}
		protected.ServeHTTP(w, r)
	})
}

func (c *controller) secureRequest(r *http.Request) bool {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	return !c.secureAdmin || r.TLS != nil || net.ParseIP(host).IsLoopback()
}

func equalSecret(a, b string) bool {
	return b != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func (c *controller) authenticate(w http.ResponseWriter, r *http.Request) (string, bool) {
	if !c.secureRequest(r) {
		http.Error(w, "use the HTTPS controller or an SSH tunnel", http.StatusForbidden)
		return "", false
	}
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

const reviewerBindingSuffix = "/reviewer"

func reviewJobID(repoID int64, number int, reviewID int64) string {
	return fmt.Sprintf("%d-%d-%d", repoID, number, reviewID)
}

func (c *controller) view(w http.ResponseWriter, _ *http.Request) {
	snapshot := c.db.snapshot()
	feishu := c.notifier()
	jobs := make([]job, 0, len(snapshot.Jobs))
	for _, j := range snapshot.Jobs {
		j.Binding = strings.TrimSuffix(j.Binding, reviewerBindingSuffix)
		jobs = append(jobs, j)
	}
	bound := make(map[string]struct{}, len(snapshot.Bindings))
	for key := range snapshot.Bindings {
		bound[strings.TrimSuffix(key, reviewerBindingSuffix)] = struct{}{}
	}
	slices.SortFunc(jobs, func(a, b job) int { return b.CreatedAt.Compare(a.CreatedAt) })
	if len(jobs) > 50 {
		jobs = jobs[:50]
	}
	jsonResponse(w, struct {
		Repositories          map[string]repository
		Jobs                  []job
		Bound                 int
		GiteaReady            bool
		GiteaURL              string
		FeishuReady           bool
		FeishuGroupsAvailable bool
		PilotRepository       string
	}{snapshot.Repositories, jobs, len(bound), c.gitea().token != "", c.git.base, feishu != nil, feishu != nil && feishu.appID != "", c.pilotRepository})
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
	if c.gitea().token == "" {
		http.Error(w, "Gitea access has not been configured on the controller", http.StatusServiceUnavailable)
		return
	}
	var input struct {
		Mode, Repository, Reviewers, FeishuChatID string
		ReviewerLinks                             map[string]string
	}
	if !readJSON(w, r, &input) {
		return
	}
	name := c.repoFrom(input.Repository)
	users, err := reviewersFrom(input.Reviewers)
	if !repoName.MatchString(name) || err != nil {
		http.Error(w, "use owner/repository and comma-separated Gitea usernames", http.StatusBadRequest)
		return
	}
	c.repositoryWrites.Lock()
	defer c.repositoryWrites.Unlock()
	if r.Context().Err() != nil {
		return
	}
	_, exists := c.db.snapshot().Repositories[name]
	switch input.Mode {
	case "":
	case "create":
		if exists {
			http.Error(w, "repository already connected", http.StatusConflict)
			return
		}
	case "update":
		if !exists {
			http.Error(w, "repository is not connected", http.StatusNotFound)
			return
		}
	default:
		http.Error(w, "repository mode must be create or update", http.StatusBadRequest)
		return
	}
	users, err = c.resolveReviewerLinks(r.Context(), name, input.FeishuChatID, input.ReviewerLinks, users)
	if err != nil {
		http.Error(w, "unable to save selected reviewers: "+err.Error(), http.StatusBadRequest)
		return
	}
	groupName := ""
	if input.FeishuChatID != "" {
		if c.notifier() == nil || c.notifier().appID == "" {
			http.Error(w, "configure the Feishu app before choosing a group", http.StatusServiceUnavailable)
			return
		}
		groups, err := c.notifier().groups(r.Context())
		if err != nil {
			http.Error(w, "unable to verify the selected Feishu group", http.StatusBadGateway)
			return
		}
		i := slices.IndexFunc(groups, func(g feishuGroup) bool { return g.ID == input.FeishuChatID })
		if i < 0 {
			http.Error(w, "the Feishu bot cannot see the selected group", http.StatusBadRequest)
			return
		}
		groupName = groups[i].Name
	}
	var result struct {
		ID            int64
		DefaultBranch string `json:"default_branch"`
	}
	if err := c.gitea().call(r.Context(), "GET", name, nil, &result); err != nil || result.ID <= 0 {
		http.Error(w, "Gitea repository unavailable", http.StatusBadGateway)
		return
	}
	if err := c.gitea().enableHook(r.Context(), name, c.webhookURL, c.hookSecret); err != nil {
		http.Error(w, "unable to configure Gitea webhook", http.StatusBadGateway)
		log.Printf("configure webhook: %v", err)
		return
	}
	if err := c.db.update(func(s *state) error {
		previous := s.Repositories[name]
		links := previous.ReviewerLinks
		if links == nil {
			links = map[string]string{}
		}
		for id, login := range input.ReviewerLinks {
			links[id] = login
		}
		s.Repositories[name] = repository{ID: result.ID, Name: name, Reviewers: users, DefaultBranch: result.DefaultBranch, FeishuChatID: input.FeishuChatID, FeishuChatName: groupName, ReviewerLinks: links}
		changedReviewers := !slices.Equal(previous.Reviewers, users)
		if changedReviewers || previous.FeishuChatID != input.FeishuChatID {
			for key, b := range s.Bindings {
				if b.Repository == name && !b.Closed && b.ReviewHead == "" && b.ReviewerOverride == "" {
					b.InitialNotice = feishuDelivery{}
					if changedReviewers {
						b.Reviewers = nil
						b.Requested = false
					}
					s.Bindings[key] = b
				}
			}
		}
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
	pr, err := c.gitea().pull(r.Context(), b)
	if err != nil {
		log.Printf("verify binding for %s: %v", bindingKey(name, input.Number), err)
		http.Error(w, "unable to verify pull request", http.StatusBadGateway)
		return
	}
	if !validPull(pr, repo, "") {
		http.Error(w, "an open pull request from a non-default branch in the same repository is required", http.StatusConflict)
		return
	}
	b.Branch = pr.Head.Ref
	key := bindingKey(name, input.Number)
	if input.Reviewer {
		key += reviewerBindingSuffix
		b.ReviewHead = pr.Head.SHA
	}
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
	log.Printf("authenticated Gitea webhook: event=%q", event)
	expected := map[string]string{
		"pull_request_review_comment":  "COMMENT",
		"pull_request_comment":         "COMMENT",
		"pull_request_review_rejected": "REQUEST_CHANGES",
		"pull_request_rejected":        "REQUEST_CHANGES",
		"pull_request_review_approved": "APPROVED",
		"pull_request_approved":        "APPROVED",
	}[event]
	syncEvent := event == "pull_request_sync" || event == "pull_request"
	commentEvent := event == "pull_request_comment" || event == "issue_comment"
	if expected == "" && !syncEvent && !commentEvent {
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
		IsPull bool `json:"is_pull"`
		Issue  struct{ Number int }
		Pull   struct {
			Number int
			Head   struct{ SHA string }
		} `json:"pull_request"`
		Comment struct {
			ID   int64
			Body string
		}
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		http.Error(w, "invalid webhook payload", http.StatusBadRequest)
		return
	}
	newComment := commentEvent && payload.Action == "created" && payload.IsPull
	if newComment {
		payload.Number = payload.Pull.Number
		if payload.Number == 0 {
			payload.Number = payload.Issue.Number
		}
		if payload.Issue.Number != 0 && payload.Issue.Number != payload.Number {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		payload.CommitID = payload.Pull.Head.SHA
	}
	if payload.Number < 1 || payload.Sender.ID <= 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	name := strings.ToLower(payload.Repository.FullName)
	key := bindingKey(name, payload.Number)
	snapshot := c.db.snapshot()
	repo, enrolled := snapshot.Repositories[name]
	if !enrolled || repo.ID != payload.Repository.ID {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if syncEvent {
		if payload.Action != "synchronized" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		status := http.StatusNoContent
		for _, candidate := range []string{key, key + reviewerBindingSuffix} {
			if b, found := snapshot.Bindings[candidate]; found && !b.Closed {
				c.enqueueReconcile(candidate)
				status = http.StatusAccepted
			}
		}
		w.WriteHeader(status)
		return
	}
	b, found := snapshot.Bindings[key]
	formalReview := expected != "" && payload.Action == "reviewed"
	if !found || b.Closed || (!formalReview && !newComment) || !userName.MatchString(payload.Sender.Login) ||
		(b.ReviewerOverride != "" && !strings.EqualFold(b.ReviewerOverride, payload.Sender.Login)) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	pr, err := c.gitea().pull(r.Context(), b)
	if err != nil {
		http.Error(w, "unable to read pull request", http.StatusBadGateway)
		return
	}
	if !validPull(pr, repo, b.Branch) || pr.Draft || pr.User.ID == payload.Sender.ID ||
		strings.EqualFold(pr.User.Login, payload.Sender.Login) ||
		(payload.CommitID != "" && payload.CommitID != pr.Head.SHA) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if newComment {
		c.queueDiscussionComment(w, r, key, b, repo, pr, payload.Sender, payload.Comment.ID, payload.Comment.Body)
		return
	}
	reviews, err := c.gitea().pullReviews(r.Context(), b)
	if err != nil {
		http.Error(w, "unable to read reviews", http.StatusBadGateway)
		return
	}
	var matching []review
	for _, rev := range reviews {
		if rev.ID > 0 && !rev.Dismissed && rev.User.ID == payload.Sender.ID &&
			strings.EqualFold(rev.User.Login, payload.Sender.Login) && rev.State == expected &&
			rev.CommitID == pr.Head.SHA && rev.Body == payload.Review.Content {
			matching = append(matching, rev)
		}
	}
	if len(matching) == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	err = c.db.update(func(s *state) error {
		current, exists := s.Bindings[key]
		if !exists || current.Closed || current.Branch != b.Branch || s.Repositories[name].ID != repo.ID ||
			(current.ReviewerOverride != "" && !strings.EqualFold(current.ReviewerOverride, payload.Sender.Login)) {
			return errEmpty
		}
		for _, rev := range matching {
			id := reviewJobID(repo.ID, b.Number, rev.ID)
			previous, exists := s.Jobs[id]
			// A verified delivery can arrive just after polling discovers the same review.
			if !exists || previous.Status == "awaiting_update" && current.ReviewerOverride == "" {
				s.Jobs[id] = job{
					ID: id, Binding: key, ReviewID: rev.ID, Reviewer: rev.User.Login,
					BaseSHA: pr.Head.SHA, Status: "queued", CreatedAt: time.Now().UTC(),
				}
			}
		}
		return nil
	})
	if errors.Is(err, errEmpty) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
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
	pr, err := c.gitea().pull(r.Context(), b)
	if err != nil {
		http.Error(w, "unable to read pull request", http.StatusBadGateway)
		return
	}
	if j.Status != "dispatched" || !validPull(pr, repo, b.Branch) || pr.Draft || pr.Head.SHA != j.BaseSHA {
		http.Error(w, "review task no longer matches the active pull request head", http.StatusConflict)
		return
	}
	out := feedback{Job: j, Binding: b}
	if b.ReviewHead != "" {
		jsonResponse(w, out)
		return
	}
	if j.CommentID != 0 {
		c.discussionDetails(w, r, out, repo, pr)
		return
	}
	path := fmt.Sprintf("%s/reviews/%d", pullPath(b.Repository, b.Number), j.ReviewID)
	out.Review = new(review)
	if err := c.gitea().call(r.Context(), "GET", path, nil, out.Review); err != nil {
		http.Error(w, "unable to load the review", http.StatusBadGateway)
		return
	}
	if out.Review.ID != j.ReviewID || out.Review.Dismissed || out.Review.CommitID != j.BaseSHA ||
		!strings.EqualFold(out.Review.User.Login, j.Reviewer) {
		http.Error(w, "review no longer matches the recorded task", http.StatusConflict)
		return
	}
	if err := c.gitea().call(r.Context(), "GET", path+"/comments", nil, &out.Comments); err != nil {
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
		if b.ReviewHead != "" {
			http.Error(w, "a reviewer task cannot report a code update", http.StatusBadRequest)
			return
		}
		repo := c.db.snapshot().Repositories[b.Repository]
		pr, err := c.gitea().pull(r.Context(), b)
		if err != nil {
			http.Error(w, "unable to verify pushed commit", http.StatusBadGateway)
			return
		}
		if !validPull(pr, repo, b.Branch) || pr.Head.SHA != input.SHA || input.SHA == j.BaseSHA {
			http.Error(w, "commit must be the new pull request head", http.StatusConflict)
			return
		}
	case "reviewed":
		if b.ReviewHead == "" || input.SHA != "" {
			http.Error(w, "reviewed is a reviewer result without a pushed commit", http.StatusBadRequest)
			return
		}
		repo := c.db.snapshot().Repositories[b.Repository]
		pr, err := c.gitea().pull(r.Context(), b)
		if err != nil {
			http.Error(w, "unable to verify reviewed head", http.StatusBadGateway)
			return
		}
		if !validPull(pr, repo, b.Branch) || pr.Draft || pr.Head.SHA != j.BaseSHA {
			http.Error(w, "review must match the current pull request head", http.StatusConflict)
			return
		}
	case "no_changes", "needs_attention", "stale":
		input.SHA = ""
	default:
		http.Error(w, "invalid result", http.StatusBadRequest)
		return
	}
	err := c.db.update(func(s *state) error {
		current := s.Jobs[j.ID]
		if input.Status != "updated" && current.Status == input.Status {
			return errEmpty
		}
		if input.Status == "updated" && current.NewSHA == input.SHA &&
			(current.Status == "waiting_for_ci" || current.Status == "review_requested" || current.Status == "reviewed") {
			return errEmpty
		}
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
	if err != nil && !errors.Is(err, errEmpty) {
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

func (c *controller) enqueueReconcile(key string) {
	c.reconcileMu.Lock()
	if c.reconcilePending == nil {
		c.reconcilePending = make(map[string]struct{})
	}
	c.reconcilePending[key] = struct{}{}
	c.reconcileMu.Unlock()
	select {
	case c.reconcileWake <- struct{}{}:
	default:
	}
}

func (c *controller) reconcileQueued(ctx context.Context) {
	c.reconcileMu.Lock()
	pending := c.reconcilePending
	c.reconcilePending = nil
	c.reconcileMu.Unlock()
	for key := range pending {
		if ctx.Err() != nil {
			return
		}
		log.Printf("inspect %s after pull_request_sync", key)
		c.reconcileBinding(ctx, key)
	}
}

func (c *controller) runReconciler(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-c.reconcileWake:
			c.reconcileQueued(ctx)
		case <-ticker.C:
			c.reconcile(ctx)
		case <-ctx.Done():
			return
		}
	}
}

func (c *controller) reconcile(ctx context.Context) {
	for key := range c.db.snapshot().Bindings {
		if ctx.Err() != nil {
			return
		}
		// Service pending push events between repository API calls in a polling pass.
		c.reconcileQueued(ctx)
		c.reconcileBinding(ctx, key)
	}
}

func (c *controller) reconcileBinding(ctx context.Context, key string) {
	snapshot := c.db.snapshot()
	b, ok := snapshot.Bindings[key]
	if !ok || b.Closed {
		return
	}
	pr, err := c.gitea().pull(ctx, b)
	if err != nil {
		log.Printf("inspect %s: %v", key, err)
		return
	}
	repo := snapshot.Repositories[b.Repository]
	if !validPull(pr, repo, b.Branch) {
		c.closeBinding(key)
		return
	}
	if pr.Draft {
		return
	}
	if b.ReviewHead != "" {
		c.queueReReview(key, b, repo.ID, pr.Head.SHA)
		return
	}
	if !b.Requested {
		recovered, err := c.recoverReview(ctx, key, b, pr, repo.ID)
		if err != nil {
			if !errors.Is(err, errEmpty) {
				log.Printf("recover existing review for %s: %v", key, err)
			}
		} else if recovered {
			snapshot = c.db.snapshot()
			b = snapshot.Bindings[key]
		} else {
			c.assign(ctx, key, b, pr, repo)
		}
	} else {
		c.notifyInitialReview(ctx, key, b, repo, pr.Head.SHA)
	}
	for _, j := range snapshot.Jobs {
		if j.Binding != key || b.ReviewerOverride != "" && !strings.EqualFold(j.Reviewer, b.ReviewerOverride) {
			continue
		}
		j = c.observeReviewHead(j, pr.Head.SHA)
		if j.Status == "waiting_for_ci" {
			c.rereview(ctx, b, j)
		}
		if j.Status == "review_requested" && j.FeishuStatus == "pending" {
			if pr.Head.SHA != j.NewSHA {
				c.setFeishuStatus(j.ID, "pending", "superseded")
			} else {
				c.notifyReviewer(ctx, b, j)
			}
		}
	}
}

func (c *controller) queueReReview(key string, b binding, repoID int64, head string) {
	if head == b.ReviewHead {
		return
	}
	err := c.db.update(func(s *state) error {
		current := s.Bindings[key]
		if current.Closed || current.ReviewHead != b.ReviewHead || s.Repositories[b.Repository].ID != repoID {
			return errEmpty
		}
		for id, j := range s.Jobs {
			if j.Binding == key && (j.Status == "queued" || j.Status == "dispatched") {
				j.Status = "stale"
				s.Jobs[id] = j
			}
		}
		id := fmt.Sprintf("%d-%d-r%s", repoID, b.Number, rand.Text())
		s.Jobs[id] = job{ID: id, Binding: key, BaseSHA: head, Status: "queued", CreatedAt: time.Now().UTC()}
		current.ReviewHead = head
		s.Bindings[key] = current
		return nil
	})
	if err != nil && !errors.Is(err, errEmpty) {
		log.Printf("queue re-review for %s: %v", key, err)
	}
}

// A push from the author or a maintainer can supersede feedback before a worker reports a result.
func (c *controller) observeReviewHead(j job, head string) job {
	if j.CommentID != 0 {
		if (j.Status == "queued" && head != j.BaseSHA) || (j.Status == "waiting_for_ci" && head != j.NewSHA) {
			if err := c.db.update(func(s *state) error {
				if s.Jobs[j.ID] != j {
					return errEmpty
				}
				j.Status = "stale"
				s.Jobs[j.ID] = j
				return nil
			}); err != nil {
				if !errors.Is(err, errEmpty) {
					log.Printf("mark PR comment task %s stale: %v", j.ID, err)
				}
				return job{}
			}
		}
		return j
	}
	switch j.Status {
	case "queued", "dispatched", "awaiting_update", "needs_attention", "stale":
		if head == j.BaseSHA || j.NewSHA != "" {
			return j
		}
	case "waiting_for_ci":
		if head == j.NewSHA {
			return j
		}
	default:
		return j
	}
	updated := j
	err := c.db.update(func(s *state) error {
		current := s.Bindings[j.Binding]
		if s.Jobs[j.ID] != j || current.Closed ||
			current.ReviewerOverride != "" && !strings.EqualFold(j.Reviewer, current.ReviewerOverride) {
			return errEmpty
		}
		updated.Status = "waiting_for_ci"
		updated.NewSHA = head
		if head == j.BaseSHA {
			updated.Status = "stale"
		}
		for _, other := range s.Jobs {
			if other.ID == j.ID || other.CommentID != 0 || other.Binding != j.Binding || !strings.EqualFold(other.Reviewer, j.Reviewer) {
				continue
			}
			if other.BaseSHA == head || (other.NewSHA == head &&
				(other.Status == "waiting_for_ci" || other.Status == "review_requested")) ||
				other.CreatedAt.After(j.CreatedAt) || (other.CreatedAt.Equal(j.CreatedAt) && other.ReviewID > j.ReviewID) {
				updated.Status = "stale"
				break
			}
		}
		s.Jobs[j.ID] = updated
		return nil
	})
	if err != nil {
		if !errors.Is(err, errEmpty) {
			log.Printf("persist observed head for %s: %v", j.ID, err)
		}
		return job{}
	}
	return updated
}

func (c *controller) closeBinding(key string) {
	err := c.db.update(func(s *state) error {
		b := s.Bindings[key]
		b.Closed = true
		s.Bindings[key] = b
		for id, j := range s.Jobs {
			if j.Binding == key && (j.Status == "queued" || j.Status == "waiting_for_ci" || j.Status == "dispatched" || j.Status == "awaiting_update") {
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
		if current.Closed || current.ReviewerOverride != "" {
			return errEmpty
		}
		current.Reviewers = users
		s.Bindings[key] = current
		return nil
	}); err != nil {
		if !errors.Is(err, errEmpty) {
			log.Printf("persist reviewers for %s: %v", key, err)
		}
		return
	}
	needed := slices.DeleteFunc(slices.Clone(users), func(login string) bool {
		return slices.ContainsFunc(pr.RequestedReviewers, func(u identity) bool { return strings.EqualFold(u.Login, login) })
	})
	if err := c.gitea().requestReview(ctx, b, needed); err != nil {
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

func (c *controller) notifyInitialReview(ctx context.Context, key string, b binding, repo repository, sha string) {
	notifier := c.notifier()
	if b.ReviewerOverride != "" || b.InitialNotice.Status != "" || len(b.Reviewers) == 0 || notifier == nil ||
		!(notifier.hookURL != "" || (notifier.appID != "" && repo.FeishuChatID != "")) {
		return
	}
	if err := c.db.update(func(s *state) error {
		current := s.Bindings[key]
		if current.Closed || current.ReviewerOverride != "" || !current.Requested || current.InitialNotice.Status != "" ||
			!slices.Equal(current.Reviewers, b.Reviewers) || s.Repositories[b.Repository].FeishuChatID != repo.FeishuChatID {
			return errors.New("initial review notification state changed")
		}
		current.InitialNotice.Status = "sending"
		s.Bindings[key] = current
		return nil
	}); err != nil {
		log.Printf("persist initial Feishu notification for %s: %v", key, err)
		return
	}
	receipt, err := notifier.sendInitialReview(ctx, c.git.base, b, repo, sha)
	receipt.Status = "sent"
	if err != nil {
		receipt.Status = "failed"
		log.Printf("send initial Feishu notification for %s: %v", key, err)
	}
	if err := c.db.update(func(s *state) error {
		current := s.Bindings[key]
		if current.InitialNotice.Status == "sending" {
			current.InitialNotice = receipt
			s.Bindings[key] = current
		}
		return nil
	}); err != nil {
		log.Printf("persist initial Feishu receipt for %s: %v", key, err)
	}
}

func (c *controller) rereview(ctx context.Context, b binding, j job) {
	git := c.gitea()
	if c.requireCI {
		var combined struct{ State string }
		if err := git.call(ctx, "GET", b.Repository+"/commits/"+j.NewSHA+"/status", nil, &combined); err != nil {
			log.Printf("inspect CI for %s: %v", j.ID, err)
			return
		}
		if combined.State != "success" {
			return
		}
	}
	reviewed, err := git.hasReviewedHead(ctx, b, j.Reviewer, j.NewSHA)
	if err != nil {
		log.Printf("check for existing re-review for %s: %v", j.ID, err)
		return
	}
	pr, err := git.pull(ctx, b)
	if err != nil {
		log.Printf("verify re-review head for %s: %v", j.ID, err)
		return
	}
	snapshot := c.db.snapshot()
	current := snapshot.Bindings[j.Binding]
	if snapshot.Jobs[j.ID] != j || current.Closed ||
		current.ReviewerOverride != "" && !strings.EqualFold(j.Reviewer, current.ReviewerOverride) ||
		pr.Head.SHA != j.NewSHA || pr.Draft ||
		!validPull(pr, snapshot.Repositories[b.Repository], b.Branch) {
		return
	}
	for _, other := range snapshot.Jobs {
		if other.ID != j.ID && other.CommentID == 0 && other.Binding == j.Binding && other.BaseSHA == j.NewSHA && strings.EqualFold(other.Reviewer, j.Reviewer) {
			c.finishJob(j.ID, "stale")
			return
		}
	}
	if reviewed {
		c.finishJob(j.ID, "reviewed")
		return
	}
	// Gitea's PR summary can list past reviewers. The request API deduplicates an active request.
	if err := git.requestReview(ctx, b, []string{j.Reviewer}); err != nil {
		log.Printf("request re-review for %s: %v", j.ID, err)
		return
	}
	c.finishJob(j.ID, "review_requested")
}

func (c *controller) finishJob(id, status string) {
	notifier := c.notifier()
	if err := c.db.update(func(s *state) error {
		j := s.Jobs[id]
		if j.Status == "waiting_for_ci" {
			j.Status = status
			if status == "review_requested" && notifier.canNotify(j.Reviewer, s.Repositories[s.Bindings[j.Binding].Repository].FeishuChatID) {
				j.FeishuStatus = "pending"
			}
			s.Jobs[id] = j
		}
		return nil
	}); err != nil {
		log.Printf("persist completion of %s: %v", id, err)
	}
}

func (c *controller) setFeishuStatus(id, from, to string) bool {
	err := c.db.update(func(s *state) error {
		j, ok := s.Jobs[id]
		if !ok || j.FeishuStatus != from {
			return errors.New("notification state already changed")
		}
		j.FeishuStatus = to
		s.Jobs[id] = j
		return nil
	})
	if err != nil {
		log.Printf("persist Feishu notification state for %s: %v", id, err)
	}
	return err == nil
}

func (c *controller) notifyReviewer(ctx context.Context, b binding, j job) {
	repo := c.db.snapshot().Repositories[b.Repository]
	notifier := c.notifier()
	if !notifier.canNotify(j.Reviewer, repo.FeishuChatID) {
		return
	}
	git := c.gitea()
	reviewed, err := git.hasReviewedHead(ctx, b, j.Reviewer, j.NewSHA)
	if err != nil {
		log.Printf("check for existing re-review before Feishu notification for %s: %v", j.ID, err)
		return
	}
	if reviewed {
		c.setFeishuStatus(j.ID, "pending", "superseded")
		return
	}
	pr, err := git.pull(ctx, b)
	if err != nil {
		log.Printf("verify Feishu notification head for %s: %v", j.ID, err)
		return
	}
	if pr.Head.SHA != j.NewSHA {
		c.setFeishuStatus(j.ID, "pending", "superseded")
		return
	}
	if pr.Draft || !validPull(pr, repo, b.Branch) || !c.setFeishuStatus(j.ID, "pending", "sending") {
		return
	}
	if err := notifier.send(ctx, git.base, b, j, repo); err != nil {
		log.Printf("Feishu notification for %s: %v", j.ID, err)
		c.setFeishuStatus(j.ID, "sending", "failed")
		return
	}
	c.setFeishuStatus(j.ID, "sending", "sent")
}

func (c *controller) feishuGroups(w http.ResponseWriter, r *http.Request) {
	if c.notifier() == nil || c.notifier().appID == "" {
		http.Error(w, "configure a Feishu app to list groups", http.StatusServiceUnavailable)
		return
	}
	groups, err := c.notifier().groups(r.Context())
	if err != nil {
		log.Printf("list Feishu groups: %v", err)
		http.Error(w, "unable to list groups; confirm the app has group read permission", http.StatusBadGateway)
		return
	}
	jsonResponse(w, groups)
}

func (c *controller) gitea() gitea {
	g := c.git
	if token := c.db.snapshot().Settings.GiteaToken; token != "" {
		g.token = token
	}
	return g
}

func (c *controller) notifier() *feishuNotifier {
	config := c.db.snapshot().Settings
	if config.FeishuAppID == "" && config.FeishuWebhookURL == "" {
		return c.feishu
	}
	n := &feishuNotifier{client: httpClient(), apiBase: "https://open.feishu.cn/open-apis"}
	if c.feishu != nil {
		*n = *c.feishu
	}
	if config.FeishuAppID != "" {
		n.appID, n.appSecret = config.FeishuAppID, config.FeishuAppSecret
	}
	if config.FeishuWebhookURL != "" {
		n.hookURL, n.hookSecret = config.FeishuWebhookURL, config.FeishuSignSecret
	}
	return n
}

func (c *controller) saveSettings(w http.ResponseWriter, r *http.Request) {
	var input settings
	if !readJSON(w, r, &input) {
		return
	}
	input.GiteaToken = strings.TrimSpace(input.GiteaToken)
	input.FeishuAppID = strings.TrimSpace(input.FeishuAppID)
	input.FeishuAppSecret = strings.TrimSpace(input.FeishuAppSecret)
	input.FeishuWebhookURL = strings.TrimSpace(input.FeishuWebhookURL)
	input.FeishuSignSecret = strings.TrimSpace(input.FeishuSignSecret)
	if (input.FeishuAppID == "") != (input.FeishuAppSecret == "") ||
		(input.FeishuSignSecret != "" && input.FeishuWebhookURL == "") {
		http.Error(w, "enter the app ID with its secret, or the custom bot URL with its signing secret if enabled", http.StatusBadRequest)
		return
	}
	if input.FeishuWebhookURL != "" && !validFeishuWebhook(input.FeishuWebhookURL) {
		http.Error(w, "enter a Feishu custom bot HTTPS webhook URL", http.StatusBadRequest)
		return
	}
	if input.GiteaToken != "" && c.pilotRepository != "" {
		g := c.git
		g.token = input.GiteaToken
		var repo struct {
			Permissions struct{ Admin bool }
		}
		if err := g.call(r.Context(), http.MethodGet, c.pilotRepository, nil, &repo); err != nil || !repo.Permissions.Admin {
			http.Error(w, "Gitea token cannot administer the pilot repository", http.StatusBadGateway)
			return
		}
	}
	if input.FeishuAppID != "" {
		n := feishuNotifier{client: httpClient(), apiBase: "https://open.feishu.cn/open-apis", appID: input.FeishuAppID, appSecret: input.FeishuAppSecret}
		if _, err := n.appToken(r.Context()); err != nil {
			http.Error(w, "Feishu did not accept the app credentials", http.StatusBadGateway)
			return
		}
	}
	err := c.db.update(func(s *state) error {
		if input.GiteaToken != "" {
			s.Settings.GiteaToken = input.GiteaToken
		}
		if input.FeishuAppID != "" {
			s.Settings.FeishuAppID = input.FeishuAppID
			s.Settings.FeishuAppSecret = input.FeishuAppSecret
		}
		if input.FeishuWebhookURL != "" {
			s.Settings.FeishuWebhookURL = input.FeishuWebhookURL
			s.Settings.FeishuSignSecret = input.FeishuSignSecret
		}
		return nil
	})
	if err != nil {
		http.Error(w, "unable to persist connection settings", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
