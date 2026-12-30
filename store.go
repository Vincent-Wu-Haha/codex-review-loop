package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type repository struct {
	ID             int64
	Name           string
	Reviewers      []string
	DefaultBranch  string
	FeishuChatID   string
	FeishuChatName string
	ReviewerLinks  map[string]string
}

type binding struct {
	Repository       string
	Number           int
	Host             string
	Thread           string
	Branch           string
	ReviewHead       string `json:",omitempty"`
	RepliesSince     int64  `json:",omitempty"`
	LastReplyID      int64  `json:",omitempty"`
	Reviewers        []string
	ReviewerOverride string
	Requested        bool
	Closed           bool
}

type job struct {
	ID              string
	Binding         string
	ReviewID        int64
	CommentID       int64  `json:",omitempty"`
	CommentBodyHash string `json:",omitempty"`
	ReplyAfterID    int64  `json:",omitempty"`
	ReplyThroughID  int64  `json:",omitempty"`
	Reviewer        string
	BaseSHA         string
	Status          string
	CreatedAt       time.Time
	NewSHA          string
	FeishuStatus    string
}

type settings struct {
	GiteaToken       string
	FeishuAppID      string
	FeishuAppSecret  string
	FeishuWebhookURL string
	FeishuSignSecret string
}

type state struct {
	Settings     settings
	Repositories map[string]repository
	Bindings     map[string]binding
	Jobs         map[string]job
}

type store struct {
	mu   sync.Mutex
	path string
	data state
}

func openStore(path string) (*store, error) {
	db := &store{path: path, data: state{
		Repositories: map[string]repository{},
		Bindings:     map[string]binding{},
		Jobs:         map[string]job{},
	}}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return db, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &db.data); err != nil {
		return nil, err
	}
	return db, nil
}

func (s *store) snapshot() state {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Updates always replace the state. Published snapshots are immutable.
	return s.data
}

func (s *store) update(change func(*state) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := json.Marshal(s.data)
	if err != nil {
		return err
	}
	var next state
	if err := json.Unmarshal(data, &next); err != nil {
		return err
	}
	if err := change(&next); err != nil {
		return err
	}
	data, err = json.Marshal(next)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(s.path), ".review-state-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if _, err := file.Write(data); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), s.path); err != nil {
		return err
	}
	s.data = next
	return nil
}
