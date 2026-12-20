package cmd

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"mm-cli/internal/google"
	"mm-cli/internal/wire"
)

// NewDriveCmd builds the `mm drive` tree.
func NewDriveCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "drive", Short: "Google Drive — list, read, doc-from-markdown, copy, rename/move, trash"}
	cmd.AddCommand(newDriveListCmd(), newDriveReadCmd(), newDriveGetCmd(), newDriveDownloadCmd(),
		newDriveDocCmd(), newDriveMoveCmd(), newDriveCopyCmd(), newDriveRemoveCmd(), newDriveReplaceCmd(), newDriveUploadCmd())
	return cmd
}

func newDriveReadCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "read [id|url]",
		Short: "Read (export) a Google Doc/Sheet/Slide as text",
		Long: "Export a Google-native file's body to text and print it (or write it with --out).\n" +
			"Accepts a bare file id or a pasted Docs/Sheets/Slides URL.\n\n" +
			"Formats: txt (default), html and pdf. md is accepted but the current gateway\n" +
			"export path returns 503 for text/markdown — use txt for now. pdf comes back\n" +
			"base64 and must be written with --out rather than printed.",
		Args: cobra.ExactArgs(1),
		RunE: runDriveRead,
	}
	c.Flags().String("as", "txt", "Export format: txt|html|pdf|md (pdf needs --out)")
	c.Flags().String("out", "", "Write to this path instead of stdout")
	c.Flags().String("account", "", "Pick a linked Google account (see mm accounts)")
	return c
}

func newDriveGetCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "get [id|url]",
		Short: "Show file metadata (name, type, size, parents)",
		Args:  cobra.ExactArgs(1),
		RunE:  runDriveGet,
	}
	c.Flags().String("account", "", "Pick a linked Google account (see mm accounts)")
	return c
}

func newDriveDownloadCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "download [id|url]",
		Short: "Download a non-Google file's raw content (PDF, .md, .csv …)",
		Args:  cobra.ExactArgs(1),
		RunE:  runDriveDownload,
	}
	c.Flags().String("out", "", "Write to this path instead of stdout")
	c.Flags().String("account", "", "Pick a linked Google account (see mm accounts)")
	return c
}

func newDriveListCmd() *cobra.Command {
	c := &cobra.Command{Use: "ls", Aliases: []string{"list"}, Short: "List files (filter with --q)", Args: cobra.NoArgs, RunE: runDriveList}
	c.Flags().String("q", "", "Drive search query")
	c.Flags().Int("max", 20, "Max results")
	c.Flags().String("account", "", "Pick a linked Google account (see mm accounts)")
	return c
}

func newDriveDocCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "doc [name]",
		Short: "Create a Google Doc from a markdown file (or stdin)",
		Args:  cobra.MinimumNArgs(1),
		RunE:  runDriveDoc,
	}
	c.Flags().String("file", "", "Path to markdown file (or pipe via stdin)")
	c.Flags().String("text", "", "Inline content")
	c.Flags().String("mime", "text/markdown", "Source mime: text/markdown|text/plain|text/html")
	c.Flags().String("folder", "", "Target folder id")
	c.Flags().String("account", "", "Pick a linked Google account (see mm accounts)")
	return c
}

func newDriveMoveCmd() *cobra.Command {
	c := &cobra.Command{
		Use:     "mv [id]",
		Aliases: []string{"rename", "move"},
		Short:   "Rename and/or move a file",
		Args:    cobra.ExactArgs(1),
		RunE:    runDriveMove,
	}
	c.Flags().String("name", "", "New name")
	c.Flags().String("parent", "", "Add a parent (move into)")
	c.Flags().String("unparent", "", "Remove a parent (move out of)")
	c.Flags().String("account", "", "Pick a linked Google account (see mm accounts)")
	return c
}

