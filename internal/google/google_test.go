package google

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

type memStore map[string][]byte

func (m memStore) set(a string, b []byte) error { m[a] = b; return nil }
func (m memStore) delete(a string) error        { delete(m, a); return nil }
func (m memStore) get(a string) ([]byte, error) {
	if b, ok := m[a]; ok {
		return b, nil
	}
	return nil, errNoItem
}

func fakeGmail(t *testing.T, h http.HandlerFunc) *Gmail {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return &Gmail{base: s.URL, email: "me@example.com", token: func(_ context.Context, renew bool) (string, error) {
		if renew {
			return "new", nil
		}
		return "old", nil
	}}
}

func b64(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }

func TestWritesAreNeverRepeated(t *testing.T) {
	for _, status := range []int{429, 500, 503} {
		calls := 0
		g := fakeGmail(t, func(w http.ResponseWriter, _ *http.Request) { calls++; w.WriteHeader(status) })
		_, err := g.Draft(context.Background(), Outgoing{To: "a@example.com", Subject: "s", Body: "b"})
		if err == nil || calls != 1 {
			t.Errorf("%d: %d calls, err %v; want one call and an error", status, calls, err)
		}
		var un *UnavailableError
		if errors.As(err, &un) {
			t.Errorf("%d: reported as unavailable, so the caller would repeat it through the server", status)
		}
	}
}

// The hub enforces "agents draft; you send", and calls from here never reach it.
func TestNothingHereSendsOrDeletes(t *testing.T) {
	ty := reflect.TypeOf(&Gmail{})
	for i := range ty.NumMethod() {
		n := ty.Method(i).Name
		for _, banned := range []string{"Send", "Delete", "Trash", "Invite"} {
			if strings.Contains(n, banned) {
				t.Errorf("%s skips the hub's check; route it through the hub", n)
			}
		}
	}
}

func TestExpiredTokenIsRenewedOnce(t *testing.T) {
	var seen []string
	g := fakeGmail(t, func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("Authorization"))
		if seen[len(seen)-1] != "Bearer new" {
			w.WriteHeader(401)
			return
		}
		_, _ = io.WriteString(w, `{"emailAddress":"me@example.com"}`)
	})
	if _, err := g.profile(context.Background()); err != nil || len(seen) != 2 {
		t.Fatalf("err %v after %v", err, seen)
	}
}

func TestSearchKeepsOrderAndFailsLoudly(t *testing.T) {
	broken := false
	g := fakeGmail(t, func(w http.ResponseWriter, r *http.Request) {
		id := filepath.Base(r.URL.Path)
		switch {
		case id == "messages":
			if r.URL.Query().Get("q") != "from:x after:2026/01/01" || r.URL.Query().Get("maxResults") != "50" {
				t.Errorf("query %s", r.URL.RawQuery)
			}
			_, _ = io.WriteString(w, `{"messages":[{"id":"a"},{"id":"b"},{"id":"c"}]}`)
		case id == "b" && broken:
			w.WriteHeader(404)
		default:
			if id == "a" {
				time.Sleep(20 * time.Millisecond)
			}
			_, _ = io.WriteString(w, `{"id":"`+id+`","labelIds":["UNREAD"],"payload":{"headers":[{"name":"subject","value":"S-`+id+`"}]}}`)
		}
	})
	r, err := g.Search(context.Background(), "from:x after:2026/01/01", 500)
	if err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"a", "b", "c"} {
		if m := r.Messages[i]; m.ID != id || m.Subject != "S-"+id || !m.Unread {
			t.Errorf("row %d: %+v", i, m)
		}
	}
	broken = true
	if _, err := g.Search(context.Background(), "from:x after:2026/01/01", 500); err == nil {
		t.Error("a message that could not be read was passed over in silence")
	}
}

