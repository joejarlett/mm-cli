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
		Short: "Keep your Google access on this machine, not the server (Gmail, macOS)",
		Long: "Connect Gmail to this Mac directly. The access is kept in your keychain and\n" +
			"`mm email` then talks to Google itself; the Meta-Me server is not involved.\n\n" +
			"It reads mail and saves drafts; you send them from Gmail. Sending and trashing go\n" +
			"to the server, which refuses them to agents. Other accounts use the server too.\n\n" +
			"The keychain is closed to SSH sessions and cron. There, mm says so and uses\n" +
			"the server route.",
	}
	c.AddCommand(
		&cobra.Command{Use: "connect", Short: "Connect Gmail in your browser", Args: cobra.NoArgs, RunE: runGoogleConnect},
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
	fmt.Printf("✓ Connected %s on this machine. mm email now talks to Gmail directly.\n", a.Email)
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
		fmt.Println("Not connected on this machine; mm email uses the server. Connect: mm google connect")
		return nil
	}
	fmt.Printf("%s, connected here %s\n", a.Email, a.ConnectedAt.Local().Format("2 Jan 2006 15:04"))
	if err != nil {
		return fmt.Errorf("not working: %w", err)
	}
	fmt.Println("✓ Gmail answers")
	return nil
}

// localGmail returns direct access to Gmail when this machine has it for the
// account asked for ("" = the default). (nil, nil) means use the server.
//
// Only a missing credential falls back. Once a request has gone to Gmail its
// error is final: repeating a send by another route could send it twice.
func localGmail(ctx context.Context, account string) (*google.Gmail, error) {
	a := google.Connected()
	if a == nil || (account != "" && !strings.EqualFold(account, a.Email)) {
		return nil, nil
	}
	g, err := google.Open(ctx, a)
	var un *google.UnavailableError
	if errors.As(err, &un) {
		fmt.Fprintf(os.Stderr, "mm: Gmail access on this machine is not usable, going through the server instead: %v\n", err)
		logFallback(err)
		return nil, nil
	}
	return g, err
}

// logFallback keeps what stderr loses in scripts: whether the local route has
// been reliable enough to retire the server one.
func logFallback(reason error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(home, ".mm", "google-fallback.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s %v\n", time.Now().UTC().Format(time.RFC3339), reason)
}

// gmailOrHub runs `local` when this machine has Gmail access, else the hub action.
func gmailOrHub[T any](ctx context.Context, account, action string, req map[string]any, resp *T, local func(*google.Gmail) (*T, error)) error {
	g, err := localGmail(ctx, account)
	if err != nil {
		return err
	}
	if g == nil {
		return http.New().Hub(ctx, "email", action, req, resp)
	}
	r, err := local(g)
	if err != nil {
		return err
	}
	*resp = *r
	return nil
}
