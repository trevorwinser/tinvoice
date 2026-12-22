// Package cli is tinvoice's command-line client: subcommands of the same
// binary that read a tinvoice server over its API (/api/v1) with a token.
package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/trevorwinser/tinvoice/internal/api"
)

// Env is everything the CLI touches, so tests can supply their own.
type Env struct {
	Getenv     func(string) string
	Stdin      io.Reader
	Stdout     io.Writer
	Stderr     io.Writer
	HomeDir    func() (string, error)
	HTTPClient *http.Client
	// ReadSecret reads a line without echoing it, or reports ok=false when
	// stdin isn't a terminal (the line is then read plainly).
	ReadSecret func(prompt string) (secret string, ok bool, err error)
	Version    string
}

// Commands are the CLI's top-level commands.
var Commands = []string{"login", "logout", "clients", "projects", "invoices", "payments", "import"}

// Run runs one client command (cmd is one of Commands) and returns the
// exit status: 0 done, 1 failed, 2 bad usage.
func Run(ctx context.Context, cmd string, args []string, e Env) int {
	if e.HTTPClient == nil {
		e.HTTPClient = &http.Client{Timeout: 60 * time.Second}
	}
	if e.HomeDir == nil {
		e.HomeDir = os.UserHomeDir
	}
	if e.ReadSecret == nil {
		e.ReadSecret = func(string) (string, bool, error) { return "", false, nil }
	}
	topic := helpTopic(cmd, args)
	if wantsHelp(args) {
		h, _ := Help(topic)
		fmt.Fprint(e.Stdout, h)
		return 0
	}
	var err error
	switch cmd {
	case "login":
		err = e.login(ctx, args)
	case "logout":
		err = e.logout(args)
	default:
		sub := ""
		if len(args) > 0 {
			sub, args = args[0], args[1:]
		}
		err = e.dispatch(ctx, cmd, sub, args)
	}
	var ue usageError
	switch {
	case err == nil:
		return 0
	case errors.Is(err, flag.ErrHelp):
		return 0
	case errors.As(err, &ue):
		fmt.Fprintf(e.Stderr, "tinvoice %s: %v\n%s\n", topic, err, helpHint(topic))
		return 2
	default:
		fmt.Fprintf(e.Stderr, "tinvoice %s: %v\n", topic, err)
		return 1
	}
}

type usageError string

func (u usageError) Error() string { return string(u) }

func (e *Env) dispatch(ctx context.Context, cmd, sub string, args []string) error {
	switch cmd + " " + sub {
	case "clients list":
		return e.clientsList(ctx, args)
	case "projects list":
		return e.projectsList(ctx, args)
	case "invoices list":
		return e.invoicesList(ctx, args)
	case "invoices get":
		return e.invoicesGet(ctx, args)
	case "invoices pdf":
		return e.invoicesPDF(ctx, args)
	case "payments list":
		return e.paymentsList(ctx, args)
	case "import harvest":
		return e.importHarvest(ctx, args)
	}
	if sub == "" {
		if cmd == "import" {
			return usageError("say where from, e.g. \"tinvoice import harvest FILE...\"")
		}
		return usageError("say what to do, e.g. \"tinvoice " + cmd + " list\"")
	}
	return usageError(fmt.Sprintf("unknown command %q", cmd+" "+sub))
}

// ---------- flags ----------

// common are the flags every client command takes.
type common struct {
	url, token string
	json       bool
}

func newFlags(name string, e *Env) (*flag.FlagSet, *common) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard) // errors are reported by Run, help by Help
	c := &common{}
	fs.StringVar(&c.url, "url", "", "the tinvoice server, e.g. http://nas.local:8080")
	fs.StringVar(&c.token, "token", "", "API token (better: TINVOICE_API_TOKEN or `tinvoice login`)")
	fs.BoolVar(&c.json, "json", false, "print JSON instead of a table")
	return fs, c
}

// parse parses flags that may come before or after the positional
// arguments, which it returns. It wants exactly nPos of them (-1 = any).
func parse(fs *flag.FlagSet, args []string, nPos int) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, err
			}
			msg := err.Error()
			if f, ok := strings.CutPrefix(msg, "flag provided but not defined: -"); ok {
				msg = "unknown flag --" + strings.TrimLeft(f, "-")
			}
			return nil, usageError(msg)
		}
		args = fs.Args()
		if len(args) == 0 {
			break
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
	if nPos >= 0 && len(pos) != nPos {
		if nPos == 0 {
			return nil, usageError(fmt.Sprintf("unexpected argument %q", pos[0]))
		}
		if len(pos) < nPos {
			return nil, usageError("say which invoice, by number or id")
		}
		return nil, usageError(fmt.Sprintf("give one invoice, not %d: %s", len(pos), strings.Join(pos, " ")))
	}
	return pos, nil
}

