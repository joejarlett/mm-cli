package google

import (
	"context"
	"encoding/base64"
	"fmt"
	"mime"
	"net/http"
	"net/mail"
	"net/url"
	"regexp"
	"strings"
	"sync"

	"mm-cli/internal/wire"
)

const (
	gmailBase = "https://gmail.googleapis.com/gmail/v1/users/me"
	maxBytes  = 26_214_400 // Gmail's own attachment cap
)

type part struct {
	PartID   string `json:"partId"`
	MimeType string `json:"mimeType"`
	Filename string `json:"filename"`
	Headers  []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"headers"`
	Body struct {
		AttachmentID string `json:"attachmentId"`
		Size         int64  `json:"size"`
		Data         string `json:"data"`
	} `json:"body"`
	Parts []part `json:"parts"`
}

type message struct {
	ID       string   `json:"id"`
	ThreadID string   `json:"threadId"`
	Snippet  string   `json:"snippet"`
	LabelIDs []string `json:"labelIds"`
	Payload  part     `json:"payload"`
}

func (p *part) header(name string) string {
	for _, h := range p.Headers {
		if strings.EqualFold(h.Name, name) {
			return h.Value
		}
	}
	return ""
}

func (c *Client) profile(ctx context.Context) (string, error) {
	var p struct {
		Email string `json:"emailAddress"`
	}
	err := c.call(ctx, http.MethodGet, gmailBase+"/profile", nil, &p)
	if err == nil && p.Email == "" {
		err = fmt.Errorf("Gmail did not say whose mailbox this is")
	}
	return p.Email, err
}

func (c *Client) message(ctx context.Context, id, format string) (*message, error) {
	var m message
	return &m, c.call(ctx, http.MethodGet, gmailBase+"/messages/"+url.PathEscape(id)+"?format="+format, nil, &m)
}

func summary(m *message) wire.HubInboxMessage {
	h := m.Payload.header
	out := wire.HubInboxMessage{ID: m.ID, ThreadID: m.ThreadID, Subject: h("Subject"), From: h("From"), To: h("To"), Date: h("Date"), Snippet: m.Snippet}
	for _, l := range m.LabelIDs {
		out.Unread = out.Unread || l == "UNREAD"
	}
	return out
}

func (c *Client) Search(ctx context.Context, q string, max int) (*wire.HubInboxSearchResp, error) {
	if max <= 0 {
		max = 20
	}
	v := url.Values{"maxResults": {fmt.Sprint(min(max, 50))}}
	if q != "" {
		v.Set("q", q)
	}
	var list struct {
		Messages []struct {
			ID string `json:"id"`
		} `json:"messages"`
	}
	if err := c.call(ctx, http.MethodGet, gmailBase+"/messages?"+v.Encode(), nil, &list); err != nil {
		return nil, err
	}
	out := &wire.HubInboxSearchResp{Messages: make([]wire.HubInboxMessage, len(list.Messages)), AccountSlug: &c.email}
	errs := make([]error, len(list.Messages))
	slots := make(chan struct{}, 10)
	var wg sync.WaitGroup
	for i, stub := range list.Messages {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			m, err := c.message(ctx, stub.ID, "metadata")
			if err != nil {
				errs[i] = err
				return
			}
			out.Messages[i] = summary(m)
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil { // the hub shows a blank row instead, which reads as an empty email
			return nil, err
		}
	}
	return out, nil
}

func (c *Client) Read(ctx context.Context, id string) (*wire.HubInboxReadResp, error) {
	m, err := c.message(ctx, id, "full")
	if err != nil {
		return nil, err
	}
	labels := m.LabelIDs
	if labels == nil {
		labels = []string{}
	}
	return &wire.HubInboxReadResp{HubInboxMessage: summary(m), CC: m.Payload.header("Cc"), Body: bodyText(&m.Payload), Labels: labels}, nil
}

func (p *part) find(match func(*part) bool) *part {
	if match(p) {
		return p
	}
	for i := range p.Parts {
		if hit := p.Parts[i].find(match); hit != nil {
			return hit
		}
	}
	return nil
}

func decode(s string) string {
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
	if err != nil {
		return ""
	}
	return string(b)
}

func bodyText(p *part) string {
	typed := func(t string) *part {
		return p.find(func(x *part) bool { return x.MimeType == t && x.Filename == "" && x.Body.Data != "" })
	}
	if x := typed("text/plain"); x != nil {
		return decode(x.Body.Data)
	}
	if x := typed("text/html"); x != nil {
		return htmlText(decode(x.Body.Data))
	}
	return decode(p.Body.Data)
}

var (
	dropRe  = regexp.MustCompile(`(?is)<style.*?</style>|<script.*?</script>`)
	breakRe = regexp.MustCompile(`(?i)<br\s*/?>`)
	paraRe  = regexp.MustCompile(`(?i)</p>`)
	tagRe   = regexp.MustCompile(`<[^>]+>`)
	gapRe   = regexp.MustCompile(`\n{3,}`)
	unquote = strings.NewReplacer("&nbsp;", " ", "&amp;", "&", "&lt;", "<", "&gt;", ">", "&quot;", `"`, "&#39;", "'")
)

