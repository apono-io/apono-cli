package connect

import (
	"context"

	"github.com/apono-io/apono-cli/pkg/aponoapi"
	"github.com/apono-io/apono-cli/pkg/clientapi"
	"github.com/apono-io/apono-cli/pkg/credentials"
	"github.com/apono-io/apono-cli/pkg/utils"
)

const CliClientID = "cli"

type ClientFetchResult struct {
	Clients    []clientapi.LauncherClientModel
	ConsumedBy string
	// CredentialDelivery is set when the secret is not in the response and must be read from a provider (zero knowledge).
	CredentialDelivery *clientapi.CredentialDeliveryClientModel
}

func FetchAccessDetails(ctx context.Context, apiClient *aponoapi.AponoClient, sessionID string) (*clientapi.AccessSessionDetailsClientModel, error) {
	details, resp, err := apiClient.ClientAPI.AccessSessionsAPI.
		GetAccessSessionAccessDetails(ctx, sessionID).
		ConsumedBy(aponoapi.ConsumedByAponoCli).
		Execute()
	if err != nil {
		return nil, ClassifyAccessDetailsError(ctx, apiClient, sessionID, err, resp)
	}
	return details, nil
}

func BuildClientFetchResult(details *clientapi.AccessSessionDetailsClientModel) *ClientFetchResult {
	clients := details.Launchers
	if cli := utils.FromNullableString(details.Cli); cli != "" {
		clients = append(clients, clientapi.LauncherClientModel{
			Id:                CliClientID,
			LauncherType:      ClientKindCLI,
			InvocationCommand: cli,
		})
	}
	return &ClientFetchResult{
		Clients:            clients,
		ConsumedBy:         utils.FromNullableString(details.ConsumedBy),
		CredentialDelivery: details.GetCredentialDelivery(),
	}
}

func FetchClients(ctx context.Context, apiClient *aponoapi.AponoClient, sessionID string) (*ClientFetchResult, error) {
	details, err := FetchAccessDetails(ctx, apiClient, sessionID)
	if err != nil {
		return nil, err
	}
	return BuildSessionClientFetchResult(details, sessionID), nil
}

// BuildSessionClientFetchResult is BuildClientFetchResult plus the session's credential delivery.
// Every launch path (command line and interactive) must use it so they all read zero-knowledge
// credentials the same way.
func BuildSessionClientFetchResult(details *clientapi.AccessSessionDetailsClientModel, sessionID string) *ClientFetchResult {
	result := BuildClientFetchResult(details)
	result.CredentialDelivery = SessionCredentialDelivery(details, sessionID)
	return result
}

// SessionCredentialDelivery returns how the session's secret must be obtained: the server's
// credential_delivery, or (POC) a forced zero-knowledge delivery from ~/.apono/zk-poc.json.
func SessionCredentialDelivery(details *clientapi.AccessSessionDetailsClientModel, sessionID string) *clientapi.CredentialDeliveryClientModel {
	if delivery := details.GetCredentialDelivery(); delivery != nil {
		return delivery
	}
	// POC: let a session on an account without zero knowledge read its password from 1Password.
	return credentials.POCForcedDelivery(sessionID)
}
