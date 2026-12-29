package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

type feishuNotifier struct {
	client                    *http.Client
	hookURL, hookSecret       string
	apiBase, appID, appSecret string
	recipients                map[string]string
	centralRecipients         map[string]string
	centralOwners             map[string]string
}

func feishuFromEnv() (*feishuNotifier, error) {
	n := &feishuNotifier{
		client: httpClient(), apiBase: "https://open.feishu.cn/open-apis",
		hookURL: os.Getenv("REVIEW_FEISHU_WEBHOOK_URL"), hookSecret: os.Getenv("REVIEW_FEISHU_SIGN_SECRET"),
		appID: os.Getenv("REVIEW_FEISHU_APP_ID"), appSecret: os.Getenv("REVIEW_FEISHU_APP_SECRET"),
	}
	if n.hookURL != "" && !validFeishuWebhook(n.hookURL) {
		return nil, errors.New("REVIEW_FEISHU_WEBHOOK_URL must be a Feishu custom bot HTTPS URL")
	}
	if n.hookSecret != "" && n.hookURL == "" {
		return nil, errors.New("REVIEW_FEISHU_SIGN_SECRET requires a webhook URL")
	}
	if raw := os.Getenv("REVIEW_FEISHU_REVIEWERS"); raw != "" {
		var mapping map[string]string
		if err := json.Unmarshal([]byte(raw), &mapping); err != nil {
			return nil, errors.New("REVIEW_FEISHU_REVIEWERS must be a JSON object")
		}
		n.recipients = make(map[string]string, len(mapping))
		for login, id := range mapping {
			if !userName.MatchString(login) || !strings.HasPrefix(id, "ou_") || !userName.MatchString(id) {
				return nil, errors.New("reviewer mappings require Gitea logins and Feishu open IDs")
			}
			n.recipients[strings.ToLower(login)] = id
		}
	}
	if n.appID != "" || n.appSecret != "" || len(n.recipients) > 0 {
		if n.appID == "" || n.appSecret == "" {
			return nil, errors.New("Feishu app notifications require both the app ID and secret")
		}
	}
	if n.hookURL == "" && n.appID == "" {
		return nil, nil
	}
	return n, nil
}

func (n *feishuNotifier) canNotify(reviewer, groupID string) bool {
	return n != nil && ((n.appID != "" && groupID != "") || n.hookURL != "" || n.reviewerOpenID(reviewer, repository{}) != "")
}

func (n *feishuNotifier) reviewerOpenID(login string, repo repository) string {
	key := strings.ToLower(login)
	if id := n.centralRecipients[key]; id != "" {
		return id
	}
	for id, linked := range repo.ReviewerLinks {
		if strings.EqualFold(login, linked) && n.centralOwners[id] == "" {
			return id
		}
	}
	id := n.recipients[key]
	if n.centralOwners[id] != "" {
		return ""
	}
	return id
}

