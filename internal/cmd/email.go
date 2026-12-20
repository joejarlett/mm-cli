package cmd

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"mm-cli/internal/google"
	"mm-cli/internal/http"
	"mm-cli/internal/wire"
)

// NewEmailCmd builds the `mm email` tree.
func NewEmailCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "email",
		Short: "Email — search your Gmail inbox; send/draft real Gmail with --from",
		Long: "Email across two surfaces:\n" +
			"  • Gmail (your linked account) — search/read the inbox; send/draft/trash\n" +
			"    real mail with --from <gmail-address>.\n" +
			"  • Platform log — outbound mail the platform sent (send/draft without\n" +
			"    --from, list, get, resend). Admin view of system mail.\n\n" +
			"Gmail goes through the server, or straight to Google from this Mac after\n" +
			"`mm google connect`.",
		Example: "  mm email search \"from:nora after:2026/05/01\"\n" +
			"  mm email send --from joe.jarlett@gmail.com --to x@y.com --subject Hi --body \"...\"\n" +
			"  mm email attachments <gmail-message-id>\n" +
			"  mm email download <gmail-message-id> --all --out ~/Downloads\n" +
			"  mm email trash <gmail-message-id>",
	}
	cmd.AddCommand(
		newEmailListCmd(), newEmailGetCmd(), newEmailSendCmd(),
		newEmailDraftCmd(), newEmailResendCmd(), newEmailSearchCmd(), newEmailReadCmd(),
		newEmailTrashCmd(), newEmailAttachmentsCmd(), newEmailDownloadCmd(),
	)
	return cmd
}

func newEmailTrashCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "trash <gmail-message-id>",
		Short: "Move a Gmail message to the trash",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			wantJSON, _ := cmd.Root().PersistentFlags().GetBool("json")
			account, _ := cmd.Flags().GetString("account")
			req := map[string]any{"id": args[0]}
			if account != "" {
				req["accountSlug"] = account
			}
			var resp wire.HubGmailTrashResp
			if err := http.New().Hub(cmd.Context(), "email", "gmail.trash", req, &resp); err != nil {
				return err
			}
			if wantJSON {
				out, _ := json.MarshalIndent(resp, "", "  ")
				fmt.Println(string(out))
				return nil
			}
			fmt.Printf("✓ Trashed: %s\n", resp.ID)
			return nil
		},
	}
	c.Flags().String("account", "", "Pick a linked Google account (see mm accounts)")
	return c
}

// runGmailSend proxies a real Gmail draft/send through the gateway (the
// --from path). Plain body by default; HTML auto-detected.
// gmailBody picks the content and type for the Gmail path. --body wins and is
// sniffed for HTML; --text alone is sent as plain (never sniffed, so a plain
// "Name <addr>" line can't flip it to HTML). Neither set is an error: the
// gateway would otherwise save an empty draft and report success.
func gmailBody(body, text string) (content, bodyType string, err error) {
	switch {
	case body != "":
		if strings.Contains(body, "<") && strings.Contains(body, ">") {
			return body, "html", nil
		}
		return body, "plain", nil
	case text != "":
		return text, "plain", nil
	default:
		return "", "", fmt.Errorf("empty message: pass --body (HTML or plain) or --text (plain)")
	}
}

