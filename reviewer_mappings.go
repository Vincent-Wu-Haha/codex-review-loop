package main

import (
	"errors"
	"net/http"
	"net/mail"
	"net/url"
	"slices"
	"strings"
)

type reviewerMapping struct {
	Login, FeishuEmail, MemberID, MemberName, AppID string
}

type mappingUserOption struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Email string `json:"email,omitempty"`
}

func (c *controller) searchMappingGiteaUsers(w http.ResponseWriter, r *http.Request) {
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if len(query) > 120 {
		http.Error(w, "Gitea search is too long", http.StatusBadRequest)
		return
	}
	var response struct {
		Users []struct {
			Login string `json:"login"`
			Name  string `json:"full_name"`
		} `json:"data"`
	}
	parameters := url.Values{"q": {query}, "limit": {"15"}}
	if err := c.gitea().readUserDirectory(r.Context(), "/users/search?"+parameters.Encode(), &response); err != nil {
		http.Error(w, "unable to search Gitea users", http.StatusBadGateway)
		return
	}
	options := make([]mappingUserOption, 0, len(response.Users))
	for _, user := range response.Users {
		if !userName.MatchString(user.Login) {
			continue
		}
		label := "@" + user.Login
		if user.Name != "" && !strings.EqualFold(user.Name, user.Login) {
			label = user.Name + " · " + label
		}
		options = append(options, mappingUserOption{ID: user.Login, Label: label})
	}
	jsonResponse(w, options)
}

func validWorkEmail(email string) bool {
	if len(email) > 254 {
		return false
	}
	address, err := mail.ParseAddress(email)
	return err == nil && address.Address == email
}

func (c *controller) searchMappingFeishuUsers(w http.ResponseWriter, r *http.Request) {
	var input struct{ Query string }
	if !readJSON(w, r, &input) {
		return
	}
	query := strings.TrimSpace(input.Query)
	if len(query) > 254 {
		http.Error(w, "Feishu search is too long", http.StatusBadRequest)
		return
	}
	n := c.notifier()
	if n == nil || n.appID == "" {
		http.Error(w, "configure a Feishu app first", http.StatusServiceUnavailable)
		return
	}
	options := make([]mappingUserOption, 0)
	if validWorkEmail(query) {
		id, err := n.openIDByEmail(r.Context(), query)
		if err != nil {
			http.Error(w, "unable to search Feishu users by email", http.StatusBadGateway)
			return
		}
		if id != "" {
			options = append(options, mappingUserOption{ID: id, Label: query, Email: query})
		}
	} else {
		users, err := n.botVisibleUsers(r.Context())
		if err != nil {
			http.Error(w, "unable to load users visible to the Feishu bot", http.StatusBadGateway)
			return
		}
		needle := strings.ToLower(query)
		for id, user := range users {
			label := user.Name
			if label == "" {
				label = id
			}
			if strings.Contains(strings.ToLower(label), needle) {
				options = append(options, mappingUserOption{ID: id, Label: label})
			}
		}
		slices.SortFunc(options, func(a, b mappingUserOption) int {
			if cmp := strings.Compare(a.Label, b.Label); cmp != 0 {
				return cmp
			}
			return strings.Compare(a.ID, b.ID)
		})
	}
	jsonResponse(w, options)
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
	var input struct{ FeishuEmail, SelectedMemberID, PreviousMemberID string }
	if !readJSON(w, r, &input) {
		return
	}
	login, email := r.PathValue("login"), strings.TrimSpace(input.FeishuEmail)
	if !userName.MatchString(login) || (email == "" && !validFeishuMemberID(input.SelectedMemberID)) ||
		(email != "" && !validWorkEmail(email)) {
		http.Error(w, "select a Gitea user and a Feishu user", http.StatusBadRequest)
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
	key := strings.ToLower(account.Login)
	link := reviewerMapping{Login: account.Login, FeishuEmail: email, AppID: n.appID}
	if email == "" {
		users, err := n.botVisibleUsers(r.Context())
		if err != nil {
			http.Error(w, "unable to verify the selected Feishu user", http.StatusBadGateway)
			return
		}
		member, ok := users[input.SelectedMemberID]
		if !ok {
			http.Error(w, "the selected user is not visible to the Feishu bot", http.StatusNotFound)
			return
		}
		link.MemberID, link.MemberName = member.ID, member.Name
	} else {
		link.MemberID, err = n.openIDByEmail(r.Context(), email)
		if err != nil {
			http.Error(w, "unable to look up the Feishu email", http.StatusBadGateway)
			return
		}
		if link.MemberID == "" {
			http.Error(w, "no Feishu account was found for this work email", http.StatusNotFound)
			return
		}
		if input.SelectedMemberID != "" && link.MemberID != input.SelectedMemberID {
			http.Error(w, "the Feishu identity changed, search and select the user again", http.StatusConflict)
			return
		}
	}
	err = c.db.update(func(s *state) error {
		appID := s.Settings.FeishuAppID
		if appID == "" && c.feishu != nil {
			appID = c.feishu.appID
		}
		if appID != link.AppID {
			return errors.New("Feishu app changed, reload the connection settings")
		}
		current := s.ReviewerMappings[key]
		if current.AppID == link.AppID && current.MemberID == link.MemberID && link.FeishuEmail == "" {
			link.FeishuEmail = current.FeishuEmail
		}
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

func validFeishuMemberID(id string) bool {
	return strings.HasPrefix(id, "ou_") && userName.MatchString(id)
}

func (c *controller) deleteReviewerMapping(w http.ResponseWriter, r *http.Request) {
	key := strings.ToLower(r.PathValue("login"))
	previous := r.URL.Query().Get("member")
	if !userName.MatchString(key) || !validFeishuMemberID(previous) {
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
