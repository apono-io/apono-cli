package aponoapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
)

// userSessionOnePassword holds the 1Password fields of GET /api/client/v1/user-session.
// The generated UserSessionClientModel does not have them yet, so they are read from the raw body.
type userSessionOnePassword struct {
	SignInDomain *string `json:"sign_in_domain"`
	Account      struct {
		OnePasswordAccountUUID *string `json:"one_password_account_uuid"`
	} `json:"account"`
}

// GetOnePasswordAccount returns the 1Password account the user's Apono account is linked to, as the
// value the 1Password SDK accepts: the sign-in domain (my-team.1password.com) or else the account UUID.
// It returns "" when the Apono account is not linked to 1Password.
func GetOnePasswordAccount(ctx context.Context, client *AponoClient) (string, error) {
	_, resp, err := client.ClientAPI.UserSessionAPI.GetUserSession(ctx).Execute()
	if err != nil {
		return "", fmt.Errorf("get user session: %w", err)
	}
	if resp == nil || resp.Body == nil {
		return "", nil
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("read user session: %w", err)
	}
	return parseOnePasswordAccount(body)
}

func parseOnePasswordAccount(body []byte) (string, error) {
	var session userSessionOnePassword
	if err := json.Unmarshal(body, &session); err != nil {
		return "", fmt.Errorf("parse user session: %w", err)
	}
	if session.SignInDomain != nil && *session.SignInDomain != "" {
		return *session.SignInDomain, nil
	}
	if uuid := session.Account.OnePasswordAccountUUID; uuid != nil {
		return *uuid, nil
	}
	return "", nil
}
