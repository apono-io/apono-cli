package aponoapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/apono-io/apono-sdk-go"
	"golang.org/x/oauth2"

	"github.com/apono-io/apono-cli/pkg/build"
	"github.com/apono-io/apono-cli/pkg/clientapi"
	"github.com/apono-io/apono-cli/pkg/config"
)

const (
	authorizationHeaderKey = "Authorization"
)

var (
	ErrProfileNotExists  = errors.New("profile not exists")
	ErrNoProfiles        = errors.New("no profiles configured, run `apono login` to create a profile")
	ErrorNoActiveProfile = errors.New("no active profile configured, run `apono login` to create a profile")
)

type AponoClient struct {
	*apono.APIClient
	ClientAPI *clientapi.APIClient
	Session   *Session

	onePasswordAccount string
}

type Session struct {
	AccountID string
	UserID    string
}

func CreateClient(ctx context.Context, profileName string) (*AponoClient, error) {
	sessionCfg, err := getSessionConfig(profileName)
	if err != nil {
		return nil, err
	}

	oauthToken := &sessionCfg.Token
	personalToken := sessionCfg.PersonalToken
	var httpClient *http.Client

	if personalToken == "" {
		ts := NewRefreshableTokenSource(ctx, sessionCfg.GetOAuth2Config(), oauthToken, func(t *oauth2.Token) error {
			return saveOAuthToken(profileName, t)
		})
		httpClient = oauth2.NewClient(ctx, ts)
	} else {
		httpClient = HTTPClientWithPersonalToken(personalToken)
	}

	endpointURL, err := url.Parse(sessionCfg.ApiURL)
	if err != nil {
		return nil, fmt.Errorf("failed parsing url %s with error: %w", sessionCfg.ApiURL, err)
	}

	adminAPIClientCfg := apono.NewConfiguration()
	adminAPIClientCfg.Scheme = endpointURL.Scheme
	adminAPIClientCfg.Host = endpointURL.Host
	adminAPIClientCfg.UserAgent = fmt.Sprintf("apono-cli/%s (%s; %s)", build.Version, build.Commit, build.Date)
	adminAPIClientCfg.HTTPClient = WithUnsupportedAccountCheck(httpClient)

	client := apono.NewAPIClient(adminAPIClientCfg)
	if err != nil {
		return nil, fmt.Errorf("failed to create apono client: %w", err)
	}

	if err != nil {
		return nil, fmt.Errorf("failed to create clientapi client: %w", err)
	}

	clientAPI := CreateClientAPI(endpointURL, httpClient)

	return &AponoClient{
		APIClient: client,
		ClientAPI: clientAPI,
		Session: &Session{
			AccountID: sessionCfg.AccountID,
			UserID:    sessionCfg.UserID,
		},
	}, nil
}

// getSessionConfig resolves the session to use for this invocation. An
// explicit --profile flag always wins; otherwise a token in the environment
// takes precedence over the persisted config, so that an environment-provided
// credential is honored even when a stale profile exists on disk.
func getSessionConfig(profileName string) (*config.SessionConfig, error) {
	if profileName == "" {
		if envCfg := config.GetSessionConfigFromEnv(); envCfg != nil {
			return envCfg, nil
		}
	}

	return config.GetProfileByName(config.ProfileName(profileName))
}

func CreateClientAPI(endpointURL *url.URL, httpClient *http.Client) *clientapi.APIClient {
	clientAPIClientCfg := clientapi.NewConfiguration()
	clientAPIClientCfg.Scheme = endpointURL.Scheme
	clientAPIClientCfg.Host = endpointURL.Host
	clientAPIClientCfg.UserAgent = fmt.Sprintf("apono-cli/%s (%s; %s)", build.Version, build.Commit, build.Date)
	clientAPIClientCfg.HTTPClient = WithUnsupportedAccountCheck(httpClient)
	clientAPI := clientapi.NewAPIClient(clientAPIClientCfg)
	return clientAPI
}

func saveOAuthToken(profileName string, t *oauth2.Token) error {
	cfg, err := config.Get()
	if err != nil {
		return err
	}

	sessionCfg := cfg.Auth.Profiles[config.ProfileName(profileName)]
	sessionCfg.Token = *t
	cfg.Auth.Profiles[config.ProfileName(profileName)] = sessionCfg
	return config.Save(cfg)
}

func HTTPClientWithPersonalToken(personalToken string) *http.Client {
	client := &http.Client{
		Transport: &CustomHeaderTransport{
			Transport:   http.DefaultTransport,
			HeaderKey:   authorizationHeaderKey,
			HeaderValue: fmt.Sprintf("Bearer %s", personalToken),
		},
	}

	return client
}

type CustomHeaderTransport struct {
	Transport   http.RoundTripper
	HeaderKey   string
	HeaderValue string
}

func (t *CustomHeaderTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req.Header.Set(t.HeaderKey, t.HeaderValue)
	return t.Transport.RoundTrip(req)
}
