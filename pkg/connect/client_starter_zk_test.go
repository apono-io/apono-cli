package connect

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/apono-io/apono-cli/pkg/aponoapi"
	"github.com/apono-io/apono-cli/pkg/clientapi"
	"github.com/apono-io/apono-cli/pkg/credentials"
)

func zeroKnowledgeDelivery() *clientapi.CredentialDeliveryClientModel {
	return clientapi.NewCredentialDeliveryClientModel(
		credentials.ModeZeroKnowledge,
		credentials.ProviderOnePassword,
		"cred-123",
		[]string{credentials.PasswordPlaceholder},
	)
}

func zeroKnowledgeStarter(t *testing.T, client clientapi.LauncherClientModel, resolve credentials.Resolver, runErr error) (*ClientStarter, *[]runShellCall) {
	t.Helper()
	// An empty HOME proves the zero-knowledge path never reads the plaintext launcher cache.
	t.Setenv("HOME", t.TempDir())

	var runs []runShellCall
	s := &ClientStarter{
		FetchClients: func(_ context.Context, _ *aponoapi.AponoClient, _ string) (*ClientFetchResult, error) {
			return &ClientFetchResult{
				Clients:            []clientapi.LauncherClientModel{client},
				ConsumedBy:         aponoapi.ConsumedByAponoCli,
				CredentialDelivery: zeroKnowledgeDelivery(),
			}, nil
		},
		RunShellCommand: func(_ *cobra.Command, combined string) (int, string, error) {
			runs = append(runs, runShellCall{combined: combined})
			if runErr != nil {
				return 1, "", runErr
			}
			return 0, "", nil
		},
		BuildTerminalLaunchCommand: func(command string) (string, error) { return command, nil },
		IsRunningInTerminal:        func() bool { return true },
		ResolveSecret:              resolve,
	}
	return s, &runs
}

func TestStart_zeroKnowledge_resolvesPasswordFrom1Password(t *testing.T) {
	tableplus := clientapi.LauncherClientModel{
		Id:                "tableplus",
		LauncherType:      ClientKindGUI,
		InvocationCommand: `open -a TablePlus "postgres://user:__APONO_PASSWORD__@host:5432/db"`,
		PasswordEncoding:  "url",
	}
	var gotDelivery *clientapi.CredentialDeliveryClientModel
	resolve := func(_ context.Context, d *clientapi.CredentialDeliveryClientModel) (string, error) {
		gotDelivery = d
		return passwordWithSpecials, nil
	}
	s, runs := zeroKnowledgeStarter(t, tableplus, resolve, nil)

	if err := s.Start(newCobraCmd(), nil, "sess-1", "tableplus", nil); err != nil {
		t.Fatalf("Start returned error: %v", err)
	}
	if gotDelivery == nil || gotDelivery.GetExternalCredentialId() != "cred-123" {
		t.Fatalf("resolver not called with the session's external credential id, got %+v", gotDelivery)
	}
	if len(*runs) != 1 {
		t.Fatalf("expected 1 runShell call, got %d", len(*runs))
	}
	if strings.Contains((*runs)[0].combined, credentials.PasswordPlaceholder) {
		t.Errorf("placeholder not substituted, got %q", (*runs)[0].combined)
	}
	if want := `p%40ss+w%26rd%21`; !strings.Contains((*runs)[0].combined, want) {
		t.Errorf("expected url-encoded password %q in command, got %q", want, (*runs)[0].combined)
	}
}

func TestStart_zeroKnowledge_resolverFailureStopsLaunch(t *testing.T) {
	psql := newClientModel("psql", ClientKindCLI, "", "psql postgres://user:__APONO_PASSWORD__@host/db")
	resolve := func(context.Context, *clientapi.CredentialDeliveryClientModel) (string, error) {
		return "", errors.New("user declined the 1Password prompt")
	}
	s, runs := zeroKnowledgeStarter(t, psql, resolve, nil)

	err := s.Start(newCobraCmd(), nil, "sess-1", "psql", nil)
	if err == nil || !strings.Contains(err.Error(), "user declined the 1Password prompt") {
		t.Fatalf("expected the 1Password error, got %v", err)
	}
	if len(*runs) != 0 {
		t.Errorf("client must not launch without the password, got %d runShell calls", len(*runs))
	}
}

