package http

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestParseNodeTokenReadsBareAndWrapped(t *testing.T) {
	if got := parseNodeToken([]byte(`{"token":"a.b.c","instanceId":"i1","expiresAt":5}`), "i1"); got != "a.b.c" {
		t.Fatalf("bare: %q", got)
	}
	if got := parseNodeToken([]byte(`{"data":{"token":"a.b.c","instanceId":"i1"}}`), "i1"); got != "a.b.c" {
		t.Fatalf("wrapped: %q", got)
	}
	if got := parseNodeToken([]byte(`{"token":"a.b.c","instanceId":"other"}`), "i1"); got != "" {
		t.Fatalf("a token for another machine was accepted: %q", got)
	}
	if got := parseNodeToken([]byte(`not json`), "i1"); got != "" {
		t.Fatalf("garbage: %q", got)
	}
}

func TestIsLoopbackMeansThisMachineOnly(t *testing.T) {
	for _, u := range []string{"http://localhost:3142", "http://127.0.0.1:3142", "http://[::1]:3142"} {
		if !isLoopback(u) {
			t.Errorf("%s should be loopback", u)
		}
	}
	for _, u := range []string{"https://m4.taildd974e.ts.net:31415", "https://localhost.evil.example"} {
		if isLoopback(u) {
			t.Errorf("%s is not this machine", u)
		}
	}
}

func TestAgentAuthPicksTheCredentialByAddress(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "agent-key"), []byte("localkey\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MM_DIR", dir)
	t.Setenv("MM_AGENT_KEY", "")
	c := &Client{} // signed out: no node token can be fetched
	ctx := context.Background()
	if got := c.agentAuth(ctx, "http://localhost:3142", "", true); got != "localkey" {
		t.Errorf("local agent: %q", got)
	}
	if got := c.agentAuth(ctx, "https://dees-imac.tail1d5901.ts.net:31415", "i9", false); got != "" {
		t.Errorf("a shared node got a credential: %q", got)
	}
	if got := c.agentAuth(ctx, "https://m4.taildd974e.ts.net:31415", "i1", true); got != "" {
		t.Errorf("signed out still produced a token: %q", got)
	}
	t.Setenv("MM_AGENT_KEY", "fromenv")
	if got := c.agentAuth(ctx, "http://localhost:3142", "", true); got != "fromenv" {
		t.Errorf("the agent's own shell: %q", got)
	}
}
