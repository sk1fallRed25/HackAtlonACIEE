package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// User is a resident with their own RFID tag.
type User struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Tag      string    `json:"tag"`
	Enabled  bool      `json:"enabled"`
	Created  time.Time `json:"created"`
	LastSeen time.Time `json:"last_seen,omitzero"`
}

// PublicUser is what the UI and API show: the tag is masked.
type PublicUser struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Tag      string    `json:"tag"`
	Enabled  bool      `json:"enabled"`
	LastSeen time.Time `json:"last_seen,omitzero"`
}

func maskTag(t string) string {
	if len(t) <= 4 {
		return "••" + t
	}
	return "••••" + t[len(t)-4:]
}

// UserStore persists users to a JSON file (0600).
type UserStore struct {
	mu    sync.Mutex
	path  string
	users []User
}

func OpenUserStore(path string) (*UserStore, error) {
	s := &UserStore{path: path}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	return s, json.Unmarshal(b, &s.users)
}

func (s *UserStore) saveLocked() error {
	b, err := json.MarshalIndent(s.users, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Clean(s.path))
}

func (s *UserStore) ByTag(tag string) (User, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, u := range s.users {
		if u.Tag == tag {
			return u, true
		}
	}
	return User{}, false
}

func (s *UserStore) List() []PublicUser {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]PublicUser, 0, len(s.users))
	for _, u := range s.users {
		out = append(out, PublicUser{u.ID, u.Name, maskTag(u.Tag), u.Enabled, u.LastSeen})
	}
	return out
}

func (s *UserStore) Tags() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, u := range s.users {
		out = append(out, u.Tag)
	}
	return out
}

func validName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if n := utf8.RuneCountInString(name); n < 1 || n > 32 {
		return "", errors.New("name must be 1-32 characters")
	}
	return name, nil
}

func (s *UserStore) Add(name, tag string) (User, error) {
	name, err := validName(name)
	if err != nil {
		return User{}, err
	}
	tag = NormalizeTag(tag)
	if tag == "NONE" {
		return User{}, errors.New("invalid tag")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, u := range s.users {
		if u.Tag == tag {
			return User{}, errors.New("tag already belongs to " + u.Name)
		}
	}
	id := make([]byte, 6)
	_, _ = rand.Read(id)
	u := User{ID: hex.EncodeToString(id), Name: name, Tag: tag, Enabled: true, Created: time.Now()}
	s.users = append(s.users, u)
	return u, s.saveLocked()
}

func (s *UserStore) Delete(id string) (User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.users, func(u User) bool { return u.ID == id })
	if i < 0 {
		return User{}, errors.New("no such user")
	}
	u := s.users[i]
	s.users = slices.Delete(s.users, i, i+1)
	return u, s.saveLocked()
}

func (s *UserStore) SetEnabled(id string, on bool) (User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.users {
		if s.users[i].ID == id {
			s.users[i].Enabled = on
			return s.users[i], s.saveLocked()
		}
	}
	return User{}, errors.New("no such user")
}

func (s *UserStore) Touch(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.users {
		if s.users[i].ID == id {
			s.users[i].LastSeen = time.Now()
			_ = s.saveLocked()
		}
	}
}
