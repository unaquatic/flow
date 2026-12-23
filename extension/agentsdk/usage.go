package agentsdk

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/unaquatic/flow/agent"
	"github.com/unaquatic/flow/extension/protocol/login/codeflow"
)

// DefaultKeychainService is the service under which the macOS Keychain
// stores the login for the default configuration directory.
const DefaultKeychainService = "Claude Code-credentials"

// CredentialsFile is the file that holds the login in the configuration
// directory where no macOS Keychain is available.
const CredentialsFile = ".credentials.json"

// OAuthTokenEnv names the environment variable whose OAuth token
// authorizes requests when no stored login exists.
const OAuthTokenEnv = "CLAUDE_CODE_OAUTH_TOKEN"

// KeyEnvs names the environment variables that hold an API key. When one
// is set, claude uses that key instead of a subscription login, as it
// always does in the SDK's mode.
var KeyEnvs = []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"}

// ErrLoginExpired reports a claude login whose token has expired. The
// claude command renews it on its next run; flow does not, because the
// renewed token is kept by claude.
var ErrLoginExpired = errors.New("claude login expired")

// Login is a stored claude OAuth login.
type Login struct {
	// AccessToken authorizes the account's requests.
	AccessToken string `json:"accessToken"`
	// ExpiresAt is when AccessToken expires, in milliseconds since the
	// epoch, or zero when it does not.
	ExpiresAt int64 `json:"expiresAt"`
	// SubscriptionType names the account's plan, such as "pro", or is
	// empty when the login does not name one.
	SubscriptionType string `json:"subscriptionType"`
}

// Expired reports whether l's token has expired by now.
func (l Login) Expired(now time.Time) bool {
	return l.ExpiresAt > 0 && !now.Before(time.UnixMilli(l.ExpiresAt))
}

// KeychainService returns the Keychain service holding the login for the
// processes. It is DefaultKeychainService, or when CLAUDE_CONFIG_DIR is
// set, that name followed by a dash and the first 8 hex digits of the
// SHA-256 of the directory, matching claude's own naming.
func (o Options) KeychainService() string {
	dir := o.getenv("CLAUDE_CONFIG_DIR")
	if dir == "" {
		return DefaultKeychainService
	}
	sum := sha256.Sum256([]byte(dir))
	return DefaultKeychainService + "-" + hex.EncodeToString(sum[:4])
}

// ReadKeychain returns the secret of the generic password item of the macOS
// Keychain whose service is service, as the security command prints it. It
// reports fs.ErrNotExist when there is no such item, and when not on macOS,
// which alone has the Keychain.
func ReadKeychain(ctx context.Context, service string) ([]byte, error) {
	if runtime.GOOS != "darwin" {
		return nil, fs.ErrNotExist
	}
	out, err := exec.CommandContext(ctx, "/usr/bin/security", "find-generic-password", "-s", service, "-w").Output()
	// The security command exits with 44, errSecItemNotFound, when the
	// Keychain holds no such item.
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok && exitErr.ExitCode() == 44 {
		return nil, fs.ErrNotExist
	}
	if err != nil {
		return nil, fmt.Errorf("read keychain item %s: %w", service, err)
	}
	return bytes.TrimSpace(out), nil
}

// ReadLogin finds the login for the processes, trying the Keychain item
// named by KeychainService, then CredentialsFile in the configuration
// directory, then the token in OAuthTokenEnv. It reports
// agent.ErrNoSubscription when one of KeyEnvs is set in the environment,
// since claude then uses that API key, or when no login exists.
func (o Options) ReadLogin(ctx context.Context) (Login, error) {
	for _, name := range KeyEnvs {
		if o.getenv(name) != "" {
			return Login{}, fmt.Errorf("%w: claude uses the key of %s", agent.ErrNoSubscription, name)
		}
	}
	read := o.Keychain
	if read == nil {
		read = ReadKeychain
	}
	data, err := read(ctx, o.KeychainService())
	if errors.Is(err, fs.ErrNotExist) {
		data, err = os.ReadFile(filepath.Join(o.configDir(), CredentialsFile))
	}
	if errors.Is(err, fs.ErrNotExist) {
		if tok := o.getenv(OAuthTokenEnv); tok != "" {
			return Login{AccessToken: tok}, nil
		}
		return Login{}, fmt.Errorf("%w: claude is not logged in", agent.ErrNoSubscription)
	}
	if err != nil {
		return Login{}, err
	}
	var kept struct {
		Login *Login `json:"claudeAiOauth"`
	}
	if err := json.Unmarshal(data, &kept); err != nil {
		return Login{}, fmt.Errorf("read claude login: %w", err)
	}
	if kept.Login == nil || kept.Login.AccessToken == "" {
		return Login{}, fmt.Errorf("%w: claude is not logged in", agent.ErrNoSubscription)
	}
	return *kept.Login, nil
}

var _ agent.UsageProvider = (*Provider)(nil)

// SubscriptionUsage reads the subscription usage for the login that
// ReadLogin returns: the limits from codeflow.FetchUsage at the Options'
// UsageURL, with that login's token and plan. It reports ErrLoginExpired
// when the token has expired, and agent.ErrNoSubscription as ReadLogin
// does.
func (p *Provider) SubscriptionUsage(ctx context.Context) (agent.SubscriptionUsage, error) {
	o := p.Sessions.Options
	login, err := o.ReadLogin(ctx)
	if err != nil {
		return agent.SubscriptionUsage{}, err
	}
	if login.Expired(time.Now()) {
		return agent.SubscriptionUsage{}, ErrLoginExpired
	}
	u, err := codeflow.FetchUsage(ctx, http.DefaultClient, cmp.Or(o.UsageURL, codeflow.UsageURL), login.AccessToken)
	if err != nil {
		return agent.SubscriptionUsage{}, err
	}
	u.Plan = cmp.Or(u.Plan, login.SubscriptionType)
	return u, nil
}
