// Package google gives mm its own access to the user's Google account: the
// grant lives in this machine's keychain and calls go straight to Google, so
// the Meta-Me server holds nothing.
//
// **Agents draft; you send** (Joe, 2026-09-22). The hub refuses an mm login that
// tries to send mail, delete an event or invite people, because a page or file an
// agent reads could tell it to. Calls from here never reach that check, so this
// package must not offer those actions: mm passes them to the hub, which decides.
// The rule itself: meta-me.uk src/routes/api/mm/+server.ts, AGENT_REFUSED.
//
// Direction and order of work: meta-me.uk
// specs/google-oauth-verification-guide.md §14.
package google

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const service = "uk.metame.mm.google"

const scopeRoot = "https://www.googleapis.com/auth/"

// Services are what one sign-in covers, under the hub's feature names.
//
//   - email: read, and write drafts. Google has no drafts-only scope, so compose
//     could also send; nothing here does.
//   - drive: read everything, change only files made by or opened with Meta-Me.
var Services = []struct {
	Name, Label string
	scopes      []string
}{
	{"email", "Gmail", []string{"gmail.readonly", "gmail.compose"}},
	{"calendar", "Calendar", []string{"calendar.events"}},
	{"drive", "Drive", []string{"drive.readonly", "drive.file"}},
	{"tasks", "Tasks", []string{"tasks"}},
}

// Has reports whether the sign-in covered a service.
func (a *Account) Has(service string) bool {
	for _, s := range Services {
		if s.Name == service {
			for _, want := range s.scopes {
				if !slices.Contains(a.Scopes, scopeRoot+want) {
					return false
				}
			}
			return true
		}
	}
	return false
}

var errNoItem = errors.New("no Google access is saved in the keychain")

type store interface {
	set(account string, data []byte) error
	get(account string) ([]byte, error)
	delete(account string) error
}

// Account is what ~/.mm/google.json records. Nothing in it is secret.
type Account struct {
	Email       string    `json:"email"`
	Scopes      []string  `json:"scopes"`
	ConnectedAt time.Time `json:"connectedAt"`
}

type token struct {
	Refresh string    `json:"refresh_token"`
	Access  string    `json:"access_token"`
	Expiry  time.Time `json:"expiry"`
}

// UnavailableError means there was no usable credential and **nothing was sent to
// Google**, so the caller can safely take another route.
type UnavailableError struct{ Err error }

func (e *UnavailableError) Error() string { return e.Err.Error() }
func (e *UnavailableError) Unwrap() error { return e.Err }

func mmPath(name string) (string, error) {
	home, err := os.UserHomeDir()
	return filepath.Join(home, ".mm", name), err
}

// Connected returns the account connected on this machine, or nil.
func Connected() *Account {
	p, err := mmPath("google.json")
	if err != nil {
		return nil
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var a Account
	if json.Unmarshal(b, &a) != nil || a.Email == "" {
		return nil
	}
	return &a
}

func saveAccount(a Account) error {
	p, err := mmPath("google.json")
	if err != nil {
		return err
	}
	b, _ := json.MarshalIndent(a, "", "  ")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	return os.WriteFile(p, append(b, '\n'), 0o600)
}

type oauthClient struct {
	ID       string `json:"client_id"`
	Secret   string `json:"client_secret"`
	AuthURI  string `json:"auth_uri"`
	TokenURI string `json:"token_uri"`
}

// loadClient reads the "Desktop app" client file Google hands out.
func loadClient() (*oauthClient, error) {
	p, err := mmPath("google-client.json")
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("no Google client at %s", p)
	}
	var f struct {
		Installed oauthClient `json:"installed"`
	}
	if err := json.Unmarshal(b, &f); err != nil || f.Installed.ID == "" || f.Installed.TokenURI == "" {
		return nil, fmt.Errorf("%s is not a Google \"Desktop app\" client file", p)
	}
	return &f.Installed, nil
}

var httpClient = &http.Client{Timeout: 60 * time.Second}