func TestReadAndAttachments(t *testing.T) {
	doc := map[string]any{"id": "m", "payload": map[string]any{"mimeType": "multipart/mixed", "parts": []any{
		map[string]any{"partId": "0", "mimeType": "text/html", "body": map[string]any{"data": b64("<style>x</style><p>Caf\u00e9 &amp; tea</p><p>Two</p>")}},
		map[string]any{"partId": "1", "mimeType": "text/plain", "filename": "notes.txt", "body": map[string]any{"attachmentId": "fresh", "size": 5}},
		map[string]any{"partId": "2", "mimeType": "image/png", "filename": "logo.png", "headers": []any{map[string]any{"name": "Content-Disposition", "value": "inline; x"}}, "body": map[string]any{"data": b64("png")}},
	}}}
	g := fakeGmail(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/attachments/fresh") {
			_, _ = io.WriteString(w, `{"data":"`+b64("hello")+`"}`)
			return
		}
		_ = json.NewEncoder(w).Encode(doc)
	})
	m, err := g.Read(context.Background(), "m")
	if err != nil || m.Body != "Caf\u00e9 & tea\n\nTwo" {
		t.Errorf("body %q, err %v", m.Body, err)
	}
	l, err := g.Attachments(context.Background(), "m")
	if err != nil || len(l.Attachments) != 2 || l.Attachments[0].Inline || !l.Attachments[1].Inline {
		t.Fatalf("%+v %v", l, err)
	}
	a, err := g.Attachment(context.Background(), "m", "1")
	if err != nil || decode(a.Data) != "hello" {
		t.Errorf("%+v %v", a, err)
	}
	if _, err := g.Attachment(context.Background(), "m", "9"); err == nil {
		t.Error("a part that isn't there was accepted")
	}
}

func TestRawMessage(t *testing.T) {
	g := &Gmail{email: "me@example.com"}
	body := strings.Repeat("Caf\u00e9 - long line. ", 40)
	raw, err := g.raw(Outgoing{To: "Zo\u00eb <z@example.com>, b@example.com", Subject: "H\u00e9llo", Body: body, Bcc: []string{"c@example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	m, err := mail.ReadMessage(strings.NewReader(decode(raw["raw"])))
	if err != nil {
		t.Fatal(err)
	}
	to, err := m.Header.AddressList("To")
	if err != nil || len(to) != 2 || to[0].Name != "Zo\u00eb" || m.Header.Get("Bcc") == "" {
		t.Errorf("To %v, Bcc %q, err %v", to, m.Header.Get("Bcc"), err)
	}
	got, _ := io.ReadAll(base64.NewDecoder(base64.StdEncoding, m.Body))
	if string(got) != body {
		t.Error("the body did not survive")
	}
	for _, bad := range []Outgoing{{To: "a@example.com", Subject: "x\r\nBcc: evil@example.com"}, {To: "a@example.com\r\nBcc: evil@example.com", Subject: "x"}, {To: "not an address", Subject: "x"}} {
		if _, err := g.raw(bad); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

func TestCallbackAcceptsOnlyOurState(t *testing.T) {
	type res struct {
		code string
		err  error
	}
	var got []res
	h := callback("mine", func(c string, err error) { got = append(got, res{c, err}) })
	hit := func(u string) int {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", u, nil))
		return w.Code
	}
	if hit("/?state=theirs&code=x") != 400 || hit("/favicon.ico") != 400 || len(got) != 0 {
		t.Fatalf("a stranger's request ended the wait: %v", got)
	}
	hit("/?state=mine&code=good")
	hit("/?state=mine&error=access_denied")
	if len(got) != 2 || got[0].code != "good" || got[1].err == nil {
		t.Errorf("%v", got)
	}
}

func TestAccessRenewsAndKeepsTheRefreshToken(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	fail := false
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("refresh_token") != "R" {
			t.Errorf("form %v", url.Values(r.Form).Encode())
		}
		if fail {
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
			return
		}
		_, _ = io.WriteString(w, `{"access_token":"A2","expires_in":3600}`)
	}))
	defer s.Close()
	_ = os.Mkdir(filepath.Join(home, ".mm"), 0o700)
	c, _ := json.Marshal(map[string]any{"installed": map[string]string{"client_id": "i", "client_secret": "s", "token_uri": s.URL}})
	_ = os.WriteFile(filepath.Join(home, ".mm", "google-client.json"), c, 0o600)

	old, _ := json.Marshal(token{Refresh: "R", Access: "A1", Expiry: time.Now().Add(-time.Hour)})
	st := memStore{"me": old}
	if a, err := access(context.Background(), st, "me", false); err != nil || a != "A2" {
		t.Fatalf("%q %v", a, err)
	}
	fail = true
	if a, err := access(context.Background(), st, "me", false); err != nil || a != "A2" {
		t.Errorf("a fresh token was not reused: %q %v", a, err)
	}
	if _, err := access(context.Background(), st, "me", true); err == nil || !strings.Contains(err.Error(), "mm google connect") {
		t.Errorf("ended access should say how to fix it: %v", err)
	}
}