func runGmailSend(cmd *cobra.Command, draftOnly bool, to, subject, body, text, from string) error {
	wantJSON, _ := cmd.Root().PersistentFlags().GetBool("json")
	if to == "" || subject == "" {
		return fmt.Errorf("Usage: mm email %s --from <gmail> --to <addr> --subject <s> --body <text> [--cc a,b] [--bcc c]",
			map[bool]string{true: "draft", false: "send"}[draftOnly])
	}
	content, bodyType, err := gmailBody(body, text)
	if err != nil {
		return err
	}
	req := map[string]any{"to": to, "subject": subject, "body": content, "body_type": bodyType, "from": from}
	if cc, _ := cmd.Flags().GetString("cc"); cc != "" {
		req["cc"] = splitCSV(cc)
	}
	if bcc, _ := cmd.Flags().GetString("bcc"); bcc != "" {
		req["bcc"] = splitCSV(bcc)
	}

	out := google.Outgoing{To: to, Subject: subject, Body: content, HTML: bodyType == "html"}
	out.Cc, _ = req["cc"].([]string)
	out.Bcc, _ = req["bcc"].([]string)

	if draftOnly {
		var r wire.HubGmailDraftResp
		if err := googleOrHub(cmd.Context(), "email", from, "gmail.draft", req, &r, func(g *google.Client) (*wire.HubGmailDraftResp, error) {
			return g.Draft(cmd.Context(), out)
		}); err != nil {
			return err
		}
		if wantJSON {
			out, _ := json.MarshalIndent(r, "", "  ")
			fmt.Println(string(out))
			return nil
		}
		fmt.Printf("✓ Gmail draft saved (to: %s)\n", to)
		if r.MessageID != nil && *r.MessageID != "" {
			fmt.Printf("  Message ID: %s\n", *r.MessageID)
		}
		return nil
	}
	var r wire.HubGmailSendResp
	// Always the hub, which refuses an agent: "agents draft; you send". Going
	// straight to Gmail would skip that rule (see package google).
	if err := http.New().Hub(cmd.Context(), "email", "gmail.send", req, &r); err != nil {
		return err
	}
	if wantJSON {
		out, _ := json.MarshalIndent(r, "", "  ")
		fmt.Println(string(out))
		return nil
	}
	fmt.Printf("✓ Gmail sent (to: %s)\n", to)
	if r.From != nil && *r.From != "" {
		fmt.Printf("  From: %s\n", *r.From)
	}
	return nil
}

func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func newEmailListCmd() *cobra.Command {
	c := &cobra.Command{Use: "list", Aliases: []string{"ls"}, Short: "List recent platform-sent messages", Args: cobra.NoArgs, RunE: runEmailList}
	c.Flags().String("status", "", "Filter by status")
	c.Flags().String("template", "", "Filter by template name")
	c.Flags().String("q", "", "Free-text filter")
	c.Flags().Int("limit", 0, "Max rows")
	return c
}

func newEmailGetCmd() *cobra.Command {
	return &cobra.Command{Use: "get [id]", Aliases: []string{"show"}, Short: "Show a platform-log row", Args: cobra.ExactArgs(1), RunE: runEmailGet}
}

func newEmailSendCmd() *cobra.Command {
	c := &cobra.Command{Use: "send", Short: "Send a new message", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error { return runEmailSend(cmd, args, false) }}
	addSendFlags(c)
	return c
}

func newEmailDraftCmd() *cobra.Command {
	c := &cobra.Command{Use: "draft", Short: "Save a draft without sending", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error { return runEmailSend(cmd, args, true) }}
	addSendFlags(c)
	return c
}

func newEmailResendCmd() *cobra.Command {
	return &cobra.Command{Use: "resend [id]", Short: "Resend a previous platform email", Args: cobra.ExactArgs(1), RunE: runEmailResend}
}

func newEmailSearchCmd() *cobra.Command {
	c := &cobra.Command{Use: "search [query...]", Aliases: []string{"find"}, Short: "Search Gmail inbox", RunE: runEmailSearch}
	c.Flags().String("q", "", "Gmail query string")
	c.Flags().Int("max", 20, "Max results")
	c.Flags().String("account", "", "Pick a linked Google account (see mm accounts)")
	return c
}

func newEmailReadCmd() *cobra.Command {
	return &cobra.Command{Use: "read [id]", Aliases: []string{"open"}, Short: "Read full message body", Args: cobra.ExactArgs(1), RunE: runEmailRead}
}

func addSendFlags(c *cobra.Command) {
	c.Flags().String("to", "", "Recipient (required)")
	c.Flags().String("subject", "", "Subject line")
	c.Flags().String("body", "", "Body (HTML or plain)")
	c.Flags().String("text", "", "Plain-text body (default: stripped from --body; with --from, used as the body when --body is empty)")
	c.Flags().String("template", "", "Template name")
	// --from routes to real Gmail (via the gateway) instead of the platform log.
	c.Flags().String("from", "", "Send/draft from this Gmail address (real Gmail, bypasses the platform log)")
	c.Flags().String("cc", "", "Comma-separated CC addresses (Gmail path only)")
	c.Flags().String("bcc", "", "Comma-separated BCC addresses (Gmail path only)")
}

