package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"mm-cli/internal/google"
	"mm-cli/internal/http"
)

// NewGoogleCmd builds `mm google`: Google access kept on this machine.
func NewGoogleCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "google",
		Short: "Keep your Google access on this machine, not the server (macOS)",
		Long: "Connect Gmail, Calendar, Drive and Tasks to this Mac directly, in one sign-in.\n" +
			"The access is kept in your keychain, and `mm email`, `calendar`, `drive` and\n" +
			"`tasks` then talk to Google themselves; the Meta-Me server is not involved.\n\n" +
			"Agents draft, you send: sending or trashing mail, deleting events and inviting\n" +
			"people still go to the server, which refuses them to agents. Other Google\n" +
			"accounts use the server too.\n\n" +
			"The keychain is closed to SSH sessions and cron. There, mm says so and uses\n" +
			"the server route.",
	}
	c.AddCommand(
		&cobra.Command{Use: "connect", Short: "Connect your Google account in your browser", Args: cobra.NoArgs, RunE: runGoogleConnect},
		&cobra.Command{Use: "status", Short: "Show the connected account and test it", Args: cobra.NoArgs, RunE: runGoogleStatus},
		&cobra.Command{Use: "disconnect", Short: "Withdraw the access at Google and forget it here", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := google.Disconnect(cmd.Context())
			if err != nil {
				return err
			}
			fmt.Printf("✓ Disconnected %s\n", a.Email)
			return nil
		}},
	)
	return c
}

func runGoogleConnect(cmd *cobra.Command, _ []string) error {
	ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Minute)
	defer cancel()
	a, err := google.Connect(ctx, func(u string) {
		fmt.Fprintf(os.Stderr, "Opening Google in your browser. If it doesn't open:\n\n  %s\n\nWaiting up to 10 minutes…\n", u)
		openBrowser(u)
	})
	if err != nil {
		return err
	}
	fmt.Printf("✓ Connected %s on this machine. mm now talks to Google directly.\n", a.Email)
	return nil
}

func runGoogleStatus(cmd *cobra.Command, _ []string) error {
	a := google.Connected()
	var err error
	if a != nil {
		err = google.Check(cmd.Context())
	}
	if wantJSON, _ := cmd.Root().PersistentFlags().GetBool("json"); wantJSON {
		out := map[string]any{"connected": a != nil, "account": a, "working": a != nil && err == nil}
		if err != nil {
			out["error"] = err.Error()
		}
		b, _ := json.MarshalIndent(out, "", "  ")
		fmt.Println(string(b))
		return nil
	}
	if a == nil {
		fmt.Println("Not connected on this machine; mm uses the server. Connect: mm google connect")
		return nil
	}
	fmt.Printf("%s, connected here %s\n", a.Email, a.ConnectedAt.Local().Format("2 Jan 2006 15:04"))
	if err != nil {
		return fmt.Errorf("not working: %w", err)
	}
	var on, off []string
	for _, s := range google.Services {
		if a.Has(s.Name) {
			on = append(on, s.Label)
		} else {
			off = append(off, s.Label)
		}
	}
	fmt.Printf("✓ Working: %s\n", strings.Join(on, ", "))
	if len(off) > 0 {
		fmt.Printf("  Still through the server: %s. To add: mm google connect\n", strings.Join(off, ", "))
	}
	return nil
}

// localGoogle returns direct access to a service ("email", "calendar", "drive",
// "tasks") when this machine has it for the account asked for ("" = the
// default). (nil, nil) means use the server.
//
// Only a missing credential falls back. Once a request has gone to Google its
// error is final: repeating a write by another route could do it twice.
func localGoogle(ctx context.Context, service, account string) (*google.Client, error) {
	a := google.Connected()
	if a == nil || !a.Has(service) || (account != "" && !strings.EqualFold(account, a.Email)) {
		return nil, nil
	}
	c, err := google.Open(ctx, a)
	var un *google.UnavailableError
	if errors.As(err, &un) {
		fmt.Fprintf(os.Stderr, "mm: Google access on this machine is not usable, going through the server instead: %v\n", err)
		logFallback(service, err)
		return nil, nil
	}
	return c, err
}

// logFallback keeps what stderr loses in scripts: whether the local route has
// been reliable enough to retire the server one.
func logFallback(service string, reason error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(home, ".mm", "google-fallback.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s %s %v\n", time.Now().UTC().Format(time.RFC3339), service, reason)
}

// googleOrHub runs `local` when this machine has the service, else the hub
// action service.action. Don't route anything the hub refuses to agents here.
func googleOrHub[T any](ctx context.Context, service, account, action string, req map[string]any, resp *T, local func(*google.Client) (*T, error)) error {
	c, err := localGoogle(ctx, service, account)
	if err != nil {
		return err
	}
	if c == nil {
		return http.New().Hub(ctx, service, action, req, resp)
	}
	r, err := local(c)
	if err != nil {
		return err
	}
	*resp = *r
	return nil
}
