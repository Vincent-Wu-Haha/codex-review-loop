package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"
)

type authorReply struct {
	ID        int64
	ReviewID  int64 `json:"pull_request_review_id"`
	User      identity
	Body      string
	Path      string
	URL       string    `json:"html_url"`
	PullURL   string    `json:"pull_request_url"`
	CreatedAt time.Time `json:"created_at"`
}

// Gitea exposes inline replies under the parent review, not as issue comments.
// A line's commit_id can predate the reviewed head. Check the parent instead.
func (g gitea) authorReplies(ctx context.Context, b binding, pr pullRequest, after, through int64) ([]authorReply, error) {
	reviews, err := g.pullReviews(ctx, b)
	if err != nil {
		return nil, err
	}
	var replies []authorReply
	for _, rev := range reviews {
		if rev.ID <= 0 || rev.CommitID != pr.Head.SHA || rev.Dismissed || rev.CommentsCount == 0 ||
			rev.User.ID <= 0 || rev.User.ID == pr.User.ID || strings.EqualFold(rev.User.Login, pr.User.Login) ||
			(rev.State != "REQUEST_CHANGES" && rev.State != "COMMENT" && rev.State != "APPROVED") {
			continue
		}
		var comments []authorReply
		path := fmt.Sprintf("%s/reviews/%d/comments", pullPath(b.Repository, b.Number), rev.ID)
		if err := g.call(ctx, http.MethodGet, path, nil, &comments); err != nil {
			return nil, err
		}
		for _, reply := range comments {
			if reply.ID <= after || (through != 0 && reply.ID > through) ||
				reply.ReviewID != rev.ID || reply.PullURL != pr.URL || pr.URL == "" ||
				reply.User.ID != pr.User.ID || pr.User.ID <= 0 || pr.User.Login == "" || !strings.EqualFold(reply.User.Login, pr.User.Login) ||
				reply.CreatedAt.Unix() <= b.RepliesSince || strings.TrimSpace(reply.Body) == "" {
				continue
			}
			replies = append(replies, reply)
		}
	}
	return replies, nil
}

// Poll alongside head changes so a missed comment webhook cannot lose a reply.
// Wait for a short quiet period to group replies across several inline threads.
func (c *controller) reconcileReplies(ctx context.Context, key string, b binding, repoID int64, pr pullRequest) {
	now := time.Now().UTC()
	var latest int64
	if b.RepliesSince != 0 {
		replies, err := c.gitea().authorReplies(ctx, b, pr, b.LastReplyID, 0)
		if err != nil {
			log.Printf("inspect author replies for %s: %v", key, err)
			return
		}
		for _, reply := range replies {
			if now.Sub(reply.CreatedAt) < 10*time.Second {
				return
			}
			latest = max(latest, reply.ID)
		}
		if latest == 0 {
			return
		}
	}
	err := c.db.update(func(s *state) error {
		current, ok := s.Bindings[key]
		if !ok || current.Closed || current.ReviewHead != pr.Head.SHA || current.Branch != b.Branch ||
			current.RepliesSince != b.RepliesSince || current.LastReplyID != b.LastReplyID || s.Repositories[b.Repository].ID != repoID {
			return errEmpty
		}
		if current.RepliesSince == 0 {
			// Existing installations must not replay historical conversations.
			current.RepliesSince = now.Unix()
		} else {
			id := fmt.Sprintf("%d-%d-r%s", repoID, b.Number, rand.Text())
			s.Jobs[id] = job{ID: id, Binding: key, BaseSHA: pr.Head.SHA, Status: "queued", CreatedAt: now,
				ReplyAfterID: current.LastReplyID, ReplyThroughID: latest}
			current.LastReplyID = latest
		}
		s.Bindings[key] = current
		return nil
	})
	if err != nil && !errors.Is(err, errEmpty) {
		log.Printf("track author replies for %s: %v", key, err)
	}
}

func (c *controller) replyDetails(w http.ResponseWriter, r *http.Request, out feedback, pr pullRequest) {
	j := out.Job
	replies, err := c.gitea().authorReplies(r.Context(), out.Binding, pr, j.ReplyAfterID, j.ReplyThroughID)
	if err != nil {
		http.Error(w, "unable to verify author replies", http.StatusBadGateway)
		return
	}
	if len(replies) == 0 {
		http.Error(w, "author replies are no longer available", http.StatusConflict)
		return
	}
	slices.SortFunc(replies, func(a, b authorReply) int { return a.CreatedAt.Compare(b.CreatedAt) })
	out.AuthorReplies = replies
	jsonResponse(w, out)
}
