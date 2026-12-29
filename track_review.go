package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"
)

// Recover an already submitted review before assigning a new reviewer.
func (c *controller) recoverReview(ctx context.Context, key string, b binding, pr pullRequest, repoID int64) (bool, error) {
	reviews, err := c.gitea().pullReviews(ctx, b)
	if err != nil {
		return false, err
	}
	var latest review
	for _, rev := range reviews {
		if rev.ID <= 0 || rev.Dismissed || !commitID.MatchString(rev.CommitID) ||
			(rev.State != "COMMENT" && rev.State != "REQUEST_CHANGES" && rev.State != "APPROVED") ||
			rev.User.ID <= 0 || rev.User.ID == pr.User.ID || !userName.MatchString(rev.User.Login) ||
			strings.EqualFold(rev.User.Login, pr.User.Login) {
			continue
		}
		if rev.SubmittedAt.After(latest.SubmittedAt) || (rev.SubmittedAt.Equal(latest.SubmittedAt) && rev.ID > latest.ID) {
			latest = rev
		}
	}
	if latest.ID == 0 {
		return false, nil
	}
	id := reviewJobID(repoID, b.Number, latest.ID)
	return true, c.db.update(func(s *state) error {
		current, ok := s.Bindings[key]
		if !ok || current.Closed || current.Requested || current.ReviewerOverride != "" ||
			current.Branch != b.Branch || s.Repositories[b.Repository].ID != repoID {
			return errEmpty
		}
		current.Requested = true
		current.Reviewers = nil
		s.Bindings[key] = current
		if _, exists := s.Jobs[id]; !exists {
			s.Jobs[id] = job{ID: id, Binding: key, ReviewID: latest.ID, Reviewer: latest.User.Login,
				BaseSHA: latest.CommitID, Status: "awaiting_update", CreatedAt: latest.SubmittedAt}
		}
		return nil
	})
}

// Track a review handled outside the Loop without dispatching historical feedback to Codex.
func (c *controller) trackReview(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Repository string
		Number     int
		ReviewID   int64
		Reviewer   string
	}
	if !readJSON(w, r, &input) {
		return
	}
	name := c.repoFrom(input.Repository)
	if !repoName.MatchString(name) || input.Number < 1 || input.ReviewID < 1 || !userName.MatchString(input.Reviewer) {
		http.Error(w, "repository, PR number, review ID and reviewer login are required", http.StatusBadRequest)
		return
	}
	key := bindingKey(name, input.Number)
	snapshot := c.db.snapshot()
	b, bound := snapshot.Bindings[key]
	repo, enrolled := snapshot.Repositories[name]
	if !enrolled || !bound || b.Closed {
		http.Error(w, "an active Review Loop binding is required", http.StatusNotFound)
		return
	}
	git := c.gitea()
	pr, err := git.pull(r.Context(), b)
	if err != nil {
		log.Printf("verify tracked PR %s: %v", key, err)
		http.Error(w, "unable to verify pull request", http.StatusBadGateway)
		return
	}
	if !validPull(pr, repo, b.Branch) || pr.Draft {
		http.Error(w, "a ready PR on the bound branch is required", http.StatusConflict)
		return
	}
	var rev review
	path := fmt.Sprintf("%s/reviews/%d", pullPath(name, input.Number), input.ReviewID)
	if err := git.call(r.Context(), http.MethodGet, path, nil, &rev); err != nil {
		log.Printf("verify tracked review for %s: %v", key, err)
		http.Error(w, "unable to verify Gitea review", http.StatusBadGateway)
		return
	}
	if rev.ID != input.ReviewID || rev.Dismissed || !commitID.MatchString(rev.CommitID) ||
		(rev.State != "COMMENT" && rev.State != "REQUEST_CHANGES") || rev.User.ID <= 0 || rev.User.ID == pr.User.ID ||
		!strings.EqualFold(rev.User.Login, input.Reviewer) || strings.EqualFold(rev.User.Login, pr.User.Login) {
		http.Error(w, "the review must be active feedback submitted by the specified reviewer", http.StatusConflict)
		return
	}
	tracked := job{ID: reviewJobID(repo.ID, input.Number, rev.ID), Binding: key, ReviewID: rev.ID,
		Reviewer: rev.User.Login, BaseSHA: rev.CommitID, Status: "awaiting_update", CreatedAt: time.Now().UTC()}
	if pr.Head.SHA != rev.CommitID {
		tracked.Status = "waiting_for_ci"
		tracked.NewSHA = pr.Head.SHA
	}
	err = c.db.update(func(s *state) error {
		current, ok := s.Bindings[key]
		if !ok || current.Closed || current.Branch != b.Branch || current.Host != b.Host || current.Thread != b.Thread ||
			s.Repositories[name].ID != repo.ID {
			return errors.New("binding changed while verifying the review")
		}
		if j, exists := s.Jobs[tracked.ID]; exists {
			if j.Binding != key || j.BaseSHA != tracked.BaseSHA || !strings.EqualFold(j.Reviewer, tracked.Reviewer) {
				return errors.New("the review is already tracked by the loop")
			}
			if strings.EqualFold(current.ReviewerOverride, tracked.Reviewer) {
				return errEmpty
			}
			if j.Status != "awaiting_update" {
				return errors.New("the review is already tracked by the loop")
			}
		}
		if current.ReviewerOverride != "" {
			return errors.New("the binding already has a tracked external review")
		}
		if (!current.Requested && len(current.Reviewers) > 0) || current.InitialNotice.Status == "sending" {
			return errors.New("initial reviewer assignment or notification is in progress")
		}
		for _, j := range s.Jobs {
			if j.Binding == key && (j.Status == "queued" || j.Status == "dispatched" || j.Status == "waiting_for_ci" ||
				j.FeishuStatus == "pending" || j.FeishuStatus == "sending") {
				return errors.New("the binding already has an active review task")
			}
		}
		current.ReviewerOverride = tracked.Reviewer
		current.Reviewers = []string{tracked.Reviewer}
		current.Requested = true
		s.Bindings[key] = current
		s.Jobs[tracked.ID] = tracked
		return nil
	})
	if err != nil && !errors.Is(err, errEmpty) {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	c.enqueueReconcile(key)
	jsonResponse(w, c.db.snapshot().Jobs[tracked.ID])
}
