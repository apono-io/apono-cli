package credentials

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/apono-io/apono-cli/pkg/clientapi"
)

// POC (zero knowledge): 1Password cannot yet read an Apono credential by its external credential id
// through the SDK. Until it can, the secret is stored in a regular 1Password item and the CLI maps the
// external credential id to that item's secret reference (op://vault/item/field) with this file.
//
// Replace resolveFromOnePassword's lookup with the SDK's Apono read when it exists; nothing else changes.

const (
	pocConfigEnv      = "APONO_ZK_POC_CONFIG"
	pocConfigFileName = "zk-poc.json"
	// pocForceEnv must be "true" for force_zero_knowledge_sessions to apply. Without it, a session the
	// server does not mark as zero knowledge behaves exactly as before, whatever zk-poc.json says.
	pocForceEnv = "APONO_ZK_POC_FORCE"
)

// pocConfig is ~/.apono/zk-poc.json:
//
//	{
//	  "account": "my-team.1password.com",   // optional override; default: the account the server says Apono is linked to
//	  "default_reference": "op://Private/apono-zk-poc/password",
//	  "references": { "<external_credential_id>": "op://Private/other-item/password" }
//	}
type pocConfig struct {
	Account          string            `json:"account"`
	DefaultReference string            `json:"default_reference"`
	References       map[string]string `json:"references"`
	// ForceZeroKnowledgeSessions treats these session ids as zero knowledge even when the server
	// does not send credential_delivery (accounts without zero knowledge). "*" means every session.
	// Ignored unless APONO_ZK_POC_FORCE=true.
	// The session id is used as the external credential id, so "references" can be keyed by it.
	ForceZeroKnowledgeSessions []string `json:"force_zero_knowledge_sessions"`
}

// POCForcedDelivery returns a zero-knowledge delivery for sessionID when the POC config forces it, else nil.
// It applies only when APONO_ZK_POC_FORCE=true, so non zero-knowledge customers are never affected.
func POCForcedDelivery(sessionID string) *clientapi.CredentialDeliveryClientModel {
	if !strings.EqualFold(strings.TrimSpace(os.Getenv(pocForceEnv)), "true") {
		return nil
	}
	cfg, err := loadPOCConfig()
	if err != nil {
		return nil
	}
	for _, forced := range cfg.ForceZeroKnowledgeSessions {
		if forced == "*" || forced == sessionID {
			return clientapi.NewCredentialDeliveryClientModel(ModeZeroKnowledge, ProviderOnePassword, sessionID, []string{PasswordPlaceholder})
		}
	}
	return nil
}

func (c *pocConfig) referenceFor(externalCredentialID string) (string, error) {
	if ref := strings.TrimSpace(c.References[externalCredentialID]); ref != "" {
		return ref, nil
	}
	if ref := strings.TrimSpace(c.DefaultReference); ref != "" {
		return ref, nil
	}
	return "", fmt.Errorf("no 1Password secret reference for credential %q in the POC config", externalCredentialID)
}

func pocConfigPath() (string, error) {
	if path := os.Getenv(pocConfigEnv); path != "" {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find home directory: %w", err)
	}
	return filepath.Join(home, ".apono", pocConfigFileName), nil
}

func loadPOCConfig() (*pocConfig, error) {
	path, err := pocConfigPath()
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path) //nolint:gosec // path is the user's own POC config
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("zero-knowledge POC config not found at %s", path)
		}
		return nil, fmt.Errorf("read zero-knowledge POC config: %w", err)
	}
	var cfg pocConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("parse zero-knowledge POC config %s: %w", path, err)
	}
	// "account" is optional: when empty, the 1Password account is taken from the server (see resolveAccount).
	return &cfg, nil
}
