package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/auth"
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