func newDriveCopyCmd() *cobra.Command {
	c := &cobra.Command{
		Use:     "cp [id|url]",
		Aliases: []string{"copy"},
		Short:   "Copy a file, optionally renaming it and placing it in a folder",
		Long: "Copy a file server-side.\n\n" +
			"Unlike building a new doc from exported HTML, a copy keeps page setup,\n" +
			"image positioning and styles exactly, because nothing is re-interpreted.\n" +
			"This is the way to work from a template document.",
		Args: cobra.ExactArgs(1),
		RunE: runDriveCopy,
	}
	c.Flags().String("name", "", "Name for the copy (default: Drive's \"Copy of …\")")
	c.Flags().String("folder", "", "Put the copy in this folder id")
	c.Flags().String("account", "", "Pick a linked Google account (see mm accounts)")
	return c
}

func newDriveRemoveCmd() *cobra.Command {
	c := &cobra.Command{
		Use:     "rm [id|url]",
		Aliases: []string{"trash"},
		Short:   "Move a file to Trash (or restore it with --restore)",
		Long: "Move a file to the owner's Trash.\n\n" +
			"This is reversible: Drive keeps trashed files for 30 days and\n" +
			"`mm drive rm <id> --restore` puts one back. Nothing here deletes\n" +
			"permanently - empty the Trash in Drive for that.",
		Args: cobra.ExactArgs(1),
		RunE: runDriveRemove,
	}
	c.Flags().Bool("restore", false, "Restore from Trash instead of trashing")
	c.Flags().String("account", "", "Pick a linked Google account (see mm accounts)")
	return c
}

// Drive takes the bytes as multipart, but the hub RPC is JSON, so the file is
// base64'd on the way through. That inflates it by a third — hence a limit
// well below the hub's, to catch a mistaken upload before it is encoded.
const maxUploadBytes = 25 * 1024 * 1024

func newDriveUploadCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "upload [path]",
		Short: "Upload a local file to Drive",
		Long: "Upload a local file to Drive.\n\n" +
			"Keeps the file as-is — use `mm drive doc` instead to convert markdown\n" +
			"or HTML into a native Google Doc.",
		Args: cobra.ExactArgs(1),
		RunE: runDriveUpload,
	}
	c.Flags().String("name", "", "Name in Drive (default: the file's own name)")
	c.Flags().String("folder", "", "Put it in this folder id")
	c.Flags().String("mime", "", "Content type (default: guessed from the extension)")
	c.Flags().String("account", "", "Pick a linked Google account (see mm accounts)")
	return c
}

// parents is the folder a request names, if any.
func parents(req map[string]any) []string {
	p, _ := req["parents"].([]string)
	return p
}

func runDriveUpload(cmd *cobra.Command, args []string) error {
	path := args[0]
	name, _ := cmd.Flags().GetString("name")
	folder, _ := cmd.Flags().GetString("folder")
	mimeFlag, _ := cmd.Flags().GetString("mime")
	account, _ := cmd.Flags().GetString("account")
	wantJSON, _ := cmd.Root().PersistentFlags().GetBool("json")

	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("Couldn't read %s: %w", path, err)
	}
	if info.IsDir() {
		return fmt.Errorf("%s is a directory; upload a single file", path)
	}
	if info.Size() > maxUploadBytes {
		return fmt.Errorf("%s is %dMB; the limit is %dMB", path, info.Size()/1024/1024, maxUploadBytes/1024/1024)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("Couldn't read %s: %w", path, err)
	}

	if name = strings.TrimSpace(name); name == "" {
		name = filepath.Base(path)
	}
	contentType := strings.TrimSpace(mimeFlag)
	if contentType == "" {
		contentType = mime.TypeByExtension(filepath.Ext(path))
		if contentType == "" {
			contentType = "application/octet-stream"
		}
	}

	req := map[string]any{
		"filename":      name,
		"contentBase64": base64.StdEncoding.EncodeToString(b),
		"mimeType":      contentType,
	}
	if folder = strings.TrimSpace(folder); folder != "" {
		req["parents"] = []string{driveFileID(folder)}
	}
	if account != "" {
		req["accountSlug"] = account
	}
	var resp wire.HubDriveUploadResp
	if err := googleOrHub(cmd.Context(), "drive", account, "upload", req, &resp, func(c *google.Client) (*wire.HubDriveUploadResp, error) {
		return c.Upload(cmd.Context(), name, contentType, b, parents(req))
	}); err != nil {
		return err
	}
	if wantJSON {
		out, _ := json.MarshalIndent(resp, "", "  ")
		fmt.Println(string(out))
		return nil
	}
	fmt.Printf("✓ Uploaded %s (%s)\n", resp.Name, resp.MimeType)
	if resp.WebViewLink != nil && *resp.WebViewLink != "" {
		fmt.Printf("  %s\n", *resp.WebViewLink)
	}
	return nil
}

func newDriveReplaceCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "replace [id|url]",
		Short: "Replace literal strings inside a Google Doc",
		Long: "Substitute text throughout an existing Doc, in place.\n\n" +
			"Pairs with `mm drive cp`: copy a template, then swap the fields. The\n" +
			"formatting survives because nothing is rebuilt.\n\n" +
			"Pass --set 'find=replace' once per substitution, or --json-file with a\n" +
			"[{\"find\":..,\"replace\":..}] array when the values contain '='.\n\n" +
			"Exits non-zero if any find matched nothing, so a template that has\n" +
			"drifted fails loudly instead of leaving stale values in the copy.",
		Args: cobra.ExactArgs(1),
		RunE: runDriveReplace,
	}
	c.Flags().StringArray("set", nil, "find=replace (repeatable)")
	c.Flags().String("json-file", "", "Path to a JSON array of {find, replace}")
	c.Flags().String("account", "", "Pick a linked Google account (see mm accounts)")
	return c
}

func runDriveReplace(cmd *cobra.Command, args []string) error {
	id := driveFileID(args[0])
	sets, _ := cmd.Flags().GetStringArray("set")
	jsonFile, _ := cmd.Flags().GetString("json-file")
	account, _ := cmd.Flags().GetString("account")
	wantJSON, _ := cmd.Root().PersistentFlags().GetBool("json")

	type repl struct {
		Find    string `json:"find"`
		Replace string `json:"replace"`
	}
	var items []repl

	if jsonFile != "" {
		b, err := os.ReadFile(jsonFile)
		if err != nil {
			return fmt.Errorf("Couldn't read --json-file %s: %w", jsonFile, err)
		}
		if err := json.Unmarshal(b, &items); err != nil {
			return fmt.Errorf("Couldn't parse %s: %w", jsonFile, err)
		}
	}
	for _, kv := range sets {
		// SplitN so only the first '=' separates; replacements may contain more.
		parts := strings.SplitN(kv, "=", 2)
		if len(parts) != 2 || parts[0] == "" {
			return fmt.Errorf("--set %q must be find=replace with a non-empty find", kv)
		}
		items = append(items, repl{Find: parts[0], Replace: parts[1]})
	}
	if len(items) == 0 {
		return fmt.Errorf("Nothing to replace. Pass --set find=replace or --json-file PATH.")
	}

	req := map[string]any{"documentId": id, "replacements": items}
	pairs := make([][2]string, len(items))
	for i, r := range items {
		pairs[i] = [2]string{r.Find, r.Replace}
	}
	if account != "" {
		req["accountSlug"] = account
	}
	var resp wire.HubDriveReplaceTextResp
	if err := googleOrHub(cmd.Context(), "drive", account, "replaceText", req, &resp, func(c *google.Client) (*wire.HubDriveReplaceTextResp, error) {
		return c.ReplaceText(cmd.Context(), id, pairs)
	}); err != nil {
		return err
	}
	if wantJSON {
		out, _ := json.MarshalIndent(resp, "", "  ")
		fmt.Println(string(out))
		return nil
	}

	missed := 0
	for _, r := range resp.Replacements {
		if r.OccurrencesChanged == 0 {
			missed++
			fmt.Fprintf(os.Stderr, "  ✗ %q matched nothing\n", r.Find)
			continue
		}
		fmt.Printf("  ✓ %q → %d occurrence(s)\n", r.Find, r.OccurrencesChanged)
	}
	if missed > 0 {
		return fmt.Errorf("%d of %d replacements matched nothing — the document still has its original values there", missed, len(resp.Replacements))
	}
	return nil
}

