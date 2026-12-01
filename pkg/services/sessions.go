package services

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/apono-io/apono-cli/pkg/aponoapi"
	"github.com/apono-io/apono-cli/pkg/clientapi"
	"github.com/apono-io/apono-cli/pkg/connect"
	"github.com/apono-io/apono-cli/pkg/credentials"
	"github.com/apono-io/apono-cli/pkg/styles"
	"github.com/apono-io/apono-cli/pkg/utils"

	"github.com/gookit/color"
	"github.com/gosuri/uitable"
	"github.com/spf13/cobra"
)

const (
	CliOutputFormat          = "cli"
	LinkOutputFormat         = "link"
	InstructionsOutputFormat = "instructions"
	JSONOutputFormat         = "json"
	newCredentialsStatus     = "new"
	credentialsResetMaxWait  = 30 * time.Second
)

type CustomInstructionMessage = string

func PrintAccessSessions(cmd *cobra.Command, sessions []clientapi.AccessSessionClientModel, format *utils.Format) error {
	switch *format {
	case utils.TableFormat:
		table := generateSessionsTable(sessions)

		_, err := fmt.Fprintln(cmd.OutOrStdout(), table)
		return err
	case utils.JSONFormat:
		return utils.PrintObjectsAsJSON(cmd.OutOrStdout(), sessions)
	case utils.YamlFormat:
		return utils.PrintObjectsAsYaml(cmd.OutOrStdout(), sessions)
	default:
		return fmt.Errorf("unsupported output format")
	}
}

func generateSessionsTable(sessions []clientapi.AccessSessionClientModel) *uitable.Table {
	table := uitable.New()
	table.AddRow("ID", "NAME", "INTEGRATION NAME", "INTEGRATION TYPE", "TYPE")
	for _, session := range sessions {
		table.AddRow(session.Id, session.Name, session.Integration.Name, session.Integration.Type, session.Type.Name)
	}

	return table
}

func ListAccessSessions(ctx context.Context, client *aponoapi.AponoClient, integrationIds []string, bundleIds []string, requestIds []string) ([]clientapi.AccessSessionClientModel, error) {
	return utils.GetAllPages(ctx, client, func(ctx context.Context, client *aponoapi.AponoClient, skip int32) ([]clientapi.AccessSessionClientModel, *clientapi.PaginationClientInfoModel, error) {
		listSessionsRequest := client.ClientAPI.AccessSessionsAPI.ListAccessSessions(ctx).Skip(skip)
		if integrationIds != nil {
			listSessionsRequest = listSessionsRequest.IntegrationId(integrationIds)
		}
		if bundleIds != nil {
			listSessionsRequest = listSessionsRequest.BundleId(bundleIds)
		}
		if requestIds != nil {
			listSessionsRequest = listSessionsRequest.RequestId(requestIds)
		}

		resp, _, err := listSessionsRequest.Execute()
		if err != nil {
			return nil, nil, err
		}

		return resp.Data, &resp.Pagination, nil
	})
}

func ExecuteAccessDetails(cobraCmd *cobra.Command, client *aponoapi.AponoClient, session *clientapi.AccessSessionClientModel) error {
	if err := checkCliExecutable(session); err != nil {
		return err
	}

	accessDetails, resp, err := client.ClientAPI.AccessSessionsAPI.GetAccessSessionAccessDetails(cobraCmd.Context(), session.Id).
		ConsumedBy(aponoapi.ConsumedByAponoCli).
		Execute()
	if err != nil {
		classifiedErr := connect.ClassifyAccessDetailsError(cobraCmd.Context(), client, session.Id, err, resp)
		var unavailableErr *aponoapi.AccessSessionUnavailableError
		if errors.As(classifiedErr, &unavailableErr) {
			return classifiedErr
		}
		return fmt.Errorf("error getting access details for session id %s: %w", session.Id, classifiedErr)
	}

	delivery := connect.SessionCredentialDelivery(accessDetails, session.Id)
	return fillAndExecute(cobraCmd, client, session, accessDetails.GetCli(), delivery)
}

// ExecuteCliCommand runs a session's cli command (interactive "Connect"). delivery is the session's
// credential delivery; for zero knowledge the password is read from 1Password before running.
func ExecuteCliCommand(cobraCmd *cobra.Command, client *aponoapi.AponoClient, session *clientapi.AccessSessionClientModel, command string, delivery *clientapi.CredentialDeliveryClientModel) error {
	if err := checkCliExecutable(session); err != nil {
		return err
	}
	return fillAndExecute(cobraCmd, client, session, command, delivery)
}

