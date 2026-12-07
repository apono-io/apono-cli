package aponoapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

type userSessionOnePassword struct {
	SignInDomain string `json:"sign_in_domain"`
	Account      struct {
		OnePasswordAccountUUID string `json:"one_password_account_uuid"`
	} `json:"account"`
}

func GetOnePasswordAccount(ctx context.Context, client *AponoClient) (string, error) {
	client.onePasswordAccountMu.Lock()
	defer client.onePasswordAccountMu.Unlock()

	if client.onePasswordAccount != "" {
		return client.onePasswordAccount, nil
	}

	_, resp, err := client.ClientAPI.UserSessionAPI.GetUserSession(ctx).Execute()
	if err != nil {
		return "", fmt.Errorf("failed to get the 1Password account from Apono: %w", err)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("failed to read the user session from Apono: %w", err)
	}

	var session userSessionOnePassword
	if err = json.Unmarshal(body, &session); err != nil {
		return "", fmt.Errorf("failed to parse the user session from Apono: %w", err)
	}

	account := strings.TrimSpace(session.Account.OnePasswordAccountUUID)
	if account == "" {
		account = strings.TrimSpace(session.SignInDomain)
	}
	if account == "" {
		return "", errors.New("no 1Password account is linked to this Apono account")
	}

	client.onePasswordAccount = account

	return account, nil
}