func feishuHookSignature(timestamp, secret string) string {
	mac := hmac.New(sha256.New, []byte(timestamp+"\n"+secret))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

type feishuResult struct {
	Code   *int   `json:"code"`
	Status *int   `json:"StatusCode"`
	Token  string `json:"tenant_access_token"`
}

func (n *feishuNotifier) call(ctx context.Context, method, target, token string, payload, output any) error {
	var body io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		body = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return errors.New("invalid Feishu request")
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := n.client.Do(req)
	if err != nil {
		// The transport error includes the webhook URL, which is a credential.
		return errors.New("Feishu request failed before receiving a response")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Feishu returned HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	var result feishuResult
	if err != nil || json.Unmarshal(data, &result) != nil {
		return errors.New("invalid Feishu response")
	}
	if result.Code == nil && result.Status == nil {
		return errors.New("Feishu response did not include a result code")
	}
	if result.Code != nil && *result.Code != 0 {
		return fmt.Errorf("Feishu rejected the request (code %d)", *result.Code)
	}
	if result.Status != nil && *result.Status != 0 {
		return fmt.Errorf("Feishu rejected the request (status %d)", *result.Status)
	}
	if output != nil {
		return json.Unmarshal(data, output)
	}
	return nil
}

func (n *feishuNotifier) appToken(ctx context.Context) (string, error) {
	var result feishuResult
	err := n.call(ctx, http.MethodPost, n.apiBase+"/auth/v3/tenant_access_token/internal", "", map[string]string{
		"app_id": n.appID, "app_secret": n.appSecret,
	}, &result)
	if err != nil {
		return "", err
	}
	if result.Token == "" {
		return "", errors.New("Feishu did not return an app token")
	}
	return result.Token, nil
}

func (n *feishuNotifier) openIDByEmail(ctx context.Context, email string) (string, error) {
	token, err := n.appToken(ctx)
	if err != nil {
		return "", err
	}
	var response struct {
		Data struct {
			Users []struct {
				Email string `json:"email"`
				ID    string `json:"user_id"`
			} `json:"user_list"`
		} `json:"data"`
	}
	err = n.call(ctx, http.MethodPost, n.apiBase+"/contact/v3/users/batch_get_id?user_id_type=open_id", token,
		map[string][]string{"emails": {email}}, &response)
	if err != nil {
		return "", err
	}
	var id string
	for _, user := range response.Data.Users {
		if !strings.EqualFold(user.Email, email) || !strings.HasPrefix(user.ID, "ou_") || !userName.MatchString(user.ID) {
			continue
		}
		if id != "" && id != user.ID {
			return "", errors.New("Feishu returned multiple identities for one email")
		}
		id = user.ID
	}
	return id, nil
}

type feishuGroup struct {
	ID   string `json:"chat_id"`
	Name string `json:"name"`
}

func (n *feishuNotifier) groups(ctx context.Context) ([]feishuGroup, error) {
	token, err := n.appToken(ctx)
	if err != nil {
		return nil, err
	}
	return n.groupsWithToken(ctx, token)
}

func (n *feishuNotifier) groupsWithToken(ctx context.Context, token string) ([]feishuGroup, error) {
	groups := []feishuGroup{}
	page := ""
	seen := map[string]bool{}
	for {
		endpoint := n.apiBase + "/im/v1/chats?page_size=100&page_token=" + url.QueryEscape(page)
		var result struct {
			Data struct {
				Items []feishuGroup `json:"items"`
				More  bool          `json:"has_more"`
				Next  string        `json:"page_token"`
			} `json:"data"`
		}
		if err := n.call(ctx, http.MethodGet, endpoint, token, nil, &result); err != nil {
			return nil, err
		}
		groups = append(groups, result.Data.Items...)
		if !result.Data.More {
			return groups, nil
		}
		if result.Data.Next == "" || seen[result.Data.Next] {
			return nil, errors.New("invalid Feishu group pagination")
		}
		page = result.Data.Next
		seen[page] = true
	}
}

func (n *feishuNotifier) send(ctx context.Context, gitBase string, b binding, j job, repo repository) error {
	if repo.FeishuChatID != "" && n.appID != "" {
		_, err := n.sendReviewGroup(ctx, gitBase, b, repo, []string{j.Reviewer}, j.NewSHA, "Ready for re-review", "rereview/"+j.ID+"/"+j.NewSHA)
		return err
	}
	message := fmt.Sprintf("Review Loop · Ready for re-review\n%s#%d\nReviewer: %s\nCommit: %s\n%s/%s/pulls/%d",
		b.Repository, b.Number, j.Reviewer, j.NewSHA, gitBase, b.Repository, b.Number)
	text := map[string]string{"text": message}
	if recipient := n.reviewerOpenID(j.Reviewer, repository{}); recipient != "" {
		_, err := n.sendAppMessage(ctx, recipient, "open_id", "text", text, gitBase+"/rereview/"+j.ID+"/"+j.NewSHA)
		return err
	}
	return n.sendCustomWebhook(ctx, text)
}

func (n *feishuNotifier) sendInitialReview(ctx context.Context, gitBase string, b binding, repo repository, sha string) (feishuDelivery, error) {
	if repo.FeishuChatID != "" && n.appID != "" {
		ordered := slices.Clone(b.Reviewers)
		slices.Sort(ordered)
		id := fmt.Sprintf("initial/%s/%d/%s/%s", b.Repository, b.Number, repo.FeishuChatID, strings.Join(ordered, ","))
		return n.sendReviewGroup(ctx, gitBase, b, repo, b.Reviewers, sha, "Ready for review", id)
	}
	message := fmt.Sprintf("Review Loop · Ready for review\n%s#%d\nReviewers: %s\n%s/%s/pulls/%d",
		b.Repository, b.Number, strings.Join(b.Reviewers, ", "), gitBase, b.Repository, b.Number)
	return feishuDelivery{}, n.sendCustomWebhook(ctx, map[string]string{"text": message})
}

func (n *feishuNotifier) sendReviewGroup(ctx context.Context, gitBase string, b binding, repo repository, reviewers []string, sha, title, id string) (feishuDelivery, error) {
	people := []map[string]string{{"tag": "text", "text": "Reviewers: "}}
	for index, login := range reviewers {
		if index > 0 {
			people = append(people, map[string]string{"tag": "text", "text": ", "})
		}
		openID := n.reviewerOpenID(login, repo)
		if strings.HasPrefix(openID, "ou_") && userName.MatchString(openID) {
			people = append(people, map[string]string{"tag": "at", "user_id": openID})
		} else {
			people = append(people, map[string]string{"tag": "text", "text": login})
		}
	}
	link := fmt.Sprintf("%s/%s/pulls/%d", gitBase, b.Repository, b.Number)
	content := map[string]any{"zh_cn": map[string]any{
		"title": "Review Loop · " + title,
		"content": [][]map[string]string{
			people,
			{{"tag": "a", "href": link, "text": fmt.Sprintf("%s#%d", b.Repository, b.Number)}},
			{{"tag": "text", "text": "Commit: " + sha}},
		},
	}}
	return n.sendAppMessage(ctx, repo.FeishuChatID, "chat_id", "post", content, gitBase+"/"+id)
}

func (n *feishuNotifier) sendAppMessage(ctx context.Context, recipient, receiveType, messageType string, payload any, id string) (feishuDelivery, error) {
	token, err := n.appToken(ctx)
	if err != nil {
		return feishuDelivery{}, err
	}
	content, err := json.Marshal(payload)
	if err != nil {
		return feishuDelivery{}, err
	}
	key := sha256.Sum256([]byte(id))
	var receipt struct {
		Data struct {
			MessageID string            `json:"message_id"`
			Mentions  []json.RawMessage `json:"mentions"`
		} `json:"data"`
	}
	err = n.call(ctx, http.MethodPost, n.apiBase+"/im/v1/messages?receive_id_type="+receiveType, token, map[string]string{
		"receive_id": recipient, "msg_type": messageType, "content": string(content), "uuid": hex.EncodeToString(key[:16]),
	}, &receipt)
	return feishuDelivery{MessageID: receipt.Data.MessageID, Mentions: len(receipt.Data.Mentions)}, err
}

func (n *feishuNotifier) sendCustomWebhook(ctx context.Context, text map[string]string) error {
	payload := map[string]any{"msg_type": "text", "content": text}
	if n.hookSecret != "" {
		timestamp := strconv.FormatInt(time.Now().Unix(), 10)
		payload["timestamp"] = timestamp
		payload["sign"] = feishuHookSignature(timestamp, n.hookSecret)
	}
	return n.call(ctx, http.MethodPost, n.hookURL, "", payload, nil)
}

func validFeishuWebhook(value string) bool {
	u, err := url.Parse(value)
	const prefix = "/open-apis/bot/v2/hook/"
	return err == nil && u.Scheme == "https" && u.Host == "open.feishu.cn" && u.User == nil &&
		strings.HasPrefix(u.Path, prefix) && len(u.Path) > len(prefix) && u.RawQuery == "" && !u.ForceQuery && u.Fragment == ""
}
