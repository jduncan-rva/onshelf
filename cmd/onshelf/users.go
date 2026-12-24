package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"golang.org/x/term"
)

// userLister is the subset of *auth.Store needed to resolve a user by email.
type userLister interface {
	ListUsers(ctx context.Context) ([]auth.User, error)
}

// resolveUser maps a --user email flag value to the stored user. The
// flag value is normalized the same way auth.Store.CreateUser stores emails.
func resolveUser(ctx context.Context, users userLister, email string) (auth.User, error) {
	list, err := users.ListUsers(ctx)
	if err != nil {
		return auth.User{}, fmt.Errorf("resolve user %q: %w", email, err)
	}
	want := strings.ToLower(strings.TrimSpace(email))
	for _, u := range list {
		if u.Email == want {
			return u, nil
		}
	}
	return auth.User{}, fmt.Errorf("user %q not found", email)
}

func parseSetPasswordArgs(args []string, stderr io.Writer) (string, error) {
	fs := flag.NewFlagSet("user set-password", flag.ContinueOnError)
	fs.SetOutput(stderr)
	email := fs.String("email", "", "user email")
	if err := fs.Parse(args); err != nil {
		return "", err
	}
	if strings.TrimSpace(*email) == "" || fs.NArg() != 0 {
		return "", errors.New("usage: onshelf user set-password --email <email>")
	}
	return *email, nil
}

func setUserPassword(ctx context.Context, store *auth.Store, email string, stdin io.Reader, stderr io.Writer) error {
	u, err := resolveUser(ctx, store, email)
	if err != nil {
		return err
	}
	password, err := readNewPassword(stdin, stderr)
	if err != nil {
		return err
	}
	if err := store.SetPassword(ctx, u.ID, password); err != nil {
		return err
	}
	fmt.Fprintf(stderr, "password updated for %s; all sessions revoked\n", u.Email)
	return nil
}

// createUser creates an account. Without --password the password comes from the
// hidden prompt (TTY) or the first stdin line; --password still works but warns.
func createUser(ctx context.Context, store *auth.Store, email, name, password string, passwordFlagSet bool, role string, stdin io.Reader, stderr io.Writer) (*auth.User, error) {
	if passwordFlagSet {
		fmt.Fprintln(stderr, "warning: --password is deprecated because it exposes the password in the process list and shell history; omit it to be prompted or pipe the password via stdin")
	} else {
		var err error
		if password, err = readNewPassword(stdin, stderr); err != nil {
			return nil, err
		}
	}
	return store.CreateUser(ctx, email, name, password, role)
}

func readNewPassword(stdin io.Reader, stderr io.Writer) (string, error) {
	if file, ok := stdin.(*os.File); ok && term.IsTerminal(int(file.Fd())) {
		fd := int(file.Fd())
		fmt.Fprint(stderr, "New password: ")
		password, err := term.ReadPassword(fd)
		fmt.Fprintln(stderr)
		if err != nil {
			return "", fmt.Errorf("read password: %w", err)
		}
		fmt.Fprint(stderr, "Confirm password: ")
		confirmation, err := term.ReadPassword(fd)
		fmt.Fprintln(stderr)
		if err != nil {
			return "", fmt.Errorf("read confirmation: %w", err)
		}
		if string(password) != string(confirmation) {
			return "", errors.New("passwords do not match")
		}
		return string(password), nil
	}
	line, err := bufio.NewReader(stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("read password: %w", err)
	}
	if strings.HasSuffix(line, "\n") {
		line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
	}
	return line, nil
}