// ─── Implementations ───────────────────────────────────────────────────

func runEmailList(cmd *cobra.Command, _ []string) error {
	wantJSON, _ := cmd.Root().PersistentFlags().GetBool("json")
	req := map[string]any{}
	for _, f := range []string{"status", "template", "q"} {
		v, _ := cmd.Flags().GetString(f)
		if v != "" {
			req[f] = v
		}
	}
	if limit, _ := cmd.Flags().GetInt("limit"); limit > 0 {
		req["limit"] = limit
	}

	client := http.New()
	var resp wire.HubEmailListResp
	if err := client.Hub(cmd.Context(), "email", "list", req, &resp); err != nil {
		return err
	}
	if wantJSON {
		out, _ := json.MarshalIndent(resp, "", "  ")
		fmt.Println(string(out))
		return nil
	}
	if len(resp.Rows) == 0 {
		fmt.Println("No emails match.")
		return nil
	}
	for _, r := range resp.Rows {
		template := "—"
		if r.Template != nil {
			template = *r.Template
		}
		fmt.Printf("- **`%s`** | `%s` | `%s` | To: `%s` | %s | %s\n",
			r.ID[:min(len(r.ID), 8)],
			r.Status,
			template,
			r.ToAddress,
			fmtRelative(r.CreatedAt),
			r.Subject)
	}
	if resp.NextCursor != nil && *resp.NextCursor != "" {
		fmt.Println()
		fmt.Printf("  …more. Resume with --cursor='%s' (not yet exposed in CLI; use the web UI to page deeper).\n", *resp.NextCursor)
	}
	return nil
}

func runEmailGet(cmd *cobra.Command, args []string) error {
	wantJSON, _ := cmd.Root().PersistentFlags().GetBool("json")
	client := http.New()
	var resp wire.HubEmailGetResp
	if err := client.Hub(cmd.Context(), "email", "get", map[string]any{"id": args[0]}, &resp); err != nil {
		return err
	}
	if wantJSON {
		out, _ := json.MarshalIndent(resp, "", "  ")
		fmt.Println(string(out))
		return nil
	}
	fmt.Printf("ID:        %s\n", resp.ID)
	fmt.Printf("Status:    %s\n", resp.Status)
	fmt.Printf("Template:  %s\n", strOrDash(resp.Template))
	fmt.Printf("Trigger:   %s\n", strOrDash(resp.TriggeredBy))
	fmt.Printf("To:        %s\n", resp.ToAddress)
	fmt.Printf("From:      %s\n", resp.FromAddress)
	fmt.Printf("Subject:   %s\n", resp.Subject)
	fmt.Printf("Created:   %s\n", resp.CreatedAt)
	if resp.SentAt != nil && *resp.SentAt != "" {
		fmt.Printf("Sent:      %s\n", *resp.SentAt)
	}
	if resp.FailedAt != nil && *resp.FailedAt != "" {
		fmt.Printf("Failed:    %s\n", *resp.FailedAt)
	}
	if resp.MessageID != nil && *resp.MessageID != "" {
		fmt.Printf("Message:   %s\n", *resp.MessageID)
	}
	if resp.ParentID != nil && *resp.ParentID != "" {
		fmt.Printf("Resend of: %s\n", *resp.ParentID)
	}
	if resp.UserID != nil && *resp.UserID != "" {
		fmt.Printf("User:      %s\n", *resp.UserID)
	}
	if len(resp.TemplateParams) > 0 {
		raw, _ := json.Marshal(resp.TemplateParams)
		fmt.Printf("Params:    %s\n", string(raw))
	}
	if resp.Error != nil && *resp.Error != "" {
		fmt.Println()
		fmt.Println("Error:")
		fmt.Println("  " + strings.ReplaceAll(*resp.Error, "\n", "\n  "))
	}
	fmt.Println()
	fmt.Println("--- Text body ---")
	fmt.Println(resp.BodyText)
	return nil
}