// tokenCall posts to Google's token endpoint. Errors carry Google's code
// (invalid_grant, …), never the request, which holds secrets.
func tokenCall(ctx context.Context, c *oauthClient, form url.Values) (*token, []string, error) {
	form.Set("client_id", c.ID)
	form.Set("client_secret", c.Secret)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.TokenURI, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := httpClient.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("could not reach Google: %w", err)
	}
	defer res.Body.Close()
	var r struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
		Expires int    `json:"expires_in"`
		Scope   string `json:"scope"`
		Error   string `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&r); err != nil {
		return nil, nil, fmt.Errorf("Google's sign-in answered %d, unreadable", res.StatusCode)
	}
	if r.Error == "invalid_grant" {
		return nil, nil, fmt.Errorf("Google has ended this access (invalid_grant). Reconnect: mm google connect")
	}
	if r.Error != "" || r.Access == "" {
		return nil, nil, fmt.Errorf("Google refused the sign-in: %s (%d)", r.Error, res.StatusCode)
	}
	return &token{Refresh: r.Refresh, Access: r.Access, Expiry: time.Now().Add(time.Duration(r.Expires) * time.Second)}, strings.Fields(r.Scope), nil
}

// access returns a usable access token, renewing it when it is about to lapse.
func access(ctx context.Context, s store, email string, force bool) (string, error) {
	b, err := s.get(email)
	if err != nil {
		return "", err
	}
	var t token
	if err := json.Unmarshal(b, &t); err != nil || t.Refresh == "" {
		return "", fmt.Errorf("the saved Google access is unreadable. Reconnect: mm google connect")
	}
	if !force && t.Access != "" && time.Until(t.Expiry) > time.Minute {
		return t.Access, nil
	}
	c, err := loadClient()
	if err != nil {
		return "", err
	}
	n, _, err := tokenCall(ctx, c, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {t.Refresh}})
	if err != nil {
		return "", err
	}
	if n.Refresh == "" {
		n.Refresh = t.Refresh
	}
	// Saving is only a cache: without it the next command renews again.
	if b, err := json.Marshal(n); err == nil {
		_ = s.set(email, b)
	}
	return n.Access, nil
}

// Check proves the saved access works for every service it covers.
func Check(ctx context.Context) error {
	a := Connected()
	if a == nil {
		return errors.New("no Google account is connected on this machine")
	}
	c, err := Open(ctx, a)
	if err != nil {
		return err
	}
	probes := map[string]func() error{
		"email":    func() error { _, err := c.profile(ctx); return err },
		"calendar": func() error { _, err := c.Events(ctx, "", 1); return err },
		"drive":    func() error { _, err := c.Files(ctx, "", 1); return err },
		"tasks":    func() error { _, err := c.taskLists(ctx); return err },
	}
	for _, s := range Services {
		if a.Has(s.Name) {
			if err := probes[s.Name](); err != nil {
				return fmt.Errorf("%s: %w", s.Label, err)
			}
		}
	}
	return nil
}

// Disconnect withdraws the grant at Google, then forgets it here.
func Disconnect(ctx context.Context) (*Account, error) {
	a := Connected()
	if a == nil {
		return nil, errors.New("no Google account is connected on this machine")
	}
	s := newStore()
	b, err := s.get(a.Email)
	if err != nil && !errors.Is(err, errNoItem) {
		return nil, err
	}
	var t token
	if err == nil && json.Unmarshal(b, &t) == nil && t.Refresh != "" {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://oauth2.googleapis.com/revoke", strings.NewReader(url.Values{"token": {t.Refresh}}.Encode()))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		res, err := httpClient.Do(req)
		if err != nil {
			return nil, fmt.Errorf("could not reach Google to withdraw access, nothing changed: %w", err)
		}
		res.Body.Close()
		// 400 means Google had already ended it.
		if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusBadRequest {
			return nil, fmt.Errorf("Google answered %d to withdrawing access, nothing changed", res.StatusCode)
		}
	}
	if err := s.delete(a.Email); err != nil && !errors.Is(err, errNoItem) {
		return nil, err
	}
	p, err := mmPath("google.json")
	if err != nil {
		return nil, err
	}
	return a, os.Remove(p)
}