func TestStart_zeroKnowledge_redactsResolvedPasswordFromErrors(t *testing.T) {
	psql := newClientModel("psql", ClientKindCLI, "", "psql postgres://user:__APONO_PASSWORD__@host/db")
	resolve := func(context.Context, *clientapi.CredentialDeliveryClientModel) (string, error) {
		return "s3cr3t-from-1p", nil
	}
	s, _ := zeroKnowledgeStarter(t, psql, resolve, errors.New("connection refused"))
	entries := captureReports(s)

	err := s.Start(newCobraCmd(), nil, "sess-1", "psql", nil)
	if err == nil {
		t.Fatal("expected the launch error")
	}
	for _, e := range *entries {
		for _, v := range e.fields {
			if strings.Contains(v, "s3cr3t-from-1p") {
				t.Errorf("resolved password leaked into shipped log %q: %q", e.message, v)
			}
		}
	}
}

func TestBuildClientFetchResult_carriesCredentialDelivery(t *testing.T) {
	details := clientapi.AccessSessionDetailsClientModel{}
	details.SetCredentialDelivery(*zeroKnowledgeDelivery())

	result := BuildClientFetchResult(&details)

	if !credentials.IsZeroKnowledge(result.CredentialDelivery) {
		t.Fatalf("expected zero-knowledge delivery in fetch result, got %+v", result.CredentialDelivery)
	}
}

func TestCheckCredentialsConsumedElsewhere_ignoredForZeroKnowledge(t *testing.T) {
	result := &ClientFetchResult{ConsumedBy: "access_dialog"}
	if CheckCredentialsConsumedElsewhere(result, "sess-1", "dbeaver") == nil {
		t.Fatal("plain session viewed elsewhere must still be blocked")
	}

	result.CredentialDelivery = zeroKnowledgeDelivery()
	if err := CheckCredentialsConsumedElsewhere(result, "sess-1", "dbeaver"); err != nil {
		t.Fatalf("zero-knowledge session reads from 1Password every time, must not be blocked: %v", err)
	}
}

func TestStart_zeroKnowledge_replacesCacheFileRead(t *testing.T) {
	dbeaver := clientapi.LauncherClientModel{
		Id:                "dbeaver",
		LauncherType:      ClientKindGUI,
		InvocationCommand: `open -na DBeaver --args -con "user=u|password=$(base64 -d -i ~/.apono/cache/sess-1)"`,
		PasswordEncoding:  "raw",
	}
	pwd := `p"a$s'w` + "`d"
	resolve := func(context.Context, *clientapi.CredentialDeliveryClientModel) (string, error) { return pwd, nil }
	s, runs := zeroKnowledgeStarter(t, dbeaver, resolve, nil)

	if err := s.Start(newCobraCmd(), nil, "sess-1", "dbeaver", nil); err != nil {
		t.Fatalf("Start returned error: %v", err)
	}
	got := (*runs)[0].combined
	if strings.Contains(got, ".apono/cache") {
		t.Errorf("zero-knowledge launch must not read the plaintext cache, got %q", got)
	}
	want := "$(echo " + base64.StdEncoding.EncodeToString([]byte(pwd)) + " | base64 -d)"
	if !strings.Contains(got, want) {
		t.Errorf("expected the 1Password value fed as base64, got %q", got)
	}
	if strings.Contains(got, pwd) {
		t.Errorf("raw password with shell metacharacters must not be inlined, got %q", got)
	}
}