func runEmailSend(cmd *cobra.Command, _ []string, draftOnly bool) error {
	wantJSON, _ := cmd.Root().PersistentFlags().GetBool("json")
	to, _ := cmd.Flags().GetString("to")
	subject, _ := cmd.Flags().GetString("subject")
	body, _ := cmd.Flags().GetString("body")
	text, _ := cmd.Flags().GetString("text")
	template, _ := cmd.Flags().GetString("template")
	from, _ := cmd.Flags().GetString("from")

	// --from → real Gmail via the gateway, bypassing the platform email log.
	if from != "" {
		return runGmailSend(cmd, draftOnly, to, subject, body, text, from)
	}

	if to == "" || subject == "" || body == "" {
		return fmt.Errorf("Usage: mm email send --to <addr> --subject <s> --body <html> [--text <plain>] [--template <name>]\n   or: mm email send --from <gmail> --to <addr> --subject <s> --body <text>")
	}
	if text == "" {
		text = stripHTML(body)
	}

	client := http.New()
	var created wire.HubEmailCreateResp
	createReq := map[string]any{"to": to, "subject": subject, "html": body, "text": text}
	if template != "" {
		createReq["template"] = template
	}
	if err := client.Hub(cmd.Context(), "email", "create", createReq, &created); err != nil {
		return err
	}

	if draftOnly {
		if wantJSON {
			out, _ := json.MarshalIndent(map[string]string{"id": created.ID, "status": "draft"}, "", "  ")
			fmt.Println(string(out))
			return nil
		}
		fmt.Printf("✓ Draft saved: %s\n", created.ID)
		fmt.Printf("  Preview: mm email get %s\n", created.ID)
		fmt.Printf("  Send:    mm email send <re-run> or via /admin/emails/%s\n", created.ID)
		return nil
	}

	var sent wire.HubEmailSendResp
	if err := client.Hub(cmd.Context(), "email", "send", map[string]any{"id": created.ID}, &sent); err != nil {
		return err
	}
	if wantJSON {
		out, _ := json.MarshalIndent(map[string]any{"id": created.ID, "success": sent.Success, "error": sent.Error}, "", "  ")
		fmt.Println(string(out))
		return nil
	}
	if sent.Success {
		fmt.Printf("✓ Sent. Row: %s\n  Detail: mm email get %s\n", created.ID, created.ID)
		return nil
	}
	return fmt.Errorf("Created row %s but send failed: %s", created.ID, sent.Error)
}

func runEmailResend(cmd *cobra.Command, args []string) error {
	wantJSON, _ := cmd.Root().PersistentFlags().GetBool("json")
	client := http.New()
	var resp wire.HubEmailResendResp
	if err := client.Hub(cmd.Context(), "email", "resend", map[string]any{"id": args[0]}, &resp); err != nil {
		return err
	}
	if wantJSON {
		out, _ := json.MarshalIndent(resp, "", "  ")
		fmt.Println(string(out))
		return nil
	}
	if resp.Success {
		fmt.Printf("✓ Resent. New row: %s\n", resp.NewID)
		return nil
	}
	return fmt.Errorf("Resend row %s created but SMTP failed: %s", resp.NewID, resp.Error)
}