// ---------- HTTP ----------

// conn is a resolved server and token.
type conn struct {
	e     *Env
	creds creds
}

func (e *Env) connect(c *common) (*conn, error) {
	cr, err := e.resolveCreds(c.url, c.token)
	if err != nil {
		return nil, err
	}
	return &conn{e: e, creds: cr}, nil
}

// APIError is an error answer from the server.
type APIError struct {
	Status int
	api.ErrorBody
}

func (a *APIError) Error() string {
	if len(a.Fields) <= 1 {
		return a.Message // one field's problem is already the message
	}
	keys := make([]string, 0, len(a.Fields))
	for k := range a.Fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString(strings.TrimSuffix(a.Message, "."))
	for _, k := range keys {
		fmt.Fprintf(&b, "\n    %s: %s", k, a.Fields[k])
	}
	return b.String()
}

// do sends a GET to path (under /api/v1) and returns the response, which
// the caller closes. Error answers become *APIError.
func (c *conn) do(ctx context.Context, path string, q url.Values) (*http.Response, error) {
	return c.send(ctx, http.MethodGet, path, q, nil)
}

// send sends a request with an optional JSON body; error answers become
// *APIError.
func (c *conn) send(ctx context.Context, method, path string, q url.Values, body any) (*http.Response, error) {
	u := c.creds.URL + api.Version + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, fmt.Errorf("bad server URL %q (from %s): %w", c.creds.URL, c.creds.URLSource, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+c.creds.Token)
	req.Header.Set("User-Agent", "tinvoice-cli/"+c.e.Version)
	resp, err := c.e.HTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("can't reach %s (from %s): %w", c.creds.URL, c.creds.URLSource, err)
	}
	if resp.StatusCode < 300 {
		return resp, nil
	}
	defer resp.Body.Close()
	ae := &APIError{Status: resp.StatusCode}
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var envelope api.Error
	if json.Unmarshal(answer, &envelope) == nil && envelope.Error.Message != "" {
		ae.ErrorBody = envelope.Error
	} else {
		ae.Code = "http_" + fmt.Sprint(resp.StatusCode)
		ae.Message = fmt.Sprintf("%s answered %s; is it a tinvoice server (1.2.0 or later)?", c.creds.URL, resp.Status)
	}
	if ae.Code == api.CodeUnauthorized {
		ae.Message += fmt.Sprintf(" (token from %s; run `tinvoice login` to save a new one)", c.creds.TokenSource)
	}
	return nil, ae
}

// post POSTs body as JSON to path and decodes the answer into out.
func (c *conn) post(ctx context.Context, path string, body, out any) error {
	resp, err := c.send(ctx, http.MethodPost, path, nil, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("read the server's answer: %w", err)
	}
	return nil
}

// get GETs path and decodes the JSON answer into out.
func (c *conn) get(ctx context.Context, path string, q url.Values, out any) error {
	resp, err := c.do(ctx, path, q)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("read the server's answer: %w", err)
	}
	return nil
}

