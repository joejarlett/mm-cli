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

// to sends every request to the test server, whatever Google address it names.
type to string

func (t to) RoundTrip(r *http.Request) (*http.Response, error) {
	u, _ := url.Parse(string(t))
	r.URL.Scheme, r.URL.Host = u.Scheme, u.Host
	return http.DefaultTransport.RoundTrip(r)
}

func fakeGoogle(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return &Client{http: &http.Client{Transport: to(s.URL)}, email: "me@example.com", token: func(_ context.Context, renew bool) (string, error) {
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
		g := fakeGoogle(t, func(w http.ResponseWriter, _ *http.Request) { calls++; w.WriteHeader(status) })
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
	ty := reflect.TypeOf(&Client{})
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
	g := fakeGoogle(t, func(w http.ResponseWriter, r *http.Request) {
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
	g := fakeGoogle(t, func(w http.ResponseWriter, r *http.Request) {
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
	g := fakeGoogle(t, func(w http.ResponseWriter, r *http.Request) {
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
	g := &Client{email: "me@example.com"}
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

func TestCalendar(t *testing.T) {
	var sent map[string]any
	c := fakeGoogle(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			sent = nil
			_ = json.NewDecoder(r.Body).Decode(&sent)
			if r.URL.Query().Get("sendUpdates") != "none" {
				t.Errorf("query %s", r.URL.RawQuery)
			}
			_, _ = io.WriteString(w, `{"id":"n","summary":"Dentist"}`)
			return
		}
		q := r.URL.Query()
		a, _ := time.Parse(time.RFC3339, q.Get("timeMin"))
		b, _ := time.Parse(time.RFC3339, q.Get("timeMax"))
		if d := b.Sub(a); d < 89*24*time.Hour || d > 91*24*time.Hour || q.Get("singleEvents") != "true" {
			t.Errorf("query %s", r.URL.RawQuery)
		}
		_, _ = io.WriteString(w, `{"items":[{"id":"a","start":{"date":"2026-12-25"},"end":{"date":"2026-12-26"}},
			{"id":"b","summary":"Call","start":{"dateTime":"2026-12-26T10:00:00Z"},"end":{"dateTime":"2026-12-26T11:00:00Z"},"attendees":[{"email":"x"},{"email":"y"}]}]}`)
	})
	l, err := c.Events(context.Background(), "", 500)
	if err != nil || len(l.Events) != 2 || l.RangeDays != 90 {
		t.Fatalf("%+v %v", l, err)
	}
	if a, b := l.Events[0], l.Events[1]; !a.AllDay || a.Summary != "(no title)" || a.Start != "2026-12-25" || b.AllDay || b.Attendees != 2 {
		t.Errorf("%+v", l.Events)
	}
	if _, err := c.CreateEvent(context.Background(), NewEvent{Title: "Dentist", Start: "2026-07-01T14:00:00"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := sent["attendees"]; ok {
		t.Error("attendees were sent")
	}
	at := func(k string) time.Time {
		v, err := time.Parse(time.RFC3339, sent[k].(map[string]any)["dateTime"].(string))
		if err != nil {
			t.Errorf("%s carries no offset: %v", k, err)
		}
		return v
	}
	if !at("start").Equal(time.Date(2026, 7, 1, 14, 0, 0, 0, time.Local)) || at("end").Sub(at("start")) != time.Hour {
		t.Errorf("%v", sent)
	}
}

func TestDriveListPutsFutureDatesLast(t *testing.T) {
	var asked []string
	c := fakeGoogle(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		asked = append(asked, q.Get("q")+"|"+q.Get("pageSize"))
		if strings.HasPrefix(q.Get("q"), "modifiedTime > ") {
			_, _ = io.WriteString(w, `{"files":[{"id":"2033"}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"files":[{"id":"a"},{"id":"b"}]}`)
	})
	r, err := c.Files(context.Background(), "", 3)
	if err != nil || len(r.Files) != 3 || r.Files[2].ID != "2033" || !strings.HasSuffix(asked[1], "|1") {
		t.Errorf("%+v %v %v", r, asked, err)
	}
	asked = nil
	if _, err := c.Files(context.Background(), "name contains 'x'", 3); err != nil || len(asked) != 1 {
		t.Errorf("%v %v", asked, err)
	}
}

func TestDriveContents(t *testing.T) {
	var meta map[string]any
	var body string
	c := fakeGoogle(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		switch {
		case r.URL.Query().Get("uploadType") == "resumable":
			if r.Header.Get("X-Upload-Content-Type") == "" {
				t.Error("the upload does not say what the contents are")
			}
			_ = json.Unmarshal(b, &meta)
			w.Header().Set("Location", "https://www.googleapis.com/put-here")
		case r.URL.Path == "/put-here":
			body = r.Method + " " + string(b)
			_, _ = io.WriteString(w, `{"id":"up","name":"n"}`)
		case r.URL.Query().Get("alt") == "media":
			_, _ = w.Write([]byte{0xff, 0xfe, 'x'})
		case strings.HasSuffix(r.URL.Path, "/export"):
			_, _ = io.WriteString(w, "Caf\u00e9")
		default:
			_, _ = io.WriteString(w, `{"id":"f","mimeType":"text/plain"}`)
		}
	})
	if r, err := c.CreateDoc(context.Background(), "n", "text/markdown", "# Hi", []string{"folder"}); err != nil || r.ID != "up" || body != "PUT # Hi" || meta["mimeType"] != docType {
		t.Errorf("%+v %v %q %v", r, err, body, meta)
	}
	if _, err := c.Upload(context.Background(), "n", "text/plain", nil, nil); err == nil {
		t.Error("an empty file was uploaded")
	}
	if r, err := c.Export(context.Background(), "f", "text/plain"); err != nil || r.Encoding != "utf8" || r.Content != "Caf\u00e9" {
		t.Errorf("%+v %v", r, err)
	}
	// Calls itself text but isn't UTF-8: printing it as text would damage it.
	if r, err := c.Download(context.Background(), "f"); err != nil || r.Encoding != "base64" {
		t.Errorf("%+v %v", r, err)
	}
}

func TestReplaceTextReportsEachCount(t *testing.T) {
	c := fakeGoogle(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"replies":[{"replaceAllText":{"occurrencesChanged":2}},{"replaceAllText":{}}]}`)
	})
	r, err := c.ReplaceText(context.Background(), "d", [][2]string{{"a", "b"}, {"gone", "x"}})
	if err != nil || r.Replacements[0].OccurrencesChanged != 2 || r.Replacements[1].OccurrencesChanged != 0 || r.Replacements[1].Find != "gone" {
		t.Errorf("%+v %v", r, err)
	}
}

func TestTasks(t *testing.T) {
	var body map[string]string
	c := fakeGoogle(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/users/@me/lists"):
			_, _ = io.WriteString(w, `{"items":[{"id":"1","title":"My Tasks"},{"id":"2","title":"Home"}]}`)
		case r.Method == "GET":
			if r.URL.Query().Has("dueMax") {
				t.Error("--all still filtered by date")
			}
			_, _ = io.WriteString(w, `{"items":[{"id":"t`+strings.Split(r.URL.Path, "/")[4]+`"}]}`)
		default:
			body = nil
			_ = json.NewDecoder(r.Body).Decode(&body)
			_, _ = io.WriteString(w, `{"id":"new","status":"completed"}`)
		}
	})
	l, err := c.Tasks(context.Background(), 7, true)
	if err != nil || len(l.Groups) != 2 || l.Groups[1].ListTitle != "Home" || l.Groups[1].Tasks[0].ID != "t2" {
		t.Errorf("%+v %v", l, err)
	}
	for list, want := range map[string]string{"": "1", "home": "2"} {
		if r, err := c.AddTask(context.Background(), NewTask{Title: "x", Due: "2026-12-20", ListTitle: list}); err != nil || r.ListID != want || body["due"] != "2026-12-20T00:00:00.000Z" {
			t.Errorf("%q: %+v %v %v", list, r, body, err)
		}
	}
	if _, err := c.AddTask(context.Background(), NewTask{Title: "x", ListTitle: "nope"}); err == nil || !strings.Contains(err.Error(), "Home") {
		t.Errorf("should name the lists there are: %v", err)
	}
	if r, err := c.CompleteTask(context.Background(), "1", "t"); err != nil || !r.OK {
		t.Errorf("%+v %v", r, err)
	}
}