func runEmailSearch(cmd *cobra.Command, args []string) error {
	wantJSON, _ := cmd.Root().PersistentFlags().GetBool("json")
	q, _ := cmd.Flags().GetString("q")
	if q == "" && len(args) > 0 {
		q = strings.Join(args, " ")
	}
	max, _ := cmd.Flags().GetInt("max")
	account, _ := cmd.Flags().GetString("account")
	req := map[string]any{}
	if q != "" {
		req["q"] = q
	}
	if max != 20 && max > 0 {
		req["maxResults"] = max
	}
	if account != "" {
		req["accountSlug"] = account
	}
	var resp wire.HubInboxSearchResp
	if err := googleOrHub(cmd.Context(), "email", account, "search", req, &resp, func(g *google.Client) (*wire.HubInboxSearchResp, error) {
		return g.Search(cmd.Context(), q, max)
	}); err != nil {
		return err
	}
	if wantJSON {
		out, _ := json.MarshalIndent(resp, "", "  ")
		fmt.Println(string(out))
		return nil
	}
	if len(resp.Messages) == 0 {
		fmt.Println("No messages match.")
		return nil
	}
	for _, m := range resp.Messages {
		mark := " "
		if m.Unread {
			mark = "●"
		}
		when := padRight(fmtRelative(m.Date), 8)
		from := padRight(truncString(stripEmailName(m.From), 28), 28)
		subj := truncString(orFallback(m.Subject, "(no subject)"), 60)
		fmt.Printf("%s %s  %s  %s  %s\n", mark, m.ID, when, from, subj)
		if m.Snippet != "" {
			fmt.Printf("             %s\n", truncString(m.Snippet, 100))
		}
	}
	if resp.AccountSlug != nil && *resp.AccountSlug != "" {
		fmt.Printf("\n  (account: %s)\n", *resp.AccountSlug)
	}
	return nil
}

func runEmailRead(cmd *cobra.Command, args []string) error {
	wantJSON, _ := cmd.Root().PersistentFlags().GetBool("json")
	var resp wire.HubInboxReadResp
	if err := googleOrHub(cmd.Context(), "email", "", "read", map[string]any{"id": args[0]}, &resp, func(g *google.Client) (*wire.HubInboxReadResp, error) {
		return g.Read(cmd.Context(), args[0])
	}); err != nil {
		return err
	}
	if wantJSON {
		out, _ := json.MarshalIndent(resp, "", "  ")
		fmt.Println(string(out))
		return nil
	}
	fmt.Printf("From:    %s\n", resp.From)
	fmt.Printf("To:      %s\n", resp.To)
	if resp.CC != "" {
		fmt.Printf("Cc:      %s\n", resp.CC)
	}
	fmt.Printf("Date:    %s\n", resp.Date)
	fmt.Printf("Subject: %s\n", resp.Subject)
	if len(resp.Labels) > 0 {
		fmt.Printf("Labels:  %s\n", strings.Join(resp.Labels, ", "))
	}
	fmt.Println()
	body := resp.Body
	if body == "" {
		body = resp.Snippet
	}
	if body == "" {
		body = "(empty)"
	}
	fmt.Println(body)
	return nil
}

// ─── Helpers ───────────────────────────────────────────────────────────

var (
	stripTagRe   = regexp.MustCompile(`<[^>]+>`)
	stripStyleRe = regexp.MustCompile(`(?is)<style[^>]*>.*?</style>`)
	stripScript  = regexp.MustCompile(`(?is)<script[^>]*>.*?</script>`)
	collapseWs   = regexp.MustCompile(`\s+`)
)

func stripHTML(s string) string {
	s = stripStyleRe.ReplaceAllString(s, "")
	s = stripScript.ReplaceAllString(s, "")
	s = stripTagRe.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "&nbsp;", " ")
	s = strings.ReplaceAll(s, "&amp;", "&")
	s = strings.ReplaceAll(s, "&lt;", "<")
	s = strings.ReplaceAll(s, "&gt;", ">")
	s = strings.ReplaceAll(s, "&quot;", "\"")
	s = collapseWs.ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}

var emailNameRe = regexp.MustCompile(`^(.+?)\s*<.+>$`)

func stripEmailName(s string) string {
	if m := emailNameRe.FindStringSubmatch(s); m != nil {
		return strings.Trim(m[1], `"`)
	}
	return s
}

func truncString(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max-1] + "…"
}

func orFallback(s, fb string) string {
	if s == "" {
		return fb
	}
	return s
}

func strOrDash(p *string) string {
	if p == nil || *p == "" {
		return "—"
	}
	return *p
}

