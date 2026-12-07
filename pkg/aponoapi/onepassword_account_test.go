package aponoapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
)

const (
	userSessionPath  = "/api/client/v1/session"
	testAccountUUID  = "ACCOUNTUUID"
	testSignInDomain = "example.1password.com"
)

type userSessionResponse struct {
	status    int
	errorCode string
	body      string
}

func userSessionBody(accountUUID, signInDomain string) string {
	quoteOrNull := func(value string) string {
		if value == "" {
			return "null"
		}
		return strconv.Quote(value)
	}
	return `{"user":{"id":"u1","name":"User","email":"user@example.com"},` +
		`"account":{"id":"acc-1","name":"Example","plan":"enterprise","one_password_account_uuid":` + quoteOrNull(accountUUID) + `},` +
		`"settings":{"require_duration_for_access_request":false,"mfa_enabled_for_account":false,"request_custom_fields":[],"enable_ai_features":false},` +
		`"federated":true,"sign_in_domain":` + quoteOrNull(signInDomain) + `}`
}

func newUserSessionServer(t *testing.T, responses []userSessionResponse, requests *atomic.Int32) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != userSessionPath {
			http.NotFound(w, r)
			return
		}
		index := int(requests.Add(1)) - 1
		response := responses[min(index, len(responses)-1)]
		if response.errorCode != "" {
			w.Header().Set(errorCodeHeader, response.errorCode)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(response.status)
		_, _ = w.Write([]byte(response.body))
	}))
	t.Cleanup(server.Close)
	return server
}

func TestGetOnePasswordAccount(t *testing.T) {
	found := func(accountUUID, signInDomain string) userSessionResponse {
		return userSessionResponse{status: http.StatusOK, body: userSessionBody(accountUUID, signInDomain)}
	}

	tests := []struct {
		name         string
		responses    []userSessionResponse
		concurrent   bool
		want         []string
		wantRequests int32
		checkErr     func(t *testing.T, err error)
	}{
		{
			name:         "account uuid wins, fetched once",
			responses:    []userSessionResponse{found(testAccountUUID, testSignInDomain)},
			want:         []string{testAccountUUID, testAccountUUID},
			wantRequests: 1,
		},
		{
			name:         "sign-in domain when the uuid is missing",
			responses:    []userSessionResponse{found("", testSignInDomain)},
			want:         []string{testSignInDomain},
			wantRequests: 1,
		},
		{
			name:         "no account from the server",
			responses:    []userSessionResponse{found("", "")},
			want:         []string{""},
			wantRequests: 1,
			checkErr: func(t *testing.T, err error) {
				if want := "no 1Password account is linked to this Apono account"; err.Error() != want {
					t.Fatalf("got %q, want %q", err.Error(), want)
				}
			},
		},
		{
			name: "a failure is not cached",
			responses: []userSessionResponse{
				{status: http.StatusInternalServerError, body: `{}`},
				found(testAccountUUID, ""),
			},
			want:         []string{"", testAccountUUID},
			wantRequests: 2,
		},
		{
			name:         "unsupported account passes through",
			responses:    []userSessionResponse{{status: http.StatusForbidden, errorCode: unsupportedAccountErrorCode, body: `{"message":"blocked"}`}},
			want:         []string{""},
			wantRequests: 1,
			checkErr: func(t *testing.T, err error) {
				var unsupportedErr *UnsupportedAccountError
				if !errors.As(err, &unsupportedErr) || unsupportedErr.Message != "blocked" {
					t.Fatalf("expected UnsupportedAccountError with the server message, got %v", err)
				}
			},
		},
		{
			name:         "concurrent callers share one request",
			responses:    []userSessionResponse{found(testAccountUUID, "")},
			concurrent:   true,
			want:         slices.Repeat([]string{testAccountUUID}, 20),
			wantRequests: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var requests atomic.Int32
			server := newUserSessionServer(t, tt.responses, &requests)

			serverURL, err := url.Parse(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			client := &AponoClient{ClientAPI: CreateClientAPI(serverURL, &http.Client{})}
			if got := requests.Load(); got != 0 {
				t.Fatalf("expected no request before the first lookup, got %d", got)
			}

			got := make([]string, len(tt.want))
			errs := make([]error, len(tt.want))
			lookup := func(i int) {
				got[i], errs[i] = GetOnePasswordAccount(context.Background(), client)
			}
			if tt.concurrent {
				var wg sync.WaitGroup
				for i := range tt.want {
					wg.Go(func() { lookup(i) })
				}
				wg.Wait()
			} else {
				for i := range tt.want {
					lookup(i)
				}
			}

			for i, want := range tt.want {
				if want == "" {
					if errs[i] == nil {
						t.Fatalf("call %d: expected an error, got %q", i, got[i])
					}
					continue
				}
				if errs[i] != nil || got[i] != want {
					t.Fatalf("call %d: got %q, %v, want %q", i, got[i], errs[i], want)
				}
			}
			if gotRequests := requests.Load(); gotRequests != tt.wantRequests {
				t.Fatalf("expected %d requests, got %d", tt.wantRequests, gotRequests)
			}
			if tt.checkErr != nil {
				tt.checkErr(t, errs[0])
			}
		})
	}
}
