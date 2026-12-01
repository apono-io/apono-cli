package credentials

import (
	"context"
	"errors"
	"strings"
)

// AccountLookup returns the 1Password account the user's Apono account is linked to, or "" if none.
type AccountLookup func(ctx context.Context) (string, error)

type accountLookupKey struct{}

// WithAccountLookup lets Resolve ask the server for the 1Password account when the config does not set one.
func WithAccountLookup(ctx context.Context, lookup AccountLookup) context.Context {
	return context.WithValue(ctx, accountLookupKey{}, lookup)
}

// resolveAccount picks the 1Password account for the SDK: an explicit config value first (override),
// then the account the server says the Apono account is linked to.
func resolveAccount(ctx context.Context, configured string) (string, error) {
	if account := strings.TrimSpace(configured); account != "" {
		return account, nil
	}
	if lookup, ok := ctx.Value(accountLookupKey{}).(AccountLookup); ok && lookup != nil {
		account, err := lookup(ctx)
		if err != nil {
			return "", err
		}
		if account = strings.TrimSpace(account); account != "" {
			return account, nil
		}
	}
	return "", errors.New("no 1Password account: this Apono account is not linked to 1Password; set \"account\" in ~/.apono/zk-poc.json (sign-in address such as my-team.1password.com)")
}