func fmtRelative(iso string) string {
	t, err := time.Parse(time.RFC3339, iso)
	if err != nil {
		// Try a few alternative formats Gmail sometimes emits.
		for _, layout := range []string{
			"2006-01-02T15:04:05.000Z",
			"2006-01-02 15:04:05",
		} {
			if t2, err2 := time.Parse(layout, iso); err2 == nil {
				t = t2
				err = nil
				break
			}
		}
		if err != nil {
			return iso
		}
	}
	if s, ok := fmtFutureDate(t); ok {
		return s
	}
	diff := time.Since(t)
	switch {
	case diff < time.Minute:
		return "just now"
	case diff < time.Hour:
		return fmt.Sprintf("%dm ago", int(diff.Minutes()+0.5))
	case diff < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(diff.Hours()+0.5))
	case diff < 7*24*time.Hour:
		return fmt.Sprintf("%dd ago", int(diff.Hours()/24+0.5))
	}
	return t.Format("2006-01-02")
}

// ─── Attachments ───────────────────────────────────────────────────────

func newEmailAttachmentsCmd() *cobra.Command {
	c := &cobra.Command{
		Use:     "attachments <gmail-message-id>",
		Aliases: []string{"atts"},
		Short:   "List the attachments on a Gmail message",
		Long: "List every part of a Gmail message that carries a filename.\n\n" +
			"Message IDs come from `mm email search`. Parts marked (inline) are\n" +
			"usually embedded images (signatures, logos) rather than real files.\n" +
			"Each part's `part:` value is the handle for `mm email download --part`.",
		Args: cobra.ExactArgs(1),
		RunE: runEmailAttachments,
	}
	c.Flags().String("account", "", "Pick a linked Google account (see mm accounts)")
	return c
}

func newEmailDownloadCmd() *cobra.Command {
	c := &cobra.Command{
		Use:     "download <gmail-message-id>",
		Aliases: []string{"save"},
		Short:   "Save a Gmail message's attachment(s) to disk",
		Long: "Save attachments from a Gmail message.\n\n" +
			"With one attachment on the message, no flag is needed. With several,\n" +
			"pass --all, or pick one with --part (the bracketed part id shown by\n" +
			"`mm email attachments`, e.g. 1 or 0.2) or --name (a filename substring).\n" +
			"Files land in --out (default: the current directory) under their own\n" +
			"filenames; an existing file is never overwritten — the new copy gets a\n" +
			"-1, -2… suffix. Prints the saved paths, never the contents.",
		Args: cobra.ExactArgs(1),
		RunE: runEmailDownload,
	}
	c.Flags().String("part", "", "Download just this MIME part id (see `mm email attachments`)")
	c.Flags().String("name", "", "Download the attachment whose filename contains this")
	c.Flags().Bool("all", false, "Download every attachment on the message")
	c.Flags().Bool("include-inline", false, "Include inline parts (embedded images) too")
	c.Flags().String("out", ".", "Directory to write into")
	c.Flags().String("account", "", "Pick a linked Google account (see mm accounts)")
	return c
}

func fetchAttachmentList(cmd *cobra.Command, id string) (wire.HubInboxAttachmentsResp, error) {
	account, _ := cmd.Flags().GetString("account")
	req := map[string]any{"id": id}
	if account != "" {
		req["accountSlug"] = account
	}
	var resp wire.HubInboxAttachmentsResp
	err := googleOrHub(cmd.Context(), "email", account, "attachments", req, &resp, func(g *google.Client) (*wire.HubInboxAttachmentsResp, error) {
		return g.Attachments(cmd.Context(), id)
	})
	return resp, err
}

