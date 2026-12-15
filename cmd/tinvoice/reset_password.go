package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"

	"github.com/trevorwinser/tinvoice/internal/auth"
	"github.com/trevorwinser/tinvoice/internal/config"
	"github.com/trevorwinser/tinvoice/internal/store"
)

// resetPassword sets a new password for the account and signs out every
// session. It's the recovery path when the password is forgotten (there's no
// email reset), run with `docker exec -it <container> /tinvoice reset-password`.
func resetPassword(ctx context.Context, args []string, getenv func(string) string, stdin io.Reader, stdout, stderr io.Writer) int {
	fromStdin := false
	for _, a := range args {
		switch a {
		case "--password-stdin":
			fromStdin = true
		default:
			fmt.Fprintf(stderr, "reset-password: unknown option %q (only --password-stdin)\n", a)
			return 2
		}
	}

	cfg, err := config.Load(getenv)
	if err != nil {
		fmt.Fprintf(stderr, "reset-password: invalid configuration:\n%v\n", err)
		return 1
	}
	if err := cfg.PrepareDataDir(); err != nil {
		fmt.Fprintf(stderr, "reset-password: %v\n", err)
		return 1
	}
	db, err := store.Open(ctx, cfg.DBPath())
	if err != nil {
		fmt.Fprintf(stderr, "reset-password: %v\n", err)
		return 1
	}
	defer db.Close()
	if _, err := store.Migrate(ctx, db.W, store.Migrations, store.MigrateOptions{
		BackupDir: cfg.BackupsDir(), AppVersion: version,
	}); err != nil {
		fmt.Fprintf(stderr, "reset-password: %v\n", err)
		return 1
	}

	user, err := db.TheUser(ctx)
	if errors.Is(err, store.ErrNotFound) {
		fmt.Fprintln(stderr, "reset-password: no account exists yet. Open tinvoice in a browser to create one.")
		return 1
	}
	if err != nil {
		fmt.Fprintf(stderr, "reset-password: %v\n", err)
		return 1
	}

	var password string
	if fromStdin {
		line, err := bufio.NewReader(stdin).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			fmt.Fprintf(stderr, "reset-password: read stdin: %v\n", err)
			return 1
		}
		password = strings.TrimRight(line, "\r\n")
	} else {
		f, ok := stdin.(*os.File)
		if !ok || !term.IsTerminal(int(f.Fd())) {
			fmt.Fprintln(stderr, "reset-password: no terminal to prompt on. Run it with `docker exec -it`, or pipe the password in with --password-stdin.")
			return 1
		}
		fmt.Fprintf(stdout, "New password for %s: ", user.Username)
		pw, err := term.ReadPassword(int(f.Fd()))
		fmt.Fprintln(stdout)
		if err != nil {
			fmt.Fprintf(stderr, "reset-password: %v\n", err)
			return 1
		}
		fmt.Fprint(stdout, "Repeat it: ")
		again, err := term.ReadPassword(int(f.Fd()))
		fmt.Fprintln(stdout)
		if err != nil {
			fmt.Fprintf(stderr, "reset-password: %v\n", err)
			return 1
		}
		if string(pw) != string(again) {
			fmt.Fprintln(stderr, "reset-password: the passwords don't match; nothing changed.")
			return 1
		}
		password = string(pw)
	}

	if err := auth.ValidateNewPassword(password); err != nil {
		fmt.Fprintf(stderr, "reset-password: the password %v; nothing changed.\n", err)
		return 1
	}
	hash, err := auth.HashPassword(password, auth.DefaultParams)
	if err != nil {
		fmt.Fprintf(stderr, "reset-password: %v\n", err)
		return 1
	}
	if err := db.SetPassword(ctx, user.ID, hash, nil); err != nil {
		fmt.Fprintf(stderr, "reset-password: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "Password for %s changed. Every browser was signed out.\n", user.Username)
	fmt.Fprintln(stdout, "If sign-in is locked after failed attempts, restart the app to clear the lock.")
	return 0
}
