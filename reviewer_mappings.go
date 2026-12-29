package main

import (
	"errors"
	"net/http"
	"net/mail"
	"slices"
	"strings"
)

type reviewerMapping struct {
	Login, FeishuEmail, MemberID, MemberName, AppID string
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
	var input struct{ FeishuEmail, PreviousMemberID string }
	if !readJSON(w, r, &input) {
		return
	}
	login, email := r.PathValue("login"), strings.TrimSpace(input.FeishuEmail)
	address, err := mail.ParseAddress(email)
	if !userName.MatchString(login) || len(email) > 254 || err != nil || address.Address != email {
		http.Error(w, "enter a Gitea username and a Feishu work email", http.StatusBadRequest)
		return
	}
	n := c.notifier()
	if n == nil || n.appID == "" {
		http.Error(w, "configure a Feishu app first", http.StatusServiceUnavailable)
		return
	}
	account, err := c.gitea().user(r.Context(), login)
	if err != nil || account.ID <= 0 || !strings.EqualFold(account.Login, login) {
		http.Error(w, "unable to verify the Gitea username", http.StatusBadGateway)
		return
	}
	memberID, err := n.openIDByEmail(r.Context(), email)
	if err != nil {
		http.Error(w, "unable to look up the Feishu email; check the app's contact lookup permission", http.StatusBadGateway)
		return
	}
	if memberID == "" {
		http.Error(w, "no Feishu account was found for this work email", http.StatusNotFound)
		return
	}
	key := strings.ToLower(account.Login)
	link := reviewerMapping{Login: account.Login, FeishuEmail: email, MemberID: memberID, AppID: n.appID}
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
				return errors.New("this Feishu account is already linked to another Gitea account")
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
