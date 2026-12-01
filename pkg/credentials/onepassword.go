//go:build cgo && (darwin || linux)

package credentials

import (
	"context"
	"fmt"
	"strings"

	onepassword "github.com/1password/onepassword-sdk-go"

	"github.com/apono-io/apono-cli/pkg/build"
)

const integrationName = "Apono CLI"

// resolveFromOnePassword reads the secret through the 1Password desktop app (SDK desktop app integration).
// The app shows its own approval prompt (Touch ID / password); the approval lasts 10 minutes of inactivity.
func resolveFromOnePassword(ctx context.Context, externalCredentialID string) (string, error) {
	cfg, err := loadPOCConfig()
	if err != nil {
		return "", err
	}
	reference, err := cfg.referenceFor(externalCredentialID)
	if err != nil {
		return "", err
	}
	account, err := resolveAccount(ctx, cfg.Account)
	if err != nil {
		return "", err
	}

	client, err := onepassword.NewClient(ctx,
		onepassword.WithDesktopAppIntegration(account),
		onepassword.WithIntegrationInfo(integrationName, build.Version),
	)
	if err != nil {
		return "", explainOnePasswordError(err)
	}

	// POC: a regular secret reference stands in for the Apono read by external credential id,
	// which 1Password does not expose to SDK callers yet.
	secret, err := client.Secrets().Resolve(ctx, reference)
	if err != nil {
		return "", explainOnePasswordError(err)
	}
	return secret, nil
}

func explainOnePasswordError(err error) error {
	message := err.Error()
	switch {
	case strings.Contains(message, "unsupported OS"),
		strings.Contains(strings.ToLower(message), "no such file"),
		strings.Contains(message, "libop_sdk_ipc_client"):
		return fmt.Errorf("the 1Password desktop app was not found; install it and sign in: %w", err)
	case strings.Contains(message, "Integrate with other apps"):
		return fmt.Errorf("turn on 1Password > Settings > Developer > Integrate with other apps: %w", err)
	default:
		return fmt.Errorf("1Password: %w", err)
	}
}
