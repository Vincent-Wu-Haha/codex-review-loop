package main

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

type reviewerAccount struct {
	Login string `json:"login"`
	Name  string `json:"full_name"`
}

type groupMember struct {
	ID      string `json:"member_id"`
	Name    string `json:"name"`
	IsAgent bool   `json:"is_agent"`
}

func (g gitea) reviewerAccounts(ctx context.Context, repo string) ([]reviewerAccount, error) {
	all := []reviewerAccount{}
	for page := 1; ; page++ {
		var batch []reviewerAccount
		if err := g.call(ctx, http.MethodGet, repo+"/reviewers?limit=50&page="+strconv.Itoa(page), nil, &batch); err != nil {
			return nil, err
		}
		all = append(all, batch...)
		if len(batch) < 50 {
			return all, nil
		}
		if page >= 100 {
			return nil, errors.New("too many Gitea reviewer pages")
		}
	}
}

func (n *feishuNotifier) groupMembers(ctx context.Context, group string) ([]groupMember, error) {
	if n == nil || n.appID == "" {
		return nil, errors.New("configure a Feishu app to read group members")
	}
	token, err := n.appToken(ctx)
	if err != nil {
		return nil, err
	}
	return n.groupMembersWithToken(ctx, token, group)
}

func (n *feishuNotifier) groupMembersWithToken(ctx context.Context, token, group string) ([]groupMember, error) {
	if !strings.HasPrefix(group, "oc_") || !userName.MatchString(group) {
		return nil, errors.New("invalid Feishu group ID")
	}
	all := []groupMember{}
	seen := map[string]bool{}
	for page := ""; ; {
		var response struct {
			Data struct {
				Items []groupMember `json:"items"`
				More  bool          `json:"has_more"`
				Next  string        `json:"page_token"`
			} `json:"data"`
		}
		endpoint := n.apiBase + "/im/v1/chats/" + group + "/members?member_id_type=open_id&page_size=100"
		if page != "" {
			endpoint += "&page_token=" + url.QueryEscape(page)
		}
		if err := n.call(ctx, http.MethodGet, endpoint, token, nil, &response); err != nil {
			return nil, err
		}
		all = append(all, slices.DeleteFunc(response.Data.Items, func(member groupMember) bool {
			return member.IsAgent || !validFeishuMemberID(member.ID)
		})...)
		if !response.Data.More {
			return all, nil
		}
		page = response.Data.Next
		if page == "" || seen[page] {
			return nil, errors.New("invalid Feishu member pagination")
		}
		seen[page] = true
	}
}

func (n *feishuNotifier) botVisibleUsers(ctx context.Context) (map[string]groupMember, error) {
	token, err := n.appToken(ctx)
	if err != nil {
		return nil, err
	}
	groups, err := n.groupsWithToken(ctx, token)
	if err != nil {
		return nil, err
	}
	users := make(map[string]groupMember)
	seen := make(map[string]bool)
	for _, group := range groups {
		if seen[group.ID] {
			continue
		}
		seen[group.ID] = true
		members, err := n.groupMembersWithToken(ctx, token, group.ID)
		if err != nil {
			return nil, err
		}
		for _, member := range members {
			if users[member.ID].Name == "" {
				users[member.ID] = member
			}
		}
	}
	return users, nil
}

func (c *controller) reviewerOptions(w http.ResponseWriter, r *http.Request) {
	repo := c.repoFrom(r.URL.Query().Get("repo"))
	group := r.URL.Query().Get("group")
	if !repoName.MatchString(repo) {
		http.Error(w, "enter a Gitea repository first", http.StatusBadRequest)
		return
	}
	accounts, err := c.gitea().reviewerAccounts(r.Context(), repo)
	if err != nil {
		http.Error(w, "unable to load eligible Gitea reviewers", http.StatusBadGateway)
		return
	}
	members := []groupMember{}
	links := map[string]string{}
	if group != "" {
		notifier := c.notifier()
		members, err = notifier.groupMembers(r.Context(), group)
		if err != nil {
			http.Error(w, "unable to load Feishu group members; check the bot's group access and permissions", http.StatusBadGateway)
			return
		}
		repoConfig := c.db.snapshot().Repositories[repo]
		memberIDs := map[string]bool{}
		for _, m := range members {
			memberIDs[m.ID] = true
		}
		for _, account := range accounts {
			id := notifier.reviewerOpenID(account.Login, repoConfig)
			if memberIDs[id] && (links[id] == "" || notifier.centralRecipients[strings.ToLower(account.Login)] == id) {
				links[id] = account.Login
			}
		}
	}
	jsonResponse(w, struct {
		Accounts []reviewerAccount
		Members  []groupMember
		Links    map[string]string
	}{accounts, members, links})
}

func (c *controller) resolveReviewerLinks(ctx context.Context, repo, group string, links map[string]string, direct []string) ([]string, error) {
	if len(links) == 0 {
		return direct, nil
	}
	members, err := c.notifier().groupMembers(ctx, group)
	if err != nil {
		return nil, err
	}
	accounts, err := c.gitea().reviewerAccounts(ctx, repo)
	if err != nil {
		return nil, err
	}
	for id, login := range links {
		member := slices.ContainsFunc(members, func(m groupMember) bool { return id == m.ID })
		account := slices.IndexFunc(accounts, func(a reviewerAccount) bool { return strings.EqualFold(login, a.Login) })
		if !member || account < 0 {
			return nil, errors.New("each selected group member must map to an eligible Gitea reviewer")
		}
		if !loginIn(direct, accounts[account].Login) {
			direct = append(direct, accounts[account].Login)
		}
	}
	return direct, nil
}
