package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

func canSendDiscussionFeedback(b binding, repo repository, pr pullRequest, login string) bool {
	if b.ReviewerOverride != "" {
		return strings.EqualFold(b.ReviewerOverride, login)
	}
	return loginIn(b.Reviewers, login) || loginIn(repo.Reviewers, login) ||
		slices.ContainsFunc(pr.RequestedReviewers, func(user identity) bool { return strings.EqualFold(user.Login, login) })
}

func discussionBodyHash(body string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
}

func isPRComment(comment discussionComment, id int64, pr pullRequest) bool {
	return comment.ID == id && pr.URL != "" && comment.PullURL == pr.URL
}

func (c *controller) queueDiscussionComment(w http.ResponseWriter, r *http.Request, key string, b binding, repo repository, pr pullRequest, sender identity, id int64, body string) {
	if id < 1 || strings.TrimSpace(body) == "" || !canSendDiscussionFeedback(b, repo, pr, sender.Login) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	jobID := fmt.Sprintf("%d-%d-c%d", repo.ID, b.Number, id)
	if _, exists := c.db.snapshot().Jobs[jobID]; exists {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	comment, err := c.gitea().pullComment(r.Context(), b, id)
	if err != nil {
		http.Error(w, "unable to verify PR discussion comment", http.StatusBadGateway)
		return
	}
	if !isPRComment(comment, id, pr) || comment.User.ID != sender.ID ||
		!strings.EqualFold(comment.User.Login, sender.Login) || comment.Body != body {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	err = c.db.update(func(s *state) error {
		current, exists := s.Bindings[key]
		currentRepo := s.Repositories[b.Repository]
		if !exists || current.Closed || current.Branch != b.Branch || currentRepo.ID != repo.ID ||
			!canSendDiscussionFeedback(current, currentRepo, pr, comment.User.Login) {
			return errEmpty
		}
		if _, exists := s.Jobs[jobID]; exists {
			return errEmpty
		}
		s.Jobs[jobID] = job{
			ID: jobID, Binding: key, CommentID: id, CommentBodyHash: discussionBodyHash(comment.Body),
			Reviewer: comment.User.Login, BaseSHA: pr.Head.SHA, Status: "queued", CreatedAt: time.Now().UTC(),
		}
		return nil
	})
	if errors.Is(err, errEmpty) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err != nil {
		http.Error(w, "unable to persist PR discussion comment", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func (c *controller) discussionDetails(w http.ResponseWriter, r *http.Request, out feedback, repo repository, pr pullRequest) {
	j, b := out.Job, out.Binding
	if !canSendDiscussionFeedback(b, repo, pr, j.Reviewer) {
		http.Error(w, "comment author is no longer an eligible reviewer", http.StatusConflict)
		return
	}
	comment, err := c.gitea().pullComment(r.Context(), b, j.CommentID)
	if err != nil {
		http.Error(w, "unable to load the PR discussion comment", http.StatusBadGateway)
		return
	}
	if !isPRComment(comment, j.CommentID, pr) || !strings.EqualFold(comment.User.Login, j.Reviewer) ||
		discussionBodyHash(comment.Body) != j.CommentBodyHash {
		http.Error(w, "PR discussion comment no longer matches the recorded task", http.StatusConflict)
		return
	}
	out.DiscussionComment = &comment
	jsonResponse(w, out)
}