// printJSON writes v as indented JSON.
func (e *Env) printJSON(v any) error {
	enc := json.NewEncoder(e.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// ---------- login / logout ----------

func (e *Env) login(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	urlFlag := fs.String("url", "", "the tinvoice server, e.g. http://nas.local:8080")
	fromStdin := fs.Bool("token-stdin", false, "read the token from standard input")
	if _, err := parse(fs, args, 0); err != nil {
		return err
	}
	cfg, path, err := e.loadConfig()
	if err != nil {
		return err
	}
	in := bufio.NewReader(e.Stdin)
	readLine := func() (string, error) {
		line, err := in.ReadString('\n')
		if err != nil && !(errors.Is(err, io.EOF) && line != "") {
			return "", err
		}
		return strings.TrimSpace(line), nil
	}

	server := normalizeURL(*urlFlag)
	if server == "" {
		server = normalizeURL(e.Getenv("TINVOICE_URL"))
	}
	if server == "" && !*fromStdin {
		def := ""
		if cfg.URL != "" {
			def = " [" + cfg.URL + "]"
		}
		fmt.Fprintf(e.Stdout, "Server URL%s: ", def)
		line, err := readLine()
		if err != nil {
			return fmt.Errorf("read the server URL: %w", err)
		}
		server = normalizeURL(line)
	}
	if server == "" {
		server = cfg.URL
	}
	if server == "" {
		return usageError("give the server with --url, e.g. --url http://nas.local:8080")
	}

	var token string
	if *fromStdin {
		token, err = readLine()
	} else {
		fmt.Fprintln(e.Stdout, "Create a token in tinvoice under Settings → API tokens, then paste it here")
		fmt.Fprintln(e.Stdout, "and press Enter. (What you paste isn't shown.)")
		fmt.Fprint(e.Stdout, "API token: ")
		var ok bool
		token, ok, err = e.ReadSecret("")
		if err == nil && !ok {
			token, err = readLine()
		} else {
			fmt.Fprintln(e.Stdout)
		}
	}
	if err != nil {
		return fmt.Errorf("read the token: %w", err)
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return errors.New("no token given; nothing saved")
	}

	fmt.Fprintf(e.Stdout, "Checking the token with %s…\n", server)
	c := &conn{e: e, creds: creds{URL: server, Token: token, URLSource: "login", TokenSource: "login"}}
	var t api.Token
	if err := c.get(ctx, "/token", nil, &t); err != nil {
		var ae *APIError
		if errors.As(err, &ae) && ae.Code == api.CodeUnauthorized {
			return errors.New("the server rejected that token: it's wrong, expired or revoked. Nothing saved")
		}
		return err
	}
	if err := saveConfig(path, Config{URL: server, Token: token}); err != nil {
		return fmt.Errorf("save %s: %w", path, err)
	}
	fmt.Fprintf(e.Stdout, "Signed in to %s with the token “%s”. The server runs tinvoice %s.\nSaved to %s.\n",
		server, t.Name, t.ServerVersion, path)
	if t.ExpiresAt != nil {
		fmt.Fprintf(e.Stdout, "The token expires on %s.\n", t.ExpiresAt.Local().Format("2006-01-02"))
	}
	if e.Getenv("TINVOICE_API_TOKEN") != "" {
		fmt.Fprintln(e.Stdout, "Note: TINVOICE_API_TOKEN is set, and it takes precedence over the saved token.")
	}
	fmt.Fprintln(e.Stdout, "Next, try \"tinvoice invoices list\". \"tinvoice help\" lists every command.")
	return nil
}

func (e *Env) logout(args []string) error {
	fs := flag.NewFlagSet("logout", flag.ContinueOnError)
	fs.SetOutput(e.Stderr)
	if _, err := parse(fs, args, 0); err != nil {
		return err
	}
	cfg, path, err := e.loadConfig()
	if err != nil {
		return err
	}
	if cfg.Token == "" {
		fmt.Fprintln(e.Stdout, "No saved token.")
		return nil
	}
	cfg.Token = ""
	if err := saveConfig(path, cfg); err != nil {
		return err
	}
	fmt.Fprintf(e.Stdout, "Removed the saved token from %s. It still works until you revoke it in Settings → API tokens.\n", path)
	return nil
}

// ---------- PDF ----------

func (e *Env) invoicesPDF(ctx context.Context, args []string) error {
	fs, cm := newFlags("invoices pdf", e)
	out := fs.String("o", "", "where to save it (default: the file name the server gives; - for standard output)")
	pos, err := parse(fs, args, 1)
	if err != nil {
		return err
	}
	c, err := e.connect(cm)
	if err != nil {
		return err
	}
	id, err := c.invoiceID(ctx, pos[0])
	if err != nil {
		return err
	}
	resp, err := c.do(ctx, fmt.Sprintf("/invoices/%d/pdf", id), nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if *out == "-" {
		_, err := io.Copy(e.Stdout, resp.Body)
		return err
	}
	name := *out
	if name == "" {
		name = filenameFrom(resp.Header.Get("Content-Disposition"), fmt.Sprintf("invoice-%d.pdf", id))
	}
	tmp := name + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		f.Close()
		os.Remove(tmp)
		return fmt.Errorf("download: %w", err)
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, name); err != nil {
		os.Remove(tmp)
		return err
	}
	fmt.Fprintf(e.Stderr, "Saved %s\n", name)
	return nil
}

// filenameFrom takes the file name from a Content-Disposition header,
// keeping only its base name.
func filenameFrom(cd, fallback string) string {
	_, rest, ok := strings.Cut(cd, `filename="`)
	if !ok {
		return fallback
	}
	name, _, _ := strings.Cut(rest, `"`)
	name = filepath.Base(filepath.Clean("/" + name))
	if name == "" || name == "." || name == "/" || name == `\` {
		return fallback
	}
	return name
}