func TestSessionCredentialDelivery_serverWinsThenPOCSwitch(t *testing.T) {
	pocConfig := filepath.Join(t.TempDir(), "zk-poc.json")
	if err := os.WriteFile(pocConfig, []byte(`{"default_reference":"op://x/y/z","force_zero_knowledge_sessions":["*"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APONO_ZK_POC_CONFIG", pocConfig)
	t.Setenv("APONO_ZK_POC_FORCE", "true")

	fromServer := clientapi.AccessSessionDetailsClientModel{}
	fromServer.SetCredentialDelivery(*zeroKnowledgeDelivery())
	if got := SessionCredentialDelivery(&fromServer, "sess-1"); got.GetExternalCredentialId() != "cred-123" {
		t.Errorf("server delivery must win, got %+v", got)
	}

	plain := clientapi.AccessSessionDetailsClientModel{}
	if got := SessionCredentialDelivery(&plain, "sess-1"); !credentials.IsZeroKnowledge(got) || got.GetExternalCredentialId() != "sess-1" {
		t.Errorf("POC switch must apply when the server sends none, got %+v", got)
	}

	// The interactive menu builds its result with this; it must carry the same delivery.
	if result := BuildSessionClientFetchResult(&plain, "sess-1"); !credentials.IsZeroKnowledge(result.CredentialDelivery) {
		t.Errorf("interactive launch path must get the delivery too, got %+v", result.CredentialDelivery)
	}

	t.Setenv("APONO_ZK_POC_CONFIG", filepath.Join(t.TempDir(), "missing.json"))
	if got := SessionCredentialDelivery(&plain, "sess-1"); got != nil {
		t.Errorf("without server delivery or POC config, keep today's behaviour, got %+v", got)
	}
}

// A customer without zero knowledge: no credential_delivery from the server. Even with a zk-poc.json
// forcing every session, nothing changes unless APONO_ZK_POC_FORCE=true.
func TestSessionCredentialDelivery_nonZeroKnowledgeUnchanged(t *testing.T) {
	pocConfig := filepath.Join(t.TempDir(), "zk-poc.json")
	if err := os.WriteFile(pocConfig, []byte(`{"default_reference":"op://x/y/z","force_zero_knowledge_sessions":["*"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APONO_ZK_POC_CONFIG", pocConfig)
	t.Setenv("APONO_ZK_POC_FORCE", "")

	plain := clientapi.AccessSessionDetailsClientModel{}
	if got := SessionCredentialDelivery(&plain, "sess-1"); got != nil {
		t.Errorf("non zero-knowledge session must not get a delivery, got %+v", got)
	}
	if result := BuildSessionClientFetchResult(&plain, "sess-1"); result.CredentialDelivery != nil {
		t.Errorf("interactive path must not get a delivery, got %+v", result.CredentialDelivery)
	}
}

// Without zero knowledge the launcher reads the password from the local cache exactly as before,
// and never calls the 1Password resolver.
func TestStart_nonZeroKnowledge_readsCacheAsBefore(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	sessionID := "postgresql-1"
	if err := os.MkdirAll(filepath.Join(home, ".apono", "cache"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".apono", "cache", sessionID), []byte(base64.StdEncoding.EncodeToString([]byte("cached-pwd"))), 0o600); err != nil {
		t.Fatal(err)
	}

	client := clientapi.LauncherClientModel{
		Id:                "psql",
		LauncherType:      ClientKindTUI,
		InvocationCommand: "psql password=" + credentials.PasswordPlaceholder,
	}
	var runs []runShellCall
	s := &ClientStarter{
		FetchClients: func(_ context.Context, _ *aponoapi.AponoClient, _ string) (*ClientFetchResult, error) {
			return &ClientFetchResult{Clients: []clientapi.LauncherClientModel{client}, ConsumedBy: aponoapi.ConsumedByAponoCli}, nil
		},
		RunShellCommand: func(_ *cobra.Command, combined string) (int, string, error) {
			runs = append(runs, runShellCall{combined: combined})
			return 0, "", nil
		},
		BuildTerminalLaunchCommand: func(command string) (string, error) { return command, nil },
		IsRunningInTerminal:        func() bool { return true },
		ResolveSecret: func(context.Context, *clientapi.CredentialDeliveryClientModel) (string, error) {
			t.Fatal("1Password must not be called for a non zero-knowledge session")
			return "", nil
		},
	}
	if err := s.Start(newCobraCmd(), nil, sessionID, "psql", nil); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(runs) != 1 || !strings.Contains(runs[0].combined, "cached-pwd") {
		t.Fatalf("expected the cached password in the launched command, got %+v", runs)
	}
}
