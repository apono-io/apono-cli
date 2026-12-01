// Package credentials resolves secrets that Apono does not return in the clear (zero knowledge).
//
// With zero knowledge the backend holds only the encrypted credential. Access details come back with a
// placeholder (PasswordPlaceholder) in place of the secret, plus a CredentialDelivery block that says
// where the secret lives. The CLI reads the secret from 1Password and fills the placeholder in memory.
package credentials

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/apono-io/apono-cli/pkg/clientapi"
)

const (
	ModeZeroKnowledge   = "zero_knowledge"
	ProviderOnePassword = "1password"

	// PasswordPlaceholder is the placeholder the backend renders in place of the secret.
	// It is the same one the Access Launcher already substitutes in launcher invocation commands.
	PasswordPlaceholder = "__APONO_PASSWORD__"

	redactedMarker = "***"
)

// Resolver returns the plaintext secret for a zero-knowledge credential.
type Resolver func(ctx context.Context, delivery *clientapi.CredentialDeliveryClientModel) (string, error)

// IsZeroKnowledge reports whether the access details must be completed with a secret read from a provider.
func IsZeroKnowledge(delivery *clientapi.CredentialDeliveryClientModel) bool {
	return delivery != nil && delivery.GetMode() == ModeZeroKnowledge
}

// Resolve reads the secret for delivery from its provider.
func Resolve(ctx context.Context, delivery *clientapi.CredentialDeliveryClientModel) (string, error) {
	if !IsZeroKnowledge(delivery) {
		return "", errors.New("credential is not delivered with zero knowledge")
	}
	switch delivery.GetProvider() {
	case ProviderOnePassword:
		return resolveFromOnePassword(ctx, delivery.GetExternalCredentialId())
	default:
		return "", fmt.Errorf("unsupported credential provider %q", delivery.GetProvider())
	}
}

// FillCommand replaces the delivery's placeholders in command with the secret from resolve.
// It returns the filled command and the secret, so the caller can redact it from errors.
// A command without placeholders, or a delivery that is not zero knowledge, is returned unchanged.
func FillCommand(ctx context.Context, delivery *clientapi.CredentialDeliveryClientModel, command string, resolve Resolver) (string, []string, error) {
	if !IsZeroKnowledge(delivery) || !containsAny(command, placeholdersOf(delivery)) {
		return command, nil, nil
	}
	secret, err := resolve(ctx, delivery)
	if err != nil {
		return "", nil, fmt.Errorf("resolve credentials from 1Password: %w", err)
	}
	filled := command
	for _, placeholder := range placeholdersOf(delivery) {
		filled = strings.ReplaceAll(filled, placeholder, secret)
	}
	return filled, []string{secret}, nil
}

// Redact replaces every secret in err's message with a marker.
func Redact(err error, secrets []string) error {
	if err == nil || len(secrets) == 0 {
		return err
	}
	message := err.Error()
	for _, secret := range secrets {
		if secret != "" {
			message = strings.ReplaceAll(message, secret, redactedMarker)
		}
	}
	return errors.New(message)
}

func placeholdersOf(delivery *clientapi.CredentialDeliveryClientModel) []string {
	if placeholders := delivery.GetPlaceholders(); len(placeholders) > 0 {
		return placeholders
	}
	return []string{PasswordPlaceholder}
}

func containsAny(s string, substrings []string) bool {
	for _, sub := range substrings {
		if sub != "" && strings.Contains(s, sub) {
			return true
		}
	}
	return false
}
