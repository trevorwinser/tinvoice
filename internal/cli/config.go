package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Config is what `tinvoice login` saves: ~/.config/tinvoice/config.json on
// every OS, readable only by its owner.
type Config struct {
	URL   string `json:"url"`
	Token string `json:"token,omitempty"`
}

func (e *Env) configPath() (string, error) {
	home, err := e.HomeDir()
	if err != nil {
		return "", fmt.Errorf("find your home folder: %w", err)
	}
	return filepath.Join(home, ".config", "tinvoice", "config.json"), nil
}

// loadConfig reads the saved config; a missing file is an empty config.
func (e *Env) loadConfig() (Config, string, error) {
	path, err := e.configPath()
	if err != nil {
		return Config{}, "", err
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Config{}, path, nil
	}
	if err != nil {
		return Config{}, path, err
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return Config{}, path, fmt.Errorf("%s isn't valid JSON: %w", path, err)
	}
	return c, path, nil
}

func saveConfig(path string, c Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	// Write then rename, so a crash can't leave half a file.
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// normalizeURL accepts "nas.local:8080" or "http://nas.local:8080/" and
// returns "http://nas.local:8080".
func normalizeURL(u string) string {
	u = strings.TrimSpace(u)
	if u == "" {
		return ""
	}
	if !strings.Contains(u, "://") {
		u = "http://" + u
	}
	return strings.TrimRight(u, "/")
}

// creds are the server and token to use, and where each came from.
type creds struct {
	URL, Token             string
	URLSource, TokenSource string
}

// resolveCreds applies the precedence: --url/--token, then TINVOICE_URL /
// TINVOICE_API_TOKEN, then the saved config.
func (e *Env) resolveCreds(flagURL, flagToken string) (creds, error) {
	var c creds
	cfg, path, err := e.loadConfig()
	if err != nil {
		return c, err
	}
	pick := func(flagV, envName, cfgV string) (string, string) {
		switch {
		case flagV != "":
			return flagV, "the command line"
		case e.Getenv(envName) != "":
			return e.Getenv(envName), envName
		case cfgV != "":
			return cfgV, path
		}
		return "", ""
	}
	c.URL, c.URLSource = pick(flagURL, "TINVOICE_URL", cfg.URL)
	c.Token, c.TokenSource = pick(flagToken, "TINVOICE_API_TOKEN", cfg.Token)
	c.URL = normalizeURL(c.URL)
	switch {
	case c.URL == "" && c.Token == "":
		return c, errors.New("not signed in: run `tinvoice login`, or set TINVOICE_URL and TINVOICE_API_TOKEN")
	case c.URL == "":
		return c, errors.New("no server: pass --url, set TINVOICE_URL, or run `tinvoice login`")
	case c.Token == "":
		return c, errors.New("no API token: pass --token, set TINVOICE_API_TOKEN, or run `tinvoice login`")
	}
	return c, nil
}
