package http

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// What mm presents to a desk agent. desk-native specs/agent-access.md §3:
// an agent admits its own machine by the key it wrote to ~/.mm/agent-key,
// and anyone else by a 12-hour token desk.meta-me.uk signs for that one
// machine and that one user. Until an agent enforces, a request without
// either is admitted and logged, so a failure to get one is never fatal here.

// localAgentKey is this machine's agent key. Inside an agent's own shell it is
// already in the environment (the agent exports MM_AGENT_KEY); elsewhere it is
// the file the agent wrote on its first start.
func localAgentKey() string {
	if k := strings.TrimSpace(os.Getenv("MM_AGENT_KEY")); k != "" {
		return k
	}
	dir := os.Getenv("MM_DIR")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		dir = filepath.Join(home, ".mm")
	}
	b, err := os.ReadFile(filepath.Join(dir, "agent-key"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// isLoopback reports whether a base URL names this machine.
func isLoopback(base string) bool {
	u, err := url.Parse(base)
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "localhost" || h == "::1" || strings.HasPrefix(h, "127.")
}

var nodeTokens struct {
	mu   sync.Mutex
	byID map[string]string
}

// nodeToken asks desk for a token for one of the account's own agents. One
// per instance per process: a token lasts twelve hours and mm runs for
// seconds. Returns "" when signed out, when desk refuses (a node shared in
// from somebody else answers not_your_node) or when desk is unreachable.
func (c *Client) nodeToken(ctx context.Context, instanceID string) string {
	if c.Auth == nil || instanceID == "" {
		return ""
	}
	nodeTokens.mu.Lock()
	defer nodeTokens.mu.Unlock()
	if t, ok := nodeTokens.byID[instanceID]; ok {
		return t
	}
	t := c.fetchNodeToken(ctx, instanceID)
	if nodeTokens.byID == nil {
		nodeTokens.byID = map[string]string{}
	}
	nodeTokens.byID[instanceID] = t
	return t
}

func deskURL() string {
	if u := os.Getenv("MM_DESK_URL"); u != "" {
		return strings.TrimRight(u, "/")
	}
	return "https://desk.meta-me.uk"
}

func (c *Client) fetchNodeToken(ctx context.Context, instanceID string) string {
	body, _ := json.Marshal(map[string]any{
		"feature": "nodes", "action": "access",
		"payload": map[string]string{"instanceId": instanceID},
	})
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, deskURL()+"/api/actions", bytes.NewReader(body))
	if err != nil {
		return ""
	}
	req.Header.Set("Authorization", "Bearer "+c.Auth.Token)
	req.Header.Set("X-Hub-User-Id", c.Auth.UserID)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode/100 != 2 {
		return ""
	}
	return parseNodeToken(raw, instanceID)
}

// parseNodeToken reads desk's answer, bare or wrapped in `data`, and refuses
// a token issued for a different machine.
func parseNodeToken(raw []byte, instanceID string) string {
	var a struct {
		Token      string          `json:"token"`
		InstanceID string          `json:"instanceId"`
		Data       json.RawMessage `json:"data"`
	}
	if json.Unmarshal(raw, &a) != nil {
		return ""
	}
	if a.Token == "" && len(a.Data) > 0 {
		return parseNodeToken(a.Data, instanceID)
	}
	if a.InstanceID != "" && a.InstanceID != instanceID {
		return ""
	}
	return a.Token
}

// agentAuth is the bearer for a resolved agent: the local key for this
// machine, a node token for one of the account's own agents elsewhere, and
// nothing for a node shared in from another account.
func (c *Client) agentAuth(ctx context.Context, base, instanceID string, isOwner bool) string {
	if isLoopback(base) {
		return localAgentKey()
	}
	if !isOwner {
		return ""
	}
	return c.nodeToken(ctx, instanceID)
}

// AgentHeader is what a WebSocket dial to the target sends.
func (t AgentTarget) AgentHeader() http.Header {
	h := http.Header{}
	if t.Auth != "" {
		h.Set("Authorization", "Bearer "+t.Auth)
	}
	return h
}
