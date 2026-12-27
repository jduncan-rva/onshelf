package main

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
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

type setPasswordOptions struct {
	Family *string
	Email  string
}

func parseSetPasswordArgs(args []string, stderr io.Writer) (setPasswordOptions, error) {
	fs := flag.NewFlagSet("user set-password", flag.ContinueOnError)
	fs.SetOutput(stderr)
	family := familyFlag(fs)
	email := fs.String("email", "", "user email")
	if err := fs.Parse(args); err != nil {
		return setPasswordOptions{}, err
	}
	if strings.TrimSpace(*email) == "" || fs.NArg() != 0 {
		return setPasswordOptions{}, errors.New("usage: onshelf user set-password [--family <id>] --email <email>")
	}
	return setPasswordOptions{
		Family: family(),
		Email:  *email,
	}, nil
}

type createUserOptions struct {
	Family          *string
	Email           string
	Name            string
	Password        string
	PasswordFlagSet bool
	Role            string
	InstanceAdmin   bool
}

func parseCreateUserArgs(args []string, stderr io.Writer) (createUserOptions, error) {
	fs := flag.NewFlagSet("user create", flag.ContinueOnError)
	fs.SetOutput(stderr)
	family := familyFlag(fs)
	email := fs.String("email", "", "user email")
	name := fs.String("name", "", "display name")
	password := fs.String("password", "", "DEPRECATED: password visible in argv; omit to be prompted or pipe via stdin")
	role := fs.String("role", "member", "admin or member")
	instanceAdmin := fs.Bool("instance-admin", false, "grant instance-admin privileges in control.db")
	if err := fs.Parse(args); err != nil {
		return createUserOptions{}, err
	}
	if fs.NArg() != 0 {
		return createUserOptions{}, errors.New("usage: onshelf user create [--family <id>] --email <email> --name <name> [--role member|admin] [--instance-admin]")
	}
	return createUserOptions{
		Family:          family(),
		Email:           *email,
		Name:            *name,
		Password:        *password,
		PasswordFlagSet: flagVisited(fs, "password"),
		Role:            *role,
		InstanceAdmin:   *instanceAdmin,
	}, nil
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

// createFamilyUser creates a routable account in the selected family and
// publishes its global email route (and optional instance-admin grant) in one
// control.db transaction. Pre-existing local accounts are never deleted.
func createFamilyUser(ctx context.Context, control *db.Control, conn *sql.DB, familyID string, opts createUserOptions, stdin io.Reader, stderr io.Writer) (*auth.User, error) {
	family, err := control.Family(ctx, familyID)
	if err != nil {
		return nil, err
	}
	if family.Status == db.FamilyDeleting {
		return nil, db.ErrFamilyTransition
	}
	store, err := auth.NewFamilyStore(conn, familyID)
	if err != nil {
		return nil, err
	}
	password := opts.Password
	if opts.PasswordFlagSet {
		fmt.Fprintln(stderr, "warning: --password is deprecated because it exposes the password in the process list and shell history; omit it to be prompted or pipe the password via stdin")
	} else {
		if password, err = readNewPassword(stdin, stderr); err != nil {
			return nil, err
		}
	}
	u, err := store.CreateUser(ctx, opts.Email, opts.Name, password, opts.Role)
	if err != nil {
		return nil, err
	}
	if err := control.PublishAccount(ctx, u.Email, familyID, u.ID, opts.InstanceAdmin); err != nil {
		return nil, rollbackFailedAccountPublish(ctx, control, conn, familyID, u, err)
	}
	return u, nil
}

func rollbackFailedAccountPublish(ctx context.Context, control *db.Control, conn *sql.DB, familyID string, u *auth.User, pubErr error) error {
	cleanupCtx := context.WithoutCancel(ctx)
	if errors.Is(pubErr, db.ErrRouteConflict) {
		return errors.Join(auth.ErrEmailTaken, dropCreatedUser(cleanupCtx, conn, u.ID))
	}
	route, lookupErr := control.LookupEmail(cleanupCtx, u.Email)
	switch {
	case errors.Is(lookupErr, sql.ErrNoRows) || (lookupErr == nil && route != (db.ControlRoute{FamilyID: familyID, UserID: u.ID})):
		return errors.Join(pubErr, dropCreatedUser(cleanupCtx, conn, u.ID))
	case lookupErr == nil:
		// Control already holds this route after returning an error; keep the
		// local row rather than deleting a routed user, and do not report success.
		return pubErr
	default:
		return errors.Join(pubErr, fmt.Errorf("confirm account publication: %w", lookupErr))
	}
}

func dropCreatedUser(ctx context.Context, conn *sql.DB, userID string) error {
	res, err := conn.ExecContext(ctx, `DELETE FROM users WHERE id = ? AND password_hash != ''
		AND NOT EXISTS (SELECT 1 FROM sso_identities WHERE user_id = users.id)
		AND NOT EXISTS (SELECT 1 FROM sessions WHERE user_id = users.id)
		AND NOT EXISTS (SELECT 1 FROM api_keys WHERE user_id = users.id)`, userID)
	if err != nil {
		return fmt.Errorf("remove unpublished user %s: %w", userID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("remove unpublished user %s: %w", userID, err)
	}
	if n != 1 {
		return fmt.Errorf("remove unpublished user %s: user is in use or missing", userID)
	}
	return nil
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