func runDriveCopy(cmd *cobra.Command, args []string) error {
	id := driveFileID(args[0])
	name, _ := cmd.Flags().GetString("name")
	folder, _ := cmd.Flags().GetString("folder")
	account, _ := cmd.Flags().GetString("account")
	wantJSON, _ := cmd.Root().PersistentFlags().GetBool("json")

	req := map[string]any{"fileId": id}
	if name = strings.TrimSpace(name); name != "" {
		req["name"] = name
	}
	if folder = strings.TrimSpace(folder); folder != "" {
		req["parents"] = []string{driveFileID(folder)}
	}
	if account != "" {
		req["accountSlug"] = account
	}
	var resp wire.HubDriveCopyResp
	if err := googleOrHub(cmd.Context(), "drive", account, "copy", req, &resp, func(c *google.Client) (*wire.HubDriveCopyResp, error) {
		return c.CopyFile(cmd.Context(), id, name, parents(req))
	}); err != nil {
		return err
	}
	if wantJSON {
		out, _ := json.MarshalIndent(resp, "", "  ")
		fmt.Println(string(out))
		return nil
	}
	fmt.Printf("✓ Copied to: %s\n", resp.Name)
	if resp.WebViewLink != nil && *resp.WebViewLink != "" {
		fmt.Printf("  %s\n", *resp.WebViewLink)
	}
	return nil
}

func runDriveRemove(cmd *cobra.Command, args []string) error {
	id := driveFileID(args[0])
	restore, _ := cmd.Flags().GetBool("restore")
	account, _ := cmd.Flags().GetString("account")
	wantJSON, _ := cmd.Root().PersistentFlags().GetBool("json")

	trashed := !restore
	req := map[string]any{"fileId": id, "trashed": trashed}
	if account != "" {
		req["accountSlug"] = account
	}
	var resp wire.HubDriveUpdateResp
	if err := googleOrHub(cmd.Context(), "drive", account, "update", req, &resp, func(c *google.Client) (*wire.HubDriveUpdateResp, error) {
		return c.UpdateFile(cmd.Context(), id, google.FileChange{Trashed: &trashed})
	}); err != nil {
		return err
	}
	if wantJSON {
		out, _ := json.MarshalIndent(resp, "", "  ")
		fmt.Println(string(out))
		return nil
	}
	if restore {
		fmt.Printf("✓ Restored from Trash: %s\n", resp.Name)
	} else {
		fmt.Printf("✓ Moved to Trash: %s\n", resp.Name)
	}
	return nil
}

// driveListRequest always sends max, the default included: left out, the hub
// applies its own default (25), not the 20 the flag's help promises.
func driveListRequest(q string, max int, account string) map[string]any {
	req := map[string]any{}
	if q != "" {
		req["q"] = q
	}
	if max > 0 {
		req["max"] = max
	}
	if account != "" {
		req["accountSlug"] = account
	}
	return req
}

func runDriveList(cmd *cobra.Command, _ []string) error {
	q, _ := cmd.Flags().GetString("q")
	max, _ := cmd.Flags().GetInt("max")
	account, _ := cmd.Flags().GetString("account")
	wantJSON, _ := cmd.Root().PersistentFlags().GetBool("json")
	req := driveListRequest(q, max, account)
	var resp wire.HubDriveListResp
	if err := googleOrHub(cmd.Context(), "drive", account, "list", req, &resp, func(c *google.Client) (*wire.HubDriveListResp, error) {
		return c.Files(cmd.Context(), q, max)
	}); err != nil {
		return err
	}
	if wantJSON {
		out, _ := json.MarshalIndent(resp, "", "  ")
		fmt.Println(string(out))
		return nil
	}
	if len(resp.Files) == 0 {
		fmt.Println("No files match.")
		return nil
	}
	for _, f := range resp.Files {
		when := fmtWhen(f.ModifiedTime)
		kind := mimeLabel(f.MimeType)
		link := f.WebViewLink
		if link != "" {
			fmt.Printf("- **%s** | `%s` | [%s](%s)\n", when, kind, f.Name, link)
		} else {
			fmt.Printf("- **%s** | `%s` | %s\n", when, kind, f.Name)
		}
	}
	return nil
}

