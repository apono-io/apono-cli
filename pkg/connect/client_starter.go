package connect

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/apono-io/apono-cli/pkg/aponoapi"
	"github.com/apono-io/apono-cli/pkg/clientapi"
	"github.com/apono-io/apono-cli/pkg/credentials"
	"github.com/apono-io/apono-cli/pkg/logshipping"
	"github.com/apono-io/apono-cli/pkg/terminal"
	"github.com/apono-io/apono-cli/pkg/utils"
)

const (
	ClientKindGUI      = "GUI"
	ClientKindTUI      = "TUI"
	ClientKindTERMINAL = "TERMINAL"
	ClientKindCLI      = "CLI"
)

const (
	fieldAccessSessionID = "access_session_id"
	fieldClientID        = "client_id"
	fieldLauncherType    = "launcher_type"
	fieldIsTerminal      = "is_terminal"
	fieldError           = "error"
	fieldExitCode        = "exit_code"
)

// cachedPasswordRead matches a launcher command that reads the session password from the plaintext cache,
// for example: $(base64 -d -i ~/.apono/cache/postgresql-local-postgres-3c0e3f)
var cachedPasswordRead = regexp.MustCompile(`\$\(base64 (?:-d|--decode)(?: -i)? ~/\.apono/cache/[A-Za-z0-9._-]+\)`)

var missingClientMarkers = []string{
	"command not found",
	"no such file or directory",
	"unable to find application",
}

type ClientStarter struct {
	FetchClients               func(context.Context, *aponoapi.AponoClient, string) (*ClientFetchResult, error)
	RunShellCommand            func(*cobra.Command, string) (int, string, error)
	BuildTerminalLaunchCommand func(string) (string, error)
	IsRunningInTerminal        func() bool
	Report                     func(ctx context.Context, level, message string, fields map[string]string)
	// ResolveSecret reads a zero-knowledge credential from its provider (1Password).
	ResolveSecret credentials.Resolver

	secrets []string
}

func NewClientStarter() *ClientStarter {
	return &ClientStarter{
		FetchClients:               FetchClients,
		RunShellCommand:            runShellCommand,
		BuildTerminalLaunchCommand: terminal.BuildLaunchCommand,
		IsRunningInTerminal:        isRunningInTerminal,
		Report: func(ctx context.Context, level, message string, fields map[string]string) {
			logshipping.Report(ctx, logshipping.CallerCLI, level, message, fields)
		},
		ResolveSecret: credentials.Resolve,
	}
}

// resolvePassword returns the session's password: from 1Password for zero-knowledge sessions,
// otherwise from the local launcher cache as before.
func (s *ClientStarter) resolvePassword(ctx context.Context, result *ClientFetchResult, sessionID string) (string, error) {
	if credentials.IsZeroKnowledge(result.CredentialDelivery) {
		if s.ResolveSecret == nil {
			return "", errors.New("no resolver configured for zero-knowledge credentials")
		}
		pwd, err := s.ResolveSecret(ctx, result.CredentialDelivery)
		if err != nil {
			return "", fmt.Errorf("read from 1Password: %w", err)
		}
		return pwd, nil
	}
	return readCachedPassword(sessionID)
}

func (s *ClientStarter) resolveClients(ctx context.Context, apiClient *aponoapi.AponoClient, sessionID, clientID string, isTerminal bool, prefetched *ClientFetchResult) (*ClientFetchResult, error) {
	if prefetched != nil {
		return prefetched, nil
	}
	result, err := s.FetchClients(ctx, apiClient, sessionID)
	if err != nil {
		s.reportFetchFailure(ctx, err, sessionID, clientID, isTerminal)
		var unavailableErr *aponoapi.AccessSessionUnavailableError
		if errors.As(err, &unavailableErr) {
			return nil, err
		}
		return nil, fmt.Errorf("could not fetch session details: %w", err)
	}
	s.reportLauncher(ctx, logshipping.LevelInfo, "launcher: session details fetched", nil, sessionID, clientID, "", isTerminal)
	return result, nil
}

