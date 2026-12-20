package google

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

func random() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// Connect runs Google's sign-in for desktop apps: the browser returns a
// one-time code to a listener on this machine, and only this process holds the
// verifier that makes the code usable (PKCE). `show` is given the address to open.
func Connect(ctx context.Context, show func(string)) (*Account, error) {
	if err := checkSigned(); err != nil {
		return nil, err
	}
	c, err := loadClient()
	if err != nil {
		return nil, err
	}
	s := newStore()
	// Before the user goes through Google's screens, not after.
	if err := s.set("keychain-check", []byte("ok")); err != nil {
		return nil, err
	}
	_ = s.delete("keychain-check")

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	state, verifier, redirect := random(), random(), "http://"+ln.Addr().String()
	type answer struct {
		code string
		err  error
	}
	got := make(chan answer, 1)
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: callback(state, func(code string, err error) {
		select {
		case got <- answer{code, err}:
		default:
		}
	})}
	go func() { _ = srv.Serve(ln) }()
	defer func() {
		stop, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(stop)
	}()

	show(authURL(c, redirect, state, verifier))
	var a answer
	select {
	case a = <-got:
	case <-ctx.Done():
		return nil, errors.New("no answer from the browser in time, nothing saved")
	}
	if a.err != nil {
		return nil, a.err
	}

	t, scopes, err := tokenCall(ctx, c, url.Values{
		"grant_type": {"authorization_code"}, "code": {a.code}, "code_verifier": {verifier}, "redirect_uri": {redirect},
	})
	if err != nil {
		return nil, err
	}
	if t.Refresh == "" {
		return nil, errors.New("Google gave no lasting access, nothing saved")
	}
	acct := Account{Scopes: scopes, ConnectedAt: time.Now().UTC()}
	for _, s := range Services {
		if !acct.Has(s.Name) {
			return nil, fmt.Errorf("not every %s box was ticked, nothing saved. Run it again and tick them all", s.Label)
		}
	}
	g := &Client{http: httpClient, token: func(context.Context, bool) (string, error) { return t.Access, nil }}
	email, err := g.profile(ctx)
	if err != nil {
		return nil, err
	}
	b, _ := json.Marshal(t)
	if err := s.set(email, b); err != nil {
		return nil, err
	}
	if _, err := s.get(email); err != nil {
		return nil, fmt.Errorf("saved, but could not be read back: %w", err)
	}
	acct.Email = email
	return &acct, saveAccount(acct)
}

func authURL(c *oauthClient, redirect, state, verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	var scopes []string
	for _, s := range Services {
		for _, n := range s.scopes {
			scopes = append(scopes, scopeRoot+n)
		}
	}
	return c.AuthURI + "?" + url.Values{
		"client_id": {c.ID}, "redirect_uri": {redirect}, "response_type": {"code"},
		"scope": {strings.Join(scopes, " ")}, "state": {state},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"},
		"access_type": {"offline"}, "prompt": {"consent"},
	}.Encode()
}

// callback accepts one answer carrying our own state. Anything else that finds
// the port is refused and does not end the wait.
func callback(state string, done func(code string, err error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/" || q.Get("state") != state {
			http.Error(w, "Not a sign-in this mm started.", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if q.Get("code") == "" {
			fmt.Fprintln(w, "Not connected. You can close this tab.")
			done("", errors.New("Google access was not granted, nothing saved"))
			return
		}
		fmt.Fprintln(w, "Almost done: go back to mm to see the result. You can close this tab.")
		done(q.Get("code"), nil)
	})
}
