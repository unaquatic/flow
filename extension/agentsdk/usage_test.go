package agentsdk

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/unaquatic/flow/agent"
)

// keychain returns a Keychain that holds secret, when it is not empty, as
// the item of every service, and records the service it was asked for.
func keychain(secret string, asked *string) func(context.Context, string) ([]byte, error) {
	return func(_ context.Context, service string) ([]byte, error) {
		if asked != nil {
			*asked = service
		}
		if secret == "" {
			return nil, fs.ErrNotExist
		}
		return []byte(secret), nil
	}
}

// keptLogin returns a stored login with token, expiring at expires
// (milliseconds since the epoch), on plan.
func keptLogin(token string, expires int64, plan string) string {
	return fmt.Sprintf(`{"claudeAiOauth":{"accessToken":%q,"refreshToken":"refresh","expiresAt":%d,"scopes":["user:inference","user:profile"],"subscriptionType":%q}}`,
		token, expires, plan)
}

func TestKeychainService(t *testing.T) {
	for _, tt := range []struct {
		environ []string
		want    string
	}{
		{nil, DefaultKeychainService},
		{[]string{"CLAUDE_CONFIG_DIR="}, DefaultKeychainService},
		{[]string{"CLAUDE_CONFIG_DIR=/tmp/profile-a"}, DefaultKeychainService + "-3166aa7a"},
	} {
		if got := (Options{Environ: tt.environ}).KeychainService(); got != tt.want {
			t.Errorf("KeychainService with %q = %q, want %q", tt.environ, got, tt.want)
		}
	}
}

// TestReadLogin checks that ReadLogin tries the Keychain, then the
// credentials file, then the environment token, and that an environment
// API key or a missing login yields agent.ErrNoSubscription.
func TestReadLogin(t *testing.T) {
	errLocked := errors.New("keychain locked")
	tests := []struct {
		name     string
		keychain string
		file     string
		env      []string
		readErr  error
		want     Login
		wantErr  error
	}{
		{name: "keychain", keychain: keptLogin("from-keychain", 1, "max"), file: keptLogin("from-file", 2, "pro"),
			want: Login{AccessToken: "from-keychain", ExpiresAt: 1, SubscriptionType: "max"}},
		{name: "credentials file", file: keptLogin("from-file", 2, "pro"),
			want: Login{AccessToken: "from-file", ExpiresAt: 2, SubscriptionType: "pro"}},
		{name: "environment token", env: []string{OAuthTokenEnv + "=from-env"}, want: Login{AccessToken: "from-env"}},
		{name: "no login", wantErr: agent.ErrNoSubscription},
		{name: "logged out", keychain: `{"mcpOAuth":{}}`, wantErr: agent.ErrNoSubscription},
		{name: "api key", keychain: keptLogin("from-keychain", 1, "max"), env: []string{KeyEnvs[0] + "=sk-x"},
			wantErr: agent.ErrNoSubscription},
		{name: "keychain fails", readErr: errLocked, file: keptLogin("from-file", 2, "pro"), wantErr: errLocked},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if tt.file != "" {
				if err := os.WriteFile(filepath.Join(dir, CredentialsFile), []byte(tt.file), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var asked string
			read := keychain(tt.keychain, &asked)
			if tt.readErr != nil {
				read = func(context.Context, string) ([]byte, error) { return nil, tt.readErr }
			}
			o := Options{Environ: append([]string{"CLAUDE_CONFIG_DIR=" + dir}, tt.env...), Keychain: read}
			got, err := o.ReadLogin(t.Context())
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("ReadLogin error = %v, want %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("ReadLogin = %+v, want %+v", got, tt.want)
			}
			if tt.readErr == nil && tt.wantErr == nil && tt.env == nil && asked != o.KeychainService() {
				t.Errorf("asked the Keychain for %q, want %q", asked, o.KeychainService())
			}
		})
	}
}

// TestSubscriptionUsage checks that the provider reports the login's
// usage and plan, and that an expired login fails without a request.
func TestSubscriptionUsage(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Header.Get("Authorization") != "Bearer kept" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"five_hour":{"utilization":48,"resets_at":null},"seven_day":{"utilization":19,"resets_at":null}}`)
	}))
	defer server.Close()
	provider := func(login string) *Provider {
		return &Provider{ID: ProviderID, Sessions: NewSessions(Options{
			Environ: []string{}, ConfigDir: t.TempDir(), Keychain: keychain(login, nil), UsageURL: server.URL,
		})}
	}

	later := time.Now().Add(time.Hour).UnixMilli()
	got, err := provider(keptLogin("kept", later, "max")).SubscriptionUsage(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got.Plan != "max" || len(got.Limits) != 2 || got.Limits[0] != (agent.UsageLimit{Name: "Current session", Used: 48}) {
		t.Errorf("SubscriptionUsage = %+v, want the response's limits of the login's plan", got)
	}

	requests = 0
	earlier := time.Now().Add(-time.Minute).UnixMilli()
	if _, err := provider(keptLogin("kept", earlier, "max")).SubscriptionUsage(t.Context()); !errors.Is(err, ErrLoginExpired) || requests != 0 {
		t.Errorf("expired login: error = %v after %d requests, want ErrLoginExpired and none", err, requests)
	}
	if _, err := provider("").SubscriptionUsage(t.Context()); !errors.Is(err, agent.ErrNoSubscription) {
		t.Errorf("no login: error = %v, want agent.ErrNoSubscription", err)
	}
}