func htmlText(s string) string {
	s = paraRe.ReplaceAllString(breakRe.ReplaceAllString(dropRe.ReplaceAllString(s, ""), "\n"), "\n\n")
	return strings.TrimSpace(gapRe.ReplaceAllString(unquote.Replace(tagRe.ReplaceAllString(s, "")), "\n\n"))
}

var inlineRe = regexp.MustCompile(`(?i)^\s*inline\b`)

func (c *Client) Attachments(ctx context.Context, id string) (*wire.HubInboxAttachmentsResp, error) {
	m, err := c.message(ctx, id, "full")
	if err != nil {
		return nil, err
	}
	out := &wire.HubInboxAttachmentsResp{ID: m.ID, Subject: m.Payload.header("Subject"), Attachments: []wire.HubInboxAttachment{}, AccountSlug: &c.email}
	var walk func(*part)
	walk = func(p *part) {
		if p.Filename != "" {
			out.Attachments = append(out.Attachments, wire.HubInboxAttachment{
				AttachmentID: p.Body.AttachmentID, PartID: p.PartID, Filename: p.Filename, MimeType: p.MimeType,
				Size: p.Body.Size, Inline: inlineRe.MatchString(p.header("Content-Disposition")),
			})
		}
		for i := range p.Parts {
			walk(&p.Parts[i])
		}
	}
	walk(&m.Payload)
	return out, nil
}

// Attachment re-reads the message for the bytes: Gmail mints a new
// attachmentId on every read, so only the part's position is lasting.
func (c *Client) Attachment(ctx context.Context, id, partID string) (*wire.HubInboxAttachmentResp, error) {
	m, err := c.message(ctx, id, "full")
	if err != nil {
		return nil, err
	}
	p := m.Payload.find(func(x *part) bool { return x.PartID == partID && x.Filename != "" })
	if p == nil {
		return nil, fmt.Errorf("no attachment part %s on message %s", partID, id)
	}
	if p.Body.Size > maxBytes {
		return nil, fmt.Errorf("attachment is %d bytes; the limit is %d", p.Body.Size, maxBytes)
	}
	out := &wire.HubInboxAttachmentResp{ID: m.ID, AttachmentID: p.Body.AttachmentID, Filename: p.Filename, MimeType: p.MimeType, Size: p.Body.Size, Data: p.Body.Data}
	if out.Data == "" {
		var r struct {
			Data string `json:"data"`
		}
		if err := c.call(ctx, http.MethodGet, gmailBase+"/messages/"+url.PathEscape(id)+"/attachments/"+url.PathEscape(p.Body.AttachmentID), nil, &r); err != nil {
			return nil, err
		}
		out.Data = r.Data
	}
	return out, nil
}

// Outgoing is a message to save as a draft.
type Outgoing struct {
	To, Subject, Body string
	HTML              bool
	Cc, Bcc           []string
}

func (c *Client) raw(o Outgoing) (map[string]string, error) {
	var b strings.Builder
	addresses := func(name, list string) error {
		if list == "" {
			return nil
		}
		parsed, err := mail.ParseAddressList(list)
		if err != nil {
			return fmt.Errorf("%s address not understood: %w", name, err)
		}
		all := make([]string, len(parsed))
		for i, a := range parsed {
			all[i] = a.String()
		}
		fmt.Fprintf(&b, "%s: %s\r\n", name, strings.Join(all, ", "))
		return nil
	}
	for _, h := range [][2]string{{"From", c.email}, {"To", o.To}, {"Cc", strings.Join(o.Cc, ", ")}, {"Bcc", strings.Join(o.Bcc, ", ")}} {
		if err := addresses(h[0], h[1]); err != nil {
			return nil, err
		}
	}
	if strings.ContainsAny(o.Subject, "\r\n") {
		return nil, fmt.Errorf("the subject has to be one line")
	}
	kind := "plain"
	if o.HTML {
		kind = "html"
	}
	fmt.Fprintf(&b, "Subject: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/%s; charset=utf-8\r\nContent-Transfer-Encoding: base64\r\n\r\n",
		mime.QEncoding.Encode("utf-8", o.Subject), kind)
	enc := base64.StdEncoding.EncodeToString([]byte(o.Body))
	for len(enc) > 76 {
		b.WriteString(enc[:76] + "\r\n")
		enc = enc[76:]
	}
	b.WriteString(enc + "\r\n")
	return map[string]string{"raw": base64.RawURLEncoding.EncodeToString([]byte(b.String()))}, nil
}

func (c *Client) Draft(ctx context.Context, o Outgoing) (*wire.HubGmailDraftResp, error) {
	raw, err := c.raw(o)
	if err != nil {
		return nil, err
	}
	var r struct {
		ID      string `json:"id"`
		Message struct {
			ID string `json:"id"`
		} `json:"message"`
	}
	if err := c.call(ctx, http.MethodPost, gmailBase+"/drafts", map[string]any{"message": raw}, &r); err != nil {
		return nil, err
	}
	return &wire.HubGmailDraftResp{ID: r.ID, MessageID: &r.Message.ID}, nil
}
