package credentials

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apono-io/apono-cli/pkg/clientapi"
)

func zkDelivery() *clientapi.CredentialDeliveryClientModel {
	return clientapi.NewCredentialDeliveryClientModel(ModeZeroKnowledge, ProviderOnePassword, "cred-1", []string{PasswordPlaceholder})
}

func staticResolver(secret string, err error) Resolver {
	return func(context.Context, *clientapi.CredentialDeliveryClientModel) (string, error) { return secret, err }
}

func TestIsZeroKnowledge(t *testing.T) {
	if IsZeroKnowledge(nil) {
		t.Error("nil delivery must not be zero knowledge")
	}
	if IsZeroKnowledge(clientapi.NewCredentialDeliveryClientModel("plain", "", "", nil)) {
		t.Error("plain delivery must not be zero knowledge")
	}
	if !IsZeroKnowledge(zkDelivery()) {
		t.Error("zero_knowledge delivery must be zero knowledge")
	}
}

func TestFillCommand_replacesEveryPlaceholder(t *testing.T) {
	cmd := "mysql -u u -p__APONO_PASSWORD__ -h h && echo __APONO_PASSWORD__"

	filled, secrets, err := FillCommand(context.Background(), zkDelivery(), cmd, staticResolver("pw", nil))

	if err != nil {
		t.Fatalf("FillCommand: %v", err)
	}
	if filled != "mysql -u u -ppw -h h && echo pw" {
		t.Errorf("unexpected filled command %q", filled)
	}
	if len(secrets) != 1 || secrets[0] != "pw" {
		t.Errorf("expected the secret back for redaction, got %v", secrets)
	}
}

func TestFillCommand_noResolveWhenNotNeeded(t *testing.T) {
	called := false
	resolve := func(context.Context, *clientapi.CredentialDeliveryClientModel) (string, error) {
		called = true
		return "pw", nil
	}

	for name, tc := range map[string]struct {
		delivery *clientapi.CredentialDeliveryClientModel
		command  string
	}{
		"plain delivery":    {delivery: nil, command: "psql __APONO_PASSWORD__"},
		"no placeholder":    {delivery: zkDelivery(), command: "aws sso login"},
		"empty cli command": {delivery: zkDelivery(), command: ""},
	} {
		t.Run(name, func(t *testing.T) {
			got, _, err := FillCommand(context.Background(), tc.delivery, tc.command, resolve)
			if err != nil || got != tc.command {
				t.Errorf("expected command unchanged, got %q, %v", got, err)
			}
		})
	}
	if called {
		t.Error("resolver must not be called (no 1Password prompt) when nothing needs filling")
	}
}

func TestFillCommand_resolverError(t *testing.T) {
	_, _, err := FillCommand(context.Background(), zkDelivery(), "psql __APONO_PASSWORD__", staticResolver("", errors.New("app locked")))
	if err == nil || !strings.Contains(err.Error(), "app locked") {
		t.Fatalf("expected resolver error, got %v", err)
	}
}

func TestRedact(t *testing.T) {
	err := Redact(errors.New("error executing command:\npsql postgres://u:pw@h"), []string{"pw"})
	if strings.Contains(err.Error(), ":pw@") {
		t.Errorf("secret not redacted: %q", err)
	}
	if Redact(nil, []string{"pw"}) != nil {
		t.Error("nil error must stay nil")
	}
}

func TestResolve_rejectsUnknownProvider(t *testing.T) {
	d := clientapi.NewCredentialDeliveryClientModel(ModeZeroKnowledge, "bitwarden", "cred-1", nil)
	if _, err := Resolve(context.Background(), d); err == nil || !strings.Contains(err.Error(), "bitwarden") {
		t.Fatalf("expected unsupported provider error, got %v", err)
	}
}

func writePOCConfig(t *testing.T, cfg map[string]any) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "zk-poc.json")
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(pocConfigEnv, path)
}