func runDriveDoc(cmd *cobra.Command, args []string) error {
	name := strings.TrimSpace(strings.Join(args, " "))
	if name == "" {
		return fmt.Errorf("name is required")
	}
	file, _ := cmd.Flags().GetString("file")
	text, _ := cmd.Flags().GetString("text")
	mime, _ := cmd.Flags().GetString("mime")
	folder, _ := cmd.Flags().GetString("folder")
	account, _ := cmd.Flags().GetString("account")
	wantJSON, _ := cmd.Root().PersistentFlags().GetBool("json")

	var content string
	switch {
	case file != "":
		b, err := os.ReadFile(file)
		if err != nil {
			return fmt.Errorf("Couldn't read --file %s: %w", file, err)
		}
		content = string(b)
	case text != "":
		content = text
	default:
		// Try stdin.
		fi, _ := os.Stdin.Stat()
		if (fi.Mode() & os.ModeCharDevice) == 0 {
			b, err := io.ReadAll(os.Stdin)
			if err != nil {
				return err
			}
			content = string(b)
		} else {
			return fmt.Errorf("No content. Pass --file PATH, --text \"...\", or pipe markdown via stdin.")
		}
	}

	req := map[string]any{
		"name":       name,
		"content":    content,
		"sourceMime": mime,
	}
	// The hub takes `parents`; without this the doc silently lands in My Drive
	// root while the command still reports success.
	if folder = strings.TrimSpace(folder); folder != "" {
		req["parents"] = []string{driveFileID(folder)}
	}
	if account != "" {
		req["accountSlug"] = account
	}
	var resp wire.HubDriveCreateDocResp
	if err := googleOrHub(cmd.Context(), "drive", account, "createDoc", req, &resp, func(c *google.Client) (*wire.HubDriveCreateDocResp, error) {
		return c.CreateDoc(cmd.Context(), name, mime, content, parents(req))
	}); err != nil {
		return err
	}
	if wantJSON {
		out, _ := json.MarshalIndent(resp, "", "  ")
		fmt.Println(string(out))
		return nil
	}
	fmt.Printf("✓ Created Google Doc: %s\n", resp.Name)
	if resp.WebViewLink != nil && *resp.WebViewLink != "" {
		fmt.Printf("  %s\n", *resp.WebViewLink)
	}
	return nil
}

func runDriveRead(cmd *cobra.Command, args []string) error {
	id := driveFileID(args[0])
	asFlag, _ := cmd.Flags().GetString("as")
	outPath, _ := cmd.Flags().GetString("out")
	account, _ := cmd.Flags().GetString("account")
	wantJSON, _ := cmd.Root().PersistentFlags().GetBool("json")

	mime, err := mimeForAs(asFlag)
	if err != nil {
		return err
	}
	req := map[string]any{"fileId": id, "mimeType": mime}
	if account != "" {
		req["accountSlug"] = account
	}
	var resp wire.HubDriveExportResp
	if err := googleOrHub(cmd.Context(), "drive", account, "export", req, &resp, func(c *google.Client) (*wire.HubDriveExportResp, error) {
		return c.Export(cmd.Context(), id, mime)
	}); err != nil {
		return err
	}
	if wantJSON {
		out, _ := json.MarshalIndent(resp, "", "  ")
		fmt.Println(string(out))
		return nil
	}
	body, err := decodeBody(resp.Content, resp.Encoding)
	if err != nil {
		return err
	}
	if outPath != "" {
		if err := os.WriteFile(outPath, body, 0o644); err != nil {
			return fmt.Errorf("Couldn't write %s: %w", outPath, err)
		}
		fmt.Fprintf(os.Stderr, "✓ Wrote %s (%s, %d bytes)\n", outPath, resp.MimeType, len(body))
		return nil
	}
	if resp.Encoding == "base64" {
		return fmt.Errorf("%s is binary — pass --out PATH to write it to a file", resp.MimeType)
	}
	fmt.Print(resp.Content)
	return nil
}