func runEmailAttachments(cmd *cobra.Command, args []string) error {
	wantJSON, _ := cmd.Root().PersistentFlags().GetBool("json")
	resp, err := fetchAttachmentList(cmd, args[0])
	if err != nil {
		return err
	}
	if wantJSON {
		out, _ := json.MarshalIndent(resp, "", "  ")
		fmt.Println(string(out))
		return nil
	}
	if len(resp.Attachments) == 0 {
		fmt.Println("No attachments on this message.")
		return nil
	}
	if resp.Subject != "" {
		fmt.Printf("%s\n\n", resp.Subject)
	}
	for _, a := range resp.Attachments {
		marker := ""
		if a.Inline {
			marker = "  (inline)"
		}
		fmt.Printf("%-6s  %-40s  %-28s  %8s%s\n",
			"["+a.PartID+"]", truncString(a.Filename, 40), truncString(a.MimeType, 28),
			humanBytes(a.Size), marker)
	}
	fmt.Printf("\n  mm email download %s --all\n", resp.ID)
	fmt.Printf("  mm email download %s --part %s\n", resp.ID, resp.Attachments[0].PartID)
	return nil
}

func runEmailDownload(cmd *cobra.Command, args []string) error {
	wantJSON, _ := cmd.Root().PersistentFlags().GetBool("json")
	msgID := args[0]
	var sel attachmentSelector
	sel.part, _ = cmd.Flags().GetString("part")
	sel.name, _ = cmd.Flags().GetString("name")
	sel.all, _ = cmd.Flags().GetBool("all")
	sel.includeInline, _ = cmd.Flags().GetBool("include-inline")
	outDir, _ := cmd.Flags().GetString("out")
	account, _ := cmd.Flags().GetString("account")

	listing, err := fetchAttachmentList(cmd, msgID)
	if err != nil {
		return err
	}

	wanted, err := pickAttachments(listing.Attachments, sel, msgID)
	if err != nil {
		return err
	}

	if outDir == "" {
		outDir = "."
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return fmt.Errorf("cannot create %s: %w", outDir, err)
	}

	type saved struct {
		Path     string `json:"path"`
		PartID   string `json:"partId"`
		Filename string `json:"filename"`
		MimeType string `json:"mimeType"`
		Size     int    `json:"size"`
	}
	var results []saved

	for _, a := range wanted {
		// partId, not attachmentId: Gmail mints a fresh attachmentId on every
		// read, so the one in this listing is already stale. The hub re-reads
		// the message and uses that read's id.
		req := map[string]any{"id": msgID, "partId": a.PartID}
		if account != "" {
			req["accountSlug"] = account
		}
		var resp wire.HubInboxAttachmentResp
		if err := googleOrHub(cmd.Context(), "email", account, "attachment", req, &resp, func(g *google.Client) (*wire.HubInboxAttachmentResp, error) {
			return g.Attachment(cmd.Context(), msgID, a.PartID)
		}); err != nil {
			return fmt.Errorf("%s: %w", a.Filename, err)
		}
		raw, err := decodeBase64URL(resp.Data)
		if err != nil {
			return fmt.Errorf("%s: %w", a.Filename, err)
		}
		name := safeFilename(orFallback(resp.Filename, a.Filename), a.PartID)
		path, err := uniquePath(filepath.Join(outDir, name))
		if err != nil {
			return err
		}
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			return fmt.Errorf("cannot write %s: %w", path, err)
		}
		results = append(results, saved{
			Path: path, PartID: a.PartID, Filename: name,
			MimeType: resp.MimeType, Size: len(raw),
		})
	}

	if wantJSON {
		out, _ := json.MarshalIndent(map[string]any{"id": msgID, "saved": results}, "", "  ")
		fmt.Println(string(out))
		return nil
	}
	for _, r := range results {
		fmt.Printf("✓ %s  (%s, %s)\n", r.Path, r.MimeType, humanBytes(int64(r.Size)))
	}
	return nil
}

// attachmentSelector is how the download flags name the parts to fetch.
// Zero value means "the message's one real attachment, if it has exactly one".
type attachmentSelector struct {
	part          string // exact MIME partId
	name          string // filename substring, case-insensitive
	all           bool
	includeInline bool
}

