package google

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"mm-cli/internal/wire"
)

const (
	driveBase       = "https://www.googleapis.com/drive/v3"
	driveUploadBase = "https://www.googleapis.com/upload/drive/v3"
	docsBase        = "https://docs.googleapis.com/v1/documents"
	docType         = "application/vnd.google-apps.document"
)

func fileURL(id string) string { return driveBase + "/files/" + url.PathEscape(id) }

// Files lists newest first. Without a query, files dated in the future come
// last: a shared file can carry a date years ahead and would otherwise sit on
// top of every listing (same as the hub's listNewestFirst).
func (c *Client) Files(ctx context.Context, q string, max int) (*wire.HubDriveListResp, error) {
	if max <= 0 {
		max = 25
	}
	max = min(max, 100)
	list := func(q string, n int) ([]wire.HubDriveFile, error) {
		var r struct {
			Files []wire.HubDriveFile `json:"files"`
		}
		err := c.get(ctx, driveBase+"/files", url.Values{"q": {q}, "pageSize": {fmt.Sprint(n)}, "orderBy": {"modifiedTime desc"},
			"fields": {"files(id,name,mimeType,modifiedTime,webViewLink)"}}, &r)
		return r.Files, err
	}
	out := &wire.HubDriveListResp{Files: []wire.HubDriveFile{}, AccountSlug: &c.email}
	queries := []string{q}
	if q == "" {
		now := time.Now().UTC().Format(time.RFC3339)
		queries = []string{"modifiedTime <= '" + now + "'", "modifiedTime > '" + now + "'"}
	}
	for _, q := range queries {
		if len(out.Files) >= max {
			break
		}
		f, err := list(q, max-len(out.Files))
		if err != nil {
			return nil, err
		}
		out.Files = append(out.Files, f...)
	}
	return out, nil
}

func (c *Client) File(ctx context.Context, id string) (*wire.HubDriveGetResp, error) {
	var r wire.HubDriveGetResp
	return &r, c.get(ctx, fileURL(id), url.Values{"supportsAllDrives": {"true"},
		"fields": {"id,name,mimeType,modifiedTime,webViewLink,parents,size"}}, &r)
}

var textRe = regexp.MustCompile(`^text/|^application/(json|xml|javascript)`)

// contents returns a file's body as text when it is text, else base64.
func (c *Client) contents(ctx context.Context, address, kind string) (string, string, error) {
	b, _, err := c.do(ctx, media, http.MethodGet, address, nil, nil)
	if err != nil {
		return "", "", err
	}
	if textRe.MatchString(kind) && utf8.Valid(b) {
		return string(b), "utf8", nil
	}
	return base64.StdEncoding.EncodeToString(b), "base64", nil
}

func (c *Client) Export(ctx context.Context, id, kind string) (*wire.HubDriveExportResp, error) {
	s, enc, err := c.contents(ctx, fileURL(id)+"/export?"+url.Values{"mimeType": {kind}}.Encode(), kind)
	if err != nil {
		return nil, err
	}
	return &wire.HubDriveExportResp{Content: s, Encoding: enc, MimeType: kind}, nil
}

func (c *Client) Download(ctx context.Context, id string) (*wire.HubDriveDownloadResp, error) {
	f, err := c.File(ctx, id)
	if err != nil {
		return nil, err
	}
	s, enc, err := c.contents(ctx, fileURL(id)+"?alt=media&supportsAllDrives=true", f.MimeType)
	if err != nil {
		return nil, err
	}
	return &wire.HubDriveDownloadResp{Content: s, Encoding: enc, MimeType: f.MimeType}, nil
}

func described(name, kind string, parents []string) map[string]any {
	m := map[string]any{"name": name}
	if kind != "" {
		m["mimeType"] = kind
	}
	if len(parents) > 0 {
		m["parents"] = parents
	}
	return m
}

func (c *Client) Upload(ctx context.Context, name, kind string, content []byte, parents []string) (*wire.HubDriveUploadResp, error) {
	if len(content) == 0 {
		return nil, fmt.Errorf("%s is empty", name)
	}
	var r wire.HubDriveUploadResp
	return &r, c.upload(ctx, described(name, kind, parents), kind, content, "id,name,mimeType,parents,webViewLink", &r)
}

// CreateDoc has Drive convert the content into a native Google Doc.
func (c *Client) CreateDoc(ctx context.Context, name, kind, content string, parents []string) (*wire.HubDriveCreateDocResp, error) {
	var r wire.HubDriveCreateDocResp
	return &r, c.upload(ctx, described(name, docType, parents), kind, []byte(content), "id,name,webViewLink", &r)
}

// FileChange renames, moves, or puts a file in (or takes it out of) the Trash,
// where Drive keeps it for 30 days. Nothing here removes a file for good.
type FileChange struct {
	Name      string
	Into, Out []string
	Trashed   *bool
}

func (c *Client) UpdateFile(ctx context.Context, id string, ch FileChange) (*wire.HubDriveUpdateResp, error) {
	q := url.Values{"supportsAllDrives": {"true"}, "fields": {"id,name,mimeType,parents,modifiedTime,webViewLink"}}
	if len(ch.Into) > 0 {
		q.Set("addParents", strings.Join(ch.Into, ","))
	}
	if len(ch.Out) > 0 {
		q.Set("removeParents", strings.Join(ch.Out, ","))
	}
	body := map[string]any{}
	if ch.Name != "" {
		body["name"] = ch.Name
	}
	if ch.Trashed != nil {
		body["trashed"] = *ch.Trashed
	}
	var r wire.HubDriveUpdateResp
	return &r, c.call(ctx, http.MethodPatch, fileURL(id)+"?"+q.Encode(), body, &r)
}

func (c *Client) CopyFile(ctx context.Context, id, name string, parents []string) (*wire.HubDriveCopyResp, error) {
	body := map[string]any{}
	if name != "" {
		body["name"] = name
	}
	if len(parents) > 0 {
		body["parents"] = parents
	}
	var r wire.HubDriveCopyResp
	return &r, c.call(ctx, http.MethodPost, fileURL(id)+"/copy?supportsAllDrives=true&fields=id,name,mimeType,parents,webViewLink", body, &r)
}

// ReplaceText swaps literal strings inside a Doc. pairs are {find, replace}.
func (c *Client) ReplaceText(ctx context.Context, id string, pairs [][2]string) (*wire.HubDriveReplaceTextResp, error) {
	reqs := make([]any, len(pairs))
	for i, p := range pairs {
		if p[0] == "" {
			return nil, fmt.Errorf("every replacement needs something to find")
		}
		reqs[i] = map[string]any{"replaceAllText": map[string]any{
			"containsText": map[string]any{"text": p[0], "matchCase": true}, "replaceText": p[1]}}
	}
	var r struct {
		Replies []struct {
			Replaced struct {
				Count int `json:"occurrencesChanged"`
			} `json:"replaceAllText"`
		} `json:"replies"`
	}
	if err := c.call(ctx, http.MethodPost, docsBase+"/"+url.PathEscape(id)+":batchUpdate", map[string]any{"requests": reqs}, &r); err != nil {
		return nil, err
	}
	if len(r.Replies) != len(pairs) {
		return nil, fmt.Errorf("Google answered %d of %d replacements; check the document", len(r.Replies), len(pairs))
	}
	out := &wire.HubDriveReplaceTextResp{DocumentID: id, Replacements: make([]wire.HubDriveReplacement, len(pairs))}
	for i, p := range pairs {
		out.Replacements[i] = wire.HubDriveReplacement{Find: p[0], OccurrencesChanged: r.Replies[i].Replaced.Count}
	}
	return out, nil
}
