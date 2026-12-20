package google

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// Client calls Google as the connected account. Its methods answer in the same
// shapes as the hub's handlers (meta-me.uk src/lib/server/mm), so mm prints the
// same either way.
type Client struct {
	http  *http.Client
	email string
	token func(ctx context.Context, renew bool) (string, error)
}

// Open gets a usable credential first, so a failure here means nothing has
// been sent to Google on the user's behalf.
func Open(ctx context.Context, a *Account) (*Client, error) {
	s := newStore()
	t, err := access(ctx, s, a.Email, false)
	if err != nil {
		return nil, &UnavailableError{err}
	}
	return &Client{http: &http.Client{}, email: a.Email, token: func(ctx context.Context, renew bool) (string, error) {
		if renew {
			n, err := access(ctx, s, a.Email, true)
			if err == nil {
				t = n
			}
			return n, err
		}
		return t, nil
	}}, nil
}

const (
	quick = time.Minute
	media = 10 * time.Minute // a file's contents, in either direction
)

// do makes one request. A read is retried once when Google is briefly unable;
// a write never is, since the first may have gone through.
func (c *Client) do(ctx context.Context, limit time.Duration, method, address string, header map[string]string, body []byte) ([]byte, http.Header, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	renew := false
	for attempt := 0; ; attempt++ {
		t, err := c.token(ctx, renew)
		if err != nil {
			return nil, nil, err
		}
		req, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(body))
		if err != nil {
			return nil, nil, err
		}
		req.Header.Set("Authorization", "Bearer "+t)
		for k, v := range header {
			req.Header.Set(k, v)
		}
		b, res, err := c.send(req)
		if err != nil {
			return nil, nil, err
		}
		if res.StatusCode == http.StatusOK {
			return b, res.Header, nil
		}
		if attempt == 0 {
			if res.StatusCode == http.StatusUnauthorized { // refused unread, so safe for a write too
				renew = true
				continue
			}
			if method == http.MethodGet && (res.StatusCode == http.StatusTooManyRequests || res.StatusCode >= 500) {
				select {
				case <-time.After(1500 * time.Millisecond):
				case <-ctx.Done():
					return nil, nil, ctx.Err()
				}
				continue
			}
		}
		return nil, nil, refusal(res.StatusCode, b)
	}
}

func (c *Client) send(req *http.Request) ([]byte, *http.Response, error) {
	res, err := c.http.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("could not reach Google: %w", err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, nil, fmt.Errorf("Google's answer was cut short: %w", err)
	}
	return b, res, nil
}

func refusal(status int, body []byte) error {
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &e)
	return fmt.Errorf("Google answered %d: %s", status, e.Error.Message)
}

// call sends and receives JSON.
func (c *Client) call(ctx context.Context, method, address string, in, out any) error {
	var body []byte
	var header map[string]string
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return err
		}
		header = map[string]string{"Content-Type": "application/json"}
	}
	b, _, err := c.do(ctx, quick, method, address, header, body)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func (c *Client) get(ctx context.Context, address string, q url.Values, out any) error {
	if len(q) > 0 {
		address += "?" + q.Encode()
	}
	return c.call(ctx, http.MethodGet, address, nil, out)
}

// upload sends contents in Drive's two steps: describe the file, then send the
// bytes to the one-off address Google returns. The single-request form is only
// meant for files up to 5 MB.
func (c *Client) upload(ctx context.Context, meta any, contentType string, content []byte, fields string, out any) error {
	m, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	q := url.Values{"uploadType": {"resumable"}, "supportsAllDrives": {"true"}, "fields": {fields}}
	_, h, err := c.do(ctx, quick, http.MethodPost, driveUploadBase+"/files?"+q.Encode(), map[string]string{
		"Content-Type": "application/json; charset=UTF-8",
		// Without this Google refuses to turn the contents into a Doc.
		"X-Upload-Content-Type": contentType,
	}, m)
	if err != nil {
		return err
	}
	to := h.Get("Location")
	if to == "" {
		return errors.New("Google gave no address to upload to")
	}
	ctx, cancel := context.WithTimeout(ctx, media)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, to, bytes.NewReader(content))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", contentType)
	b, res, err := c.send(req)
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusCreated {
		return refusal(res.StatusCode, b)
	}
	return json.Unmarshal(b, out)
}