func runDriveGet(cmd *cobra.Command, args []string) error {
	id := driveFileID(args[0])
	account, _ := cmd.Flags().GetString("account")
	wantJSON, _ := cmd.Root().PersistentFlags().GetBool("json")

	req := map[string]any{
		"fileId": id,
		"fields": "id,name,mimeType,modifiedTime,webViewLink,parents,size",
	}
	if account != "" {
		req["accountSlug"] = account
	}
	var resp wire.HubDriveGetResp
	if err := googleOrHub(cmd.Context(), "drive", account, "get", req, &resp, func(c *google.Client) (*wire.HubDriveGetResp, error) {
		return c.File(cmd.Context(), id)
	}); err != nil {
		return err
	}
	if wantJSON {
		out, _ := json.MarshalIndent(resp, "", "  ")
		fmt.Println(string(out))
		return nil
	}
	fmt.Printf("%s\n", resp.Name)
	fmt.Printf("  type:     %s\n", mimeLabel(resp.MimeType))
	if resp.Size != "" {
		fmt.Printf("  size:     %s\n", resp.Size)
	}
	if resp.ModifiedTime != "" {
		fmt.Printf("  modified: %s\n", fmtWhen(resp.ModifiedTime))
	}
	if resp.WebViewLink != "" {
		fmt.Printf("  link:     %s\n", resp.WebViewLink)
	}
	if len(resp.Parents) > 0 {
		fmt.Printf("  parents:  %s\n", strings.Join(resp.Parents, ", "))
	}
	return nil
}

func runDriveDownload(cmd *cobra.Command, args []string) error {
	id := driveFileID(args[0])
	outPath, _ := cmd.Flags().GetString("out")
	account, _ := cmd.Flags().GetString("account")
	wantJSON, _ := cmd.Root().PersistentFlags().GetBool("json")

	req := map[string]any{"fileId": id}
	if account != "" {
		req["accountSlug"] = account
	}
	var resp wire.HubDriveDownloadResp
	if err := googleOrHub(cmd.Context(), "drive", account, "download", req, &resp, func(c *google.Client) (*wire.HubDriveDownloadResp, error) {
		return c.Download(cmd.Context(), id)
	}); err != nil {
		return err
	}
	if wantJSON {
		out, _ := json.MarshalIndent(resp, "", "  ")
		fmt.Println(string(out))
		return nil
	}
	body, err := decodeBody(resp.Content, resp.Encoding)
	if err != nil {
		return err
	}
	if outPath != "" {
		if err := os.WriteFile(outPath, body, 0o644); err != nil {
			return fmt.Errorf("Couldn't write %s: %w", outPath, err)
		}
		fmt.Fprintf(os.Stderr, "✓ Wrote %s (%d bytes)\n", outPath, len(body))
		return nil
	}
	if resp.Encoding == "base64" {
		return fmt.Errorf("%s is binary — pass --out PATH to write it to a file", resp.MimeType)
	}
	fmt.Print(resp.Content)
	return nil
}

func runDriveMove(cmd *cobra.Command, args []string) error {
	id := args[0]
	name, _ := cmd.Flags().GetString("name")
	parent, _ := cmd.Flags().GetString("parent")
	unparent, _ := cmd.Flags().GetString("unparent")
	account, _ := cmd.Flags().GetString("account")
	wantJSON, _ := cmd.Root().PersistentFlags().GetBool("json")

	req := map[string]any{"fileId": id}
	change := google.FileChange{Name: name}
	if name != "" {
		req["name"] = name
	}
	if parent != "" {
		change.Into = []string{parent}
		req["addParents"] = change.Into
	}
	if unparent != "" {
		change.Out = []string{unparent}
		req["removeParents"] = change.Out
	}
	if account != "" {
		req["accountSlug"] = account
	}
	if name == "" && parent == "" && unparent == "" {
		return fmt.Errorf("Nothing to do — pass at least one of --name, --parent, --unparent.")
	}

	var resp wire.HubDriveUpdateResp
	if err := googleOrHub(cmd.Context(), "drive", account, "update", req, &resp, func(c *google.Client) (*wire.HubDriveUpdateResp, error) {
		return c.UpdateFile(cmd.Context(), id, change)
	}); err != nil {
		return err
	}
	if wantJSON {
		out, _ := json.MarshalIndent(resp, "", "  ")
		fmt.Println(string(out))
		return nil
	}
	fmt.Printf("✓ %s\n", resp.Name)
	if resp.WebViewLink != nil && *resp.WebViewLink != "" {
		fmt.Printf("  %s\n", *resp.WebViewLink)
	}
	return nil
}

// clockSkewAllowance is how far ahead a timestamp can be and still read as
// "just now": ordinary drift between our clock and whoever stamped it.
const clockSkewAllowance = 5 * time.Minute