// fillAndExecute is shared by `access use --run` and the interactive "Connect" option.
func fillAndExecute(cobraCmd *cobra.Command, client *aponoapi.AponoClient, session *clientapi.AccessSessionClientModel, command string, delivery *clientapi.CredentialDeliveryClientModel) error {
	// Zero knowledge: the backend returns the command with a placeholder; fill it from 1Password, in memory only.
	ctx := credentials.WithAccountLookup(cobraCmd.Context(), func(ctx context.Context) (string, error) {
		return aponoapi.GetOnePasswordAccount(ctx, client)
	})
	cliCommand, secrets, err := credentials.FillCommand(ctx, delivery, command, credentials.Resolve)
	if err != nil {
		return err
	}

	command, err = resolveKubeCliCommand(cobraCmd, client, session, cliCommand)
	if err != nil {
		return credentials.Redact(err, secrets)
	}

	// executeCommand puts the command in its error message; never let the resolved secret reach the terminal or logs.
	return credentials.Redact(executeCommand(cobraCmd, command), secrets)
}

func ResetSessionCredentials(ctx context.Context, client *aponoapi.AponoClient, sessionID string) error {
	_, _, err := client.ClientAPI.AccessSessionsAPI.ResetAccessSessionCredentials(ctx, sessionID).Execute()
	if err != nil {
		return err
	}

	startTime := time.Now()
	for {
		session, _, err := client.ClientAPI.AccessSessionsAPI.GetAccessSession(ctx, sessionID).Execute()
		if err != nil {
			return fmt.Errorf("access session with id %s not found", sessionID)
		}

		if session.Credentials.IsSet() && strings.EqualFold(session.Credentials.Get().Status, newCredentialsStatus) {
			return nil
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}

		if time.Now().After(startTime.Add(credentialsResetMaxWait)) {
			return fmt.Errorf("timeout while waiting for credentials to reset")
		}
	}
}

func checkCliExecutable(session *clientapi.AccessSessionClientModel) error {
	if runtime.GOOS == "windows" {
		return errors.New("executing cli commands is not supported on windows")
	}
	if !utils.Contains(session.ConnectionMethods, CliOutputFormat) {
		return fmt.Errorf("session %s does not support cli access", session.Id)
	}
	return nil
}

func executeCommand(cobraCmd *cobra.Command, command string) error {
	if command == "" {
		return errors.New("cannot execute empty command")
	}

	var stderr bytes.Buffer
	cmd := exec.CommandContext(cobraCmd.Context(), "sh", "-c", command)
	cmd.Stdout = cobraCmd.OutOrStdout()
	cmd.Stdin = cobraCmd.InOrStdin()
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err != nil {
		return fmt.Errorf("error executing command:\n%s\n%s", command, stderr.String())
	}

	return nil
}

func GetSessionDetails(ctx context.Context, client *aponoapi.AponoClient, sessionID string, outputFormat string) (string, CustomInstructionMessage, error) {
	accessDetails, resp, err := client.ClientAPI.AccessSessionsAPI.GetAccessSessionAccessDetails(ctx, sessionID).
		ConsumedBy(aponoapi.ConsumedByAponoCli).
		Execute()
	if err != nil {
		return "", "", connect.ClassifyAccessDetailsError(ctx, client, sessionID, err, resp)
	}

	return RenderAccessDetails(accessDetails, outputFormat)
}

func RenderAccessDetails(accessDetails *clientapi.AccessSessionDetailsClientModel, outputFormat string) (string, CustomInstructionMessage, error) {
	var output string
	var customInstructionMessage CustomInstructionMessage
	switch outputFormat {
	case CliOutputFormat:
		output = *accessDetails.Cli.Get()
	case LinkOutputFormat:
		link := accessDetails.GetLink()
		output = link.GetUrl()
	case InstructionsOutputFormat:
		output = accessDetails.Instructions.Plain
		if accessDetails.Instructions.HasCustomMessage() {
			customInstructionMessage = accessDetails.Instructions.GetCustomMessage()
		}
	case JSONOutputFormat:
		outputBytes, err := json.Marshal(accessDetails.Json)
		if err != nil {
			return "", "", err
		}
		output = string(outputBytes)
	}

	return output, customInstructionMessage, nil
}

func ShouldSuggestCredentialsReset(session *clientapi.AccessSessionClientModel) bool {
	if !session.Credentials.IsSet() {
		return false
	}

	credentials := session.Credentials.Get()
	return !strings.EqualFold(credentials.Status, newCredentialsStatus) && credentials.CanReset
}

func PrintCustomInstructionMessage(cmd *cobra.Command, customInstructionMessage CustomInstructionMessage) error {
	if customInstructionMessage == "" {
		return nil
	}

	_, err := fmt.Fprintf(cmd.OutOrStdout(), "\n%s Message from your admin: %s\n", styles.NoticeMsgPrefix, color.Green.Sprint(customInstructionMessage))
	return err
}