func (s *ClientStarter) Start(cobraCmd *cobra.Command, apiClient *aponoapi.AponoClient, sessionID, clientID string, prefetched *ClientFetchResult) error {
	ctx := cobraCmd.Context()
	if apiClient != nil {
		ctx = credentials.WithAccountLookup(ctx, func(ctx context.Context) (string, error) {
			return aponoapi.GetOnePasswordAccount(ctx, apiClient)
		})
	}
	isTerminal := s.IsRunningInTerminal()

	s.reportLauncher(ctx, logshipping.LevelInfo, "launcher: starting", nil, sessionID, clientID, "", isTerminal)

	result, err := s.resolveClients(ctx, apiClient, sessionID, clientID, isTerminal, prefetched)
	if err != nil {
		return err
	}

	// Portal and Slack show their own "credentials already in use" prompt before
	// firing the apono:// URI, so a headless (executed from protocol handler) run can trust that. A terminal user typed
	// the command directly and never saw that prompt - surface it here ourselves.
	if viewedErr := CheckCredentialsConsumedElsewhere(result, sessionID, clientID); isTerminal && viewedErr != nil {
		err = viewedErr
		s.reportLauncher(ctx, logshipping.LevelWarn, "launcher: credentials already used elsewhere", err, sessionID, clientID, "", isTerminal)
		return err
	}

	client, ok := findClient(result.Clients, clientID)
	if !ok {
		err = fmt.Errorf("client %q is not supported yet.\nSupported clients for this session: %s.\nYou can still copy the connection command and run it manually in your preferred client", clientID, availableIDs(result.Clients))
		s.reportLauncher(ctx, logshipping.LevelWarn, "launcher: client not supported", err, sessionID, clientID, "", isTerminal)
		return err
	}

	launcherType := client.LauncherType
	authCommand := strings.TrimSpace(utils.FromNullableString(client.AuthCommand))
	invocationCommand := client.InvocationCommand
	s.reportLauncher(ctx, logshipping.LevelInfo, "launcher: client resolved", nil, sessionID, clientID, launcherType, isTerminal)

	headlessTerminalLauncher := !isTerminal &&
		(launcherType == ClientKindTUI || launcherType == ClientKindTERMINAL || launcherType == ClientKindCLI)

	if authCommand != "" && !headlessTerminalLauncher {
		exitCode, authErr := s.executeCommand(cobraCmd, authCommand)
		if authErr != nil {
			s.reportCommandFailure(ctx, logshipping.LevelWarn, "launcher: auth command failed", exitCode, authFailureCause(authErr), sessionID, clientID, launcherType, isTerminal)
			return authErr
		}
	}

	if strings.Contains(invocationCommand, passwordPlaceholder) {
		pwd, readErr := s.resolvePassword(ctx, result, sessionID)
		if readErr != nil {
			s.reportLauncher(ctx, logshipping.LevelWarn, "launcher: resolve credentials failed", readErr, sessionID, clientID, launcherType, isTerminal)
			return fmt.Errorf("resolve credentials: %w", readErr)
		}
		encodedPwd := encodePassword(pwd, client.PasswordEncoding)
		invocationCommand = strings.ReplaceAll(invocationCommand, passwordPlaceholder, encodedPwd)
		s.secrets = []string{pwd, encodedPwd}
	}

	// Some launcher templates read the plaintext cache file in the shell instead of using the placeholder.
	// With zero knowledge there is no cache file: feed the password from 1Password in its place.
	if credentials.IsZeroKnowledge(result.CredentialDelivery) && cachedPasswordRead.MatchString(invocationCommand) {
		pwd, readErr := s.resolvePassword(ctx, result, sessionID)
		if readErr != nil {
			s.reportLauncher(ctx, logshipping.LevelWarn, "launcher: resolve credentials failed", readErr, sessionID, clientID, launcherType, isTerminal)
			return fmt.Errorf("resolve credentials: %w", readErr)
		}
		// base64 keeps any character in the password from breaking the shell quoting around it.
		b64 := base64.StdEncoding.EncodeToString([]byte(pwd))
		invocationCommand = cachedPasswordRead.ReplaceAllLiteralString(invocationCommand, "$(echo "+b64+" | base64 -d)")
		s.secrets = []string{pwd, b64}
	}

	s.reportLauncher(ctx, logshipping.LevelInfo, "launcher: launching client", nil, sessionID, clientID, launcherType, isTerminal)

	switch launcherType {
	case ClientKindGUI:
		exitCode, launchErr := s.executeCommand(cobraCmd, invocationCommand)
		if launchErr != nil {
			s.reportCommandFailure(ctx, launchFailureLevel(launchErr), "launcher: GUI launch failed", exitCode, launchErr, sessionID, clientID, launcherType, isTerminal)
			return launchErr
		}
		s.reportLauncher(ctx, logshipping.LevelInfo, "launcher: client launched", nil, sessionID, clientID, launcherType, isTerminal)
		return nil

	case ClientKindTUI, ClientKindTERMINAL, ClientKindCLI:
		if !headlessTerminalLauncher {
			exitCode, launchErr := s.executeCommand(cobraCmd, invocationCommand)
			if launchErr != nil {
				s.reportCommandFailure(ctx, launchFailureLevel(launchErr), "launcher: interactive launch failed", exitCode, launchErr, sessionID, clientID, launcherType, isTerminal)
				return launchErr
			}
			s.reportLauncher(ctx, logshipping.LevelInfo, "launcher: client launched", nil, sessionID, clientID, launcherType, isTerminal)
			return nil
		}
		combined := invocationCommand
		if authCommand != "" {
			combined = authCommand + " && " + invocationCommand
		}
		wrapped, wrapErr := s.BuildTerminalLaunchCommand(combined)
		if wrapErr != nil {
			s.reportLauncher(ctx, logshipping.LevelWarn, "launcher: build terminal launch command failed", wrapErr, sessionID, clientID, launcherType, isTerminal)
			return fmt.Errorf("build terminal launch command: %w", wrapErr)
		}
		exitCode, launchErr := s.executeCommand(cobraCmd, wrapped)
		if launchErr != nil {
			s.reportCommandFailure(ctx, logshipping.LevelWarn, "launcher: headless launch failed", exitCode, launchErr, sessionID, clientID, launcherType, isTerminal)
			return launchErr
		}
		s.reportLauncher(ctx, logshipping.LevelInfo, "launcher: client launched", nil, sessionID, clientID, launcherType, isTerminal)
		return nil

	default:
		err = fmt.Errorf("unknown client kind %q for %q", launcherType, clientID)
		s.reportLauncher(ctx, logshipping.LevelError, "launcher: unknown launcher kind", err, sessionID, clientID, launcherType, isTerminal)
		return err
	}
}