// fmtFutureDate reports a timestamp that is really in the future. Google's
// dates are set by whoever wrote the file or the mail, so they can be years
// ahead, and a relative label would make them look like the newest thing there.
func fmtFutureDate(t time.Time) (string, bool) {
	if time.Until(t) <= clockSkewAllowance {
		return "", false
	}
	return t.Format("2006-01-02") + " (future date)", true
}

func fmtWhen(iso string) string {
	if iso == "" {
		return "—"
	}
	t, err := time.Parse(time.RFC3339, iso)
	if err != nil {
		return iso
	}
	if s, ok := fmtFutureDate(t); ok {
		return s
	}
	diff := time.Since(t)
	switch {
	case diff < time.Minute:
		return "just now"
	case diff < time.Hour:
		return fmt.Sprintf("%dm", int(diff.Minutes()+0.5))
	case diff < 24*time.Hour:
		return fmt.Sprintf("%dh", int(diff.Hours()+0.5))
	case diff < 7*24*time.Hour:
		return fmt.Sprintf("%dd", int(diff.Hours()/24+0.5))
	}
	return t.Format("2 Jan")
}

func mimeLabel(m string) string {
	switch {
	case m == "application/vnd.google-apps.document":
		return "doc"
	case m == "application/vnd.google-apps.spreadsheet":
		return "sheet"
	case m == "application/vnd.google-apps.presentation":
		return "slide"
	case m == "application/vnd.google-apps.folder":
		return "folder"
	case strings.HasPrefix(m, "image/"):
		return "img"
	case m == "application/pdf":
		return "pdf"
	}
	if idx := strings.LastIndex(m, "/"); idx >= 0 {
		return m[idx+1:]
	}
	return m
}

// mimeForAs maps the --as shorthand to an export mime type.
func mimeForAs(as string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(as)) {
	case "", "md", "markdown":
		return "text/markdown", nil
	case "txt", "text", "plain":
		return "text/plain", nil
	case "html":
		return "text/html", nil
	case "pdf":
		return "application/pdf", nil
	}
	// Escape hatch: accept a full mime literal (e.g. an office export mime).
	if strings.Contains(as, "/") {
		return as, nil
	}
	return "", fmt.Errorf("unknown --as %q (use md|txt|html|pdf, or a full mime type)", as)
}

// driveFileID accepts a bare id or a pasted Drive/Docs URL and returns the id.
// e.g. https://docs.google.com/document/d/<id>/edit → <id>
// decodeBody turns a hub response body into the bytes to write. Binary comes
// back base64 because a JSON string cannot carry it intact; an older hub sends
// no encoding at all and only ever sent text.
func decodeBody(content, encoding string) ([]byte, error) {
	if encoding == "base64" {
		b, err := base64.StdEncoding.DecodeString(content)
		if err != nil {
			return nil, fmt.Errorf("hub returned base64 that wouldn't decode: %w", err)
		}
		return b, nil
	}
	return []byte(content), nil
}

func driveFileID(s string) string {
	s = strings.TrimSpace(s)
	if !strings.Contains(s, "/") {
		return s
	}
	// .../d/<id>/... form (Docs, Sheets, Slides, Drive file links)
	if i := strings.Index(s, "/d/"); i >= 0 {
		rest := s[i+3:]
		if j := strings.IndexByte(rest, '/'); j >= 0 {
			rest = rest[:j]
		}
		if j := strings.IndexAny(rest, "?#"); j >= 0 {
			rest = rest[:j]
		}
		return rest
	}
	// .../folders/<id> form (a pasted Drive folder link)
	if i := strings.Index(s, "/folders/"); i >= 0 {
		rest := s[i+9:]
		if j := strings.IndexByte(rest, '/'); j >= 0 {
			rest = rest[:j]
		}
		if j := strings.IndexAny(rest, "?#"); j >= 0 {
			rest = rest[:j]
		}
		return rest
	}
	// ...?id=<id> form (open?id=, uc?id=)
	if i := strings.Index(s, "id="); i >= 0 {
		rest := s[i+3:]
		if j := strings.IndexAny(rest, "&#"); j >= 0 {
			rest = rest[:j]
		}
		return rest
	}
	return s
}
