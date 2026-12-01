package aponoapi

import "testing"

func TestParseOnePasswordAccount(t *testing.T) {
	cases := map[string]struct {
		body string
		want string
	}{
		"sign-in domain wins": {
			body: `{"sign_in_domain":"team.1password.com","account":{"one_password_account_uuid":"UUID123"}}`,
			want: "team.1password.com",
		},
		"account uuid when no domain": {
			body: `{"sign_in_domain":null,"account":{"one_password_account_uuid":"UUID123"}}`,
			want: "UUID123",
		},
		"not linked to 1Password": {
			body: `{"federated":false,"account":{"id":"a"}}`,
			want: "",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := parseOnePasswordAccount([]byte(tc.body))
			if err != nil || got != tc.want {
				t.Errorf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}