func (s *ClientStarter) executeCommand(cobraCmd *cobra.Command, command string) (int, error) {
	exitCode, stderr, err := s.RunShellCommand(cobraCmd, command)
	if err != nil {
		return exitCode, fmt.Errorf("failed to start client: %w\n%s", err, stderr)
	}
	if exitCode != 0 {
		return exitCode, fmt.Errorf("client exited with code %d\n%s", exitCode, stderr)
	}
	return exitCode, nil
}

func authFailureCause(authErr error) error {
	cliLine, commandOutput, _ := strings.Cut(authErr.Error(), "\n")
	keptLines, withheld := awsErrorLines(commandOutput)
	causeLines := []string{cliLine}
	if withheld > 0 {
		causeLines = append(causeLines, fmt.Sprintf("[%d output lines withheld]", withheld))
	}
	causeLines = append(causeLines, keptLines...)
	return errors.New(strings.Join(causeLines, "\n"))
}

func findClient(clients []clientapi.LauncherClientModel, id string) (clientapi.LauncherClientModel, bool) {
	for _, c := range clients {
		if c.Id == id {
			return c, true
		}
	}
	return clientapi.LauncherClientModel{}, false
}

func clientDisplayName(clients []clientapi.LauncherClientModel, id string) string {
	if c, ok := findClient(clients, id); ok && strings.TrimSpace(c.DisplayName) != "" {
		return c.DisplayName
	}
	return id
}

// ResetCredentialsCommandPrefix is the CLI command (without the session ID) that resets a session's credentials.
const ResetCredentialsCommandPrefix = "apono access reset-credentials "

type CredentialsAlreadyViewedError struct {
	SessionID  string
	ClientName string
}

func (e *CredentialsAlreadyViewedError) ResetCommand() string {
	return ResetCredentialsCommandPrefix + e.SessionID
}