func TestPOCConfig_referenceLookup(t *testing.T) {
	writePOCConfig(t, map[string]any{
		"account":           "team.1password.com",
		"default_reference": "op://Private/default/password",
		"references":        map[string]string{"cred-1": "op://Private/specific/password"},
	})
	cfg, err := loadPOCConfig()
	if err != nil {
		t.Fatalf("loadPOCConfig: %v", err)
	}

	if ref, _ := cfg.referenceFor("cred-1"); ref != "op://Private/specific/password" {
		t.Errorf("specific reference not used, got %q", ref)
	}
	if ref, _ := cfg.referenceFor("other"); ref != "op://Private/default/password" {
		t.Errorf("default reference not used, got %q", ref)
	}
}

func TestPOCConfig_errors(t *testing.T) {
	t.Setenv(pocConfigEnv, filepath.Join(t.TempDir(), "missing.json"))
	if _, err := loadPOCConfig(); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("expected not found error, got %v", err)
	}

	writePOCConfig(t, map[string]any{"default_reference": "op://x/y/z"})
	if _, err := loadPOCConfig(); err != nil {
		t.Errorf("account is optional (taken from the server), got %v", err)
	}

	writePOCConfig(t, map[string]any{"account": "a"})
	cfg, err := loadPOCConfig()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.referenceFor("cred-1"); err == nil {
		t.Error("expected error when no reference matches")
	}
}

func TestPOCForcedDelivery(t *testing.T) {
	t.Setenv(pocForceEnv, "true")
	writePOCConfig(t, map[string]any{
		"account":                       "a",
		"default_reference":             "op://x/y/z",
		"force_zero_knowledge_sessions": []string{"postgresql-1"},
	})

	d := POCForcedDelivery("postgresql-1")
	if !IsZeroKnowledge(d) || d.GetExternalCredentialId() != "postgresql-1" {
		t.Fatalf("expected forced zero-knowledge delivery keyed by session id, got %+v", d)
	}
	if POCForcedDelivery("other-session") != nil {
		t.Error("sessions not listed must keep today's behaviour")
	}

	writePOCConfig(t, map[string]any{"account": "a", "force_zero_knowledge_sessions": []string{"*"}})
	if POCForcedDelivery("anything") == nil {
		t.Error(`"*" must force every session`)
	}

	t.Setenv(pocConfigEnv, filepath.Join(t.TempDir(), "missing.json"))
	if POCForcedDelivery("postgresql-1") != nil {
		t.Error("no POC config must keep today's behaviour")
	}
}

func TestPOCForcedDelivery_ignoredWithoutOptIn(t *testing.T) {
	writePOCConfig(t, map[string]any{"default_reference": "op://x/y/z", "force_zero_knowledge_sessions": []string{"*"}})
	for _, value := range []string{"", "false", "1"} {
		t.Setenv(pocForceEnv, value)
		if d := POCForcedDelivery("postgresql-1"); d != nil {
			t.Errorf("%s=%q: a non zero-knowledge session must keep today's behaviour, got %+v", pocForceEnv, value, d)
		}
	}
}

func TestResolveAccount(t *testing.T) {
	serverSays := func(account string) context.Context {
		return WithAccountLookup(context.Background(), func(context.Context) (string, error) { return account, nil })
	}

	if got, _ := resolveAccount(serverSays("server.1password.com"), "override.1password.com"); got != "override.1password.com" {
		t.Errorf("config value must override the server, got %q", got)
	}
	if got, _ := resolveAccount(serverSays("server.1password.com"), ""); got != "server.1password.com" {
		t.Errorf("empty config must use the server's account, got %q", got)
	}
	if _, err := resolveAccount(serverSays(""), ""); err == nil || !strings.Contains(err.Error(), "not linked to 1Password") {
		t.Errorf("expected a clear error when neither is set, got %v", err)
	}
	if _, err := resolveAccount(context.Background(), ""); err == nil {
		t.Error("expected an error without config and without a server lookup")
	}
	failing := WithAccountLookup(context.Background(), func(context.Context) (string, error) { return "", errors.New("server down") })
	if _, err := resolveAccount(failing, ""); err == nil || !strings.Contains(err.Error(), "server down") {
		t.Errorf("expected the lookup error, got %v", err)
	}
}
