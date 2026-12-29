package main

import (
	"errors"
	"net/http"
	"slices"
	"strings"
)

type reviewerMapping struct {
	Login, Repository, GroupID, MemberID, MemberName, AppID string
}

func (c *controller) listReviewerMappings(w http.ResponseWriter, _ *http.Request) {
	links := make([]reviewerMapping, 0)
	for _, link := range c.db.snapshot().ReviewerMappings {
		links = append(links, link)
	}
	slices.SortFunc(links, func(a, b reviewerMapping) int {
		return strings.Compare(strings.ToLower(a.Login), strings.ToLower(b.Login))
	})
	jsonResponse(w, links)
}

func (c *controller) saveReviewerMapping(w http.ResponseWriter, r *http.Request) {
	var input struct{ Repository, GroupID, MemberID, PreviousMemberID string }
	if !readJSON(w, r, &input) {
		return
	}
	login, repo := r.PathValue("login"), c.repoFrom(input.Repository)
	if !userName.MatchString(login) || !repoName.MatchString(repo) || !strings.HasPrefix(input.GroupID, "oc_") ||
		!userName.MatchString(input.GroupID) || !strings.HasPrefix(input.MemberID, "ou_") || !userName.MatchString(input.MemberID) {
		http.Error(w, "select a Gitea account and Feishu group member", http.StatusBadRequest)
		return
	}
	if _, ok := c.db.snapshot().Repositories[repo]; !ok {
		http.Error(w, "select a connected Gitea repository", http.StatusNotFound)
		return
	}
	n := c.notifier()
	if n == nil || n.appID == "" {
		http.Error(w, "configure a Feishu app first", http.StatusServiceUnavailable)
		return
	}
	accounts, err := c.gitea().reviewerAccounts(r.Context(), repo)
	if err != nil {
		http.Error(w, "unable to verify Gitea accounts", http.StatusBadGateway)
		return
	}
	account := slices.IndexFunc(accounts, func(a reviewerAccount) bool { return strings.EqualFold(a.Login, login) })
	if account < 0 {
		http.Error(w, "the Gitea account is not an eligible reviewer for this repository", http.StatusConflict)
		return
	}
	members, err := n.groupMembers(r.Context(), input.GroupID)
	if err != nil {
		http.Error(w, "unable to verify Feishu group members", http.StatusBadGateway)
		return
	}
	member := slices.IndexFunc(members, func(m groupMember) bool { return m.ID == input.MemberID })
	if member < 0 {
		http.Error(w, "select a member of the Feishu group", http.StatusConflict)
		return
	}
	key := strings.ToLower(accounts[account].Login)
	link := reviewerMapping{Login: accounts[account].Login, Repository: repo, GroupID: input.GroupID,
		MemberID: members[member].ID, MemberName: members[member].Name, AppID: n.appID}
	err = c.db.update(func(s *state) error {
		appID := s.Settings.FeishuAppID
		if appID == "" && c.feishu != nil {
			appID = c.feishu.appID
		}
		if appID != link.AppID {
			return errors.New("Feishu app changed, reload the connection settings")
		}
		current := s.ReviewerMappings[key]
		if current == link {
			return errEmpty
		}
		if current.MemberID != input.PreviousMemberID {
			return errors.New("mapping changed, reload before saving")
		}
		for other, saved := range s.ReviewerMappings {
			if other != key && saved.AppID == appID && saved.MemberID == link.MemberID {
				return errors.New("this Feishu member is already linked to another Gitea account")
			}
		}
		if s.ReviewerMappings == nil {
			s.ReviewerMappings = make(map[string]reviewerMapping)
		}
		s.ReviewerMappings[key] = link
		return nil
	})
	if err != nil && !errors.Is(err, errEmpty) {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	jsonResponse(w, link)
}

func (c *controller) deleteReviewerMapping(w http.ResponseWriter, r *http.Request) {
	key := strings.ToLower(r.PathValue("login"))
	previous := r.URL.Query().Get("member")
	if !userName.MatchString(key) || !strings.HasPrefix(previous, "ou_") || !userName.MatchString(previous) {
		http.Error(w, "select a mapping to remove", http.StatusBadRequest)
		return
	}
	err := c.db.update(func(s *state) error {
		link, ok := s.ReviewerMappings[key]
		if !ok {
			return errEmpty
		}
		if link.MemberID != previous {
			return errors.New("mapping changed, reload before removing it")
		}
		delete(s.ReviewerMappings, key)
		return nil
	})
	if err != nil && !errors.Is(err, errEmpty) {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