func (e *CredentialsAlreadyViewedError) Message(resetCommand string) string {
	return fmt.Sprintf("You have already viewed these credentials manually. To connect via %s, please reset them by running %s", e.ClientName, resetCommand)
}

func (e *CredentialsAlreadyViewedError) Error() string {
	msg := e.Message("`" + e.ResetCommand() + "`")
	return strings.ToLower(msg[:1]) + msg[1:]
}

func CheckCredentialsConsumedElsewhere(result *ClientFetchResult, sessionID, clientID string) *CredentialsAlreadyViewedError {
	if result.ConsumedBy == "" || result.ConsumedBy == aponoapi.ConsumedByAponoCli {
		return nil
	}
	// Zero knowledge: the password is read from 1Password on every use, not a one-time copy from Apono,
	// so another client having viewed it does not matter.
	if credentials.IsZeroKnowledge(result.CredentialDelivery) {
		return nil
	}
	return &CredentialsAlreadyViewedError{SessionID: sessionID, ClientName: clientDisplayName(result.Clients, clientID)}
}

func availableIDs(clients []clientapi.LauncherClientModel) string {
	ids := make([]string, 0, len(clients))
	for _, c := range clients {
		ids = append(ids, c.Id)
	}
	sort.Strings(ids)
	if len(ids) == 0 {
		return "(none)"
	}
	return strings.Join(ids, ", ")
}

func runShellCommand(cobraCmd *cobra.Command, command string) (exitCode int, stderrTail string, err error) {
	if strings.TrimSpace(command) == "" {
		return 0, "", fmt.Errorf("empty client command")
	}

	var stderr bytes.Buffer
	cmd := exec.CommandContext(cobraCmd.Context(), "sh", "-c", command)
	cmd.Stdout = cobraCmd.OutOrStdout()
	cmd.Stdin = cobraCmd.InOrStdin()
	cmd.Stderr = &stderr

	err = cmd.Run()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode(), stderr.String(), nil
		}
		return -1, stderr.String(), err
	}
	return 0, stderr.String(), nil
}

func isRunningInTerminal() bool {
	return terminal.IsRunning(os.Stdin)
}

func (s *ClientStarter) reportLauncher(ctx context.Context, level, message string, cause error, sessionID, clientID, launcherType string, isTerminal bool) {
	if s.Report == nil {
		return
	}
	fields := launcherFields(sessionID, clientID, launcherType, isTerminal)
	if cause != nil {
		fields[fieldError] = withoutSecrets(cause, s.secrets).Error()
	}
	s.Report(ctx, level, message, fields)
}

func (s *ClientStarter) reportFetchFailure(ctx context.Context, cause error, sessionID, clientID string, isTerminal bool) {
	if s.Report == nil {
		return
	}
	fields := launcherFields(sessionID, clientID, "", isTerminal)
	fields[fieldError] = withoutSecrets(cause, s.secrets).Error()
	fields[aponoapi.FailureFieldHTTPStatus], fields[aponoapi.FailureFieldReason] = aponoapi.FailureFields(cause)
	s.Report(ctx, logshipping.LevelWarn, "launcher: fetch session details failed", fields)
}

func (s *ClientStarter) reportCommandFailure(ctx context.Context, level, message string, exitCode int, cause error, sessionID, clientID, launcherType string, isTerminal bool) {
	if s.Report == nil {
		return
	}
	fields := launcherFields(sessionID, clientID, launcherType, isTerminal)
	fields[fieldExitCode] = strconv.Itoa(exitCode)
	if cause != nil {
		fields[fieldError] = withoutSecrets(cause, s.secrets).Error()
	}
	s.Report(ctx, level, message, fields)
}

func launchFailureLevel(cause error) string {
	if cause == nil {
		return logshipping.LevelError
	}
	message := strings.ToLower(cause.Error())
	for _, marker := range missingClientMarkers {
		if strings.Contains(message, marker) {
			return logshipping.LevelWarn
		}
	}
	return logshipping.LevelError
}

func launcherFields(sessionID, clientID, launcherType string, isTerminal bool) map[string]string {
	return map[string]string{
		fieldAccessSessionID: sessionID,
		fieldClientID:        clientID,
		fieldLauncherType:    launcherType,
		fieldIsTerminal:      strconv.FormatBool(isTerminal),
	}
}