// pickAttachments resolves the selector to the set to fetch. An explicit
// --part or --name reaches inline parts too, since asking for one by name is
// unambiguous. With no selector it takes the sole real attachment, and with
// several it refuses and lists them rather than dumping the lot unasked.
func pickAttachments(
	list []wire.HubInboxAttachment, sel attachmentSelector, msgID string,
) ([]wire.HubInboxAttachment, error) {
	if len(list) == 0 {
		return nil, fmt.Errorf("message %s has no attachments", msgID)
	}
	if sel.part != "" && sel.name != "" {
		return nil, fmt.Errorf("pass --part or --name, not both")
	}

	if sel.part != "" {
		for _, a := range list {
			if a.PartID == sel.part {
				return []wire.HubInboxAttachment{a}, nil
			}
		}
		return nil, fmt.Errorf("no part %s on message %s (see: mm email attachments %s)", sel.part, msgID, msgID)
	}

	if sel.name != "" {
		var hits []wire.HubInboxAttachment
		needle := strings.ToLower(sel.name)
		for _, a := range list {
			if strings.Contains(strings.ToLower(a.Filename), needle) {
				hits = append(hits, a)
			}
		}
		switch len(hits) {
		case 1:
			return hits, nil
		case 0:
			return nil, fmt.Errorf("no attachment on message %s matches %q (see: mm email attachments %s)", msgID, sel.name, msgID)
		default:
			return nil, fmt.Errorf("%q matches %d attachments on message %s (%s) — narrow it, or use --part",
				sel.name, len(hits), msgID, strings.Join(filenames(hits), ", "))
		}
	}

	var candidates []wire.HubInboxAttachment
	for _, a := range list {
		if a.Inline && !sel.includeInline {
			continue
		}
		candidates = append(candidates, a)
	}
	if len(candidates) == 0 {
		return nil, fmt.Errorf("message %s has only inline parts; pass --include-inline to save them", msgID)
	}
	if sel.all || len(candidates) == 1 {
		return candidates, nil
	}
	return nil, fmt.Errorf("message %s has %d attachments (%s) — pass --all, or pick one with --part or --name (see: mm email attachments %s)",
		msgID, len(candidates), strings.Join(filenames(candidates), ", "), msgID)
}

func filenames(list []wire.HubInboxAttachment) []string {
	out := make([]string, 0, len(list))
	for _, a := range list {
		out = append(out, a.Filename)
	}
	return out
}

// decodeBase64URL accepts Gmail's unpadded base64url and, defensively,
// the padded and standard-alphabet variants.
func decodeBase64URL(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, fmt.Errorf("empty attachment body")
	}
	for _, enc := range []*base64.Encoding{
		base64.RawURLEncoding, base64.URLEncoding, base64.RawStdEncoding, base64.StdEncoding,
	} {
		if b, err := enc.DecodeString(s); err == nil {
			return b, nil
		}
	}
	return nil, fmt.Errorf("attachment body is not valid base64")
}

var unsafeNameRe = regexp.MustCompile(`[^\w.\-+ ()\[\]]+`)

// safeFilename reduces a mail-supplied filename to a plain basename —
// the sender chose it, so it can contain separators, dot-dot, or control
// characters. Falls back to the part ID when nothing survives.
func safeFilename(name, partID string) string {
	name = filepath.Base(strings.ReplaceAll(strings.TrimSpace(name), "\\", "/"))
	name = unsafeNameRe.ReplaceAllString(name, "_")
	name = strings.Trim(name, " .")
	if name == "" || name == "_" {
		suffix := partID
		if len(suffix) > 12 {
			suffix = suffix[:12]
		}
		if suffix == "" {
			suffix = "part"
		}
		return "attachment-" + suffix
	}
	return truncString(name, 120)
}

// uniquePath never clobbers: foo.pdf → foo-1.pdf → foo-2.pdf …
func uniquePath(path string) (string, error) {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return path, nil
	}
	ext := filepath.Ext(path)
	stem := strings.TrimSuffix(path, ext)
	for i := 1; i < 1000; i++ {
		candidate := fmt.Sprintf("%s-%d%s", stem, i, ext)
		if _, err := os.Stat(candidate); os.IsNotExist(err) {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("cannot find a free filename near %s", path)
}

func humanBytes(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%dB", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1fKB", float64(n)/1024)
	}
	return fmt.Sprintf("%.1fMB", float64(n)/(1024*1024))
}
