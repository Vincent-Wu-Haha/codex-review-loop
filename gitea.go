package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

type identity struct {
	ID    int64
	Login string
}

type pullRequest struct {
	Draft              bool
	State              string
	User               identity
	RequestedReviewers []identity `json:"requested_reviewers"`
	Head               struct {
		Ref  string
		SHA  string
		Repo struct{ ID int64 }
	}
}

type review struct {
	ID        int64
	Body      string
	State     string
	CommitID  string `json:"commit_id"`
	Dismissed bool
	User      identity
}

type comment struct {
	Path        string
	Body        string
	Position    int    `json:"position"`
	OldPosition int    `json:"original_position"`
	URL         string `json:"html_url"`
}

type gitea struct {
	base, token string
	client      *http.Client
}

func httpClient() *http.Client {
	return &http.Client{
		Timeout: 20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

type httpResponseError struct {
	method, path string
	status       int
}

func (e httpResponseError) Error() string {
	return fmt.Sprintf("%s %s returned HTTP %d", e.method, e.path, e.status)
}

func giteaHTTPClient(base, address string) (*http.Client, error) {
	client := httpClient()
	if address == "" {
		return client, nil
	}
	ip, err := netip.ParseAddr(address)
	if err != nil || ip.Zone() != "" {
		return nil, fmt.Errorf("REVIEW_GITEA_ADDRESS must be an IP address")
	}
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" {
		return nil, fmt.Errorf("REVIEW_GITEA_ADDRESS requires an HTTPS Gitea URL")
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	origin := net.JoinHostPort(u.Hostname(), port)
	target := net.JoinHostPort(ip.String(), port)
	transport := http.DefaultTransport.(*http.Transport).Clone()
	dial := transport.DialContext
	transport.Proxy = nil
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if !strings.EqualFold(address, origin) {
			return nil, fmt.Errorf("unexpected Gitea origin %q", address)
		}
		return dial(ctx, network, target)
	}
	client.Transport = transport
	return client, nil
}

func request(ctx context.Context, client *http.Client, method, target, authorization string, input, output any) error {
	var body io.Reader
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", authorization)
	req.Header.Set("Accept", "application/json")
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return httpResponseError{method, req.URL.Path, resp.StatusCode}
	}
	if output == nil || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(output)
}

func (g gitea) call(ctx context.Context, method, path string, input, output any) error {
	return request(ctx, g.client, method, g.base+"/api/v1/repos/"+path, "token "+g.token, input, output)
}

func (g gitea) user(ctx context.Context, login string) (identity, error) {
	var user identity
	err := g.readUserDirectory(ctx, "/users/"+url.PathEscape(login), &user)
	return user, err
}

func (g gitea) readUserDirectory(ctx context.Context, path string, result any) error {
	target := g.base + "/api/v1" + path
	// Gitea can expose public profiles without granting read:user to the repository token.
	err := request(ctx, g.client, http.MethodGet, target, "", nil, result)
	var status httpResponseError
	if g.token != "" && errors.As(err, &status) && (status.status == http.StatusUnauthorized ||
		status.status == http.StatusForbidden || status.status == http.StatusNotFound) {
		return request(ctx, g.client, http.MethodGet, target, "token "+g.token, nil, result)
	}
	return err
}

func pullPath(repo string, number int) string {
	return repo + "/pulls/" + strconv.Itoa(number)
}

func (g gitea) pull(ctx context.Context, b binding) (pullRequest, error) {
	var pr pullRequest
	err := g.call(ctx, "GET", pullPath(b.Repository, b.Number), nil, &pr)
	return pr, err
}

func (g gitea) requestReview(ctx context.Context, b binding, users []string) error {
	if len(users) == 0 {
		return nil
	}
	return g.call(ctx, "POST", pullPath(b.Repository, b.Number)+"/requested_reviewers",
		map[string][]string{"reviewers": users}, nil)
}

func (g gitea) enableHook(ctx context.Context, repo, target, secret string) error {
	var hooks []struct {
		ID           int64
		Config       map[string]string
		Events       []string
		BranchFilter string `json:"branch_filter"`
	}
	if err := g.call(ctx, "GET", repo+"/hooks?limit=50", nil, &hooks); err != nil {
		return err
	}
	settings := struct {
		Type         string            `json:"type"`
		Active       bool              `json:"active"`
		Config       map[string]string `json:"config"`
		Events       []string          `json:"events"`
		BranchFilter string            `json:"branch_filter,omitempty"`
	}{
		Type: "gitea", Active: true, Events: []string{"pull_request_review", "pull_request_sync"},
		Config: map[string]string{"url": target, "content_type": "json", "secret": secret},
	}
	for _, hook := range hooks {
		if hook.Config["url"] == target {
			for _, event := range hook.Events {
				if !slices.Contains(settings.Events, event) {
					settings.Events = append(settings.Events, event)
				}
			}
			settings.BranchFilter = hook.BranchFilter
			return g.call(ctx, "PATCH", fmt.Sprintf("%s/hooks/%d", repo, hook.ID), settings, nil)
		}
	}
	return g.call(ctx, "POST", repo+"/hooks", settings, nil)
}

func loginIn(users []string, login string) bool {
	for _, user := range users {
		if strings.EqualFold(user, login) {
			return true
		}
	}
	return false
}
