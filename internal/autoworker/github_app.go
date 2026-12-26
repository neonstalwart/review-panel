package autoworker

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

const maxGitHubAppPrivateKeyBytes = 64 * 1024

// GitHubIdentityConfig configures optional per-role GitHub App or token-env bot identity.
// When empty, autoworker falls back to ResolveGitHubTokenWithSource (`GITHUB_TOKEN`/`GH_TOKEN`/`gh auth token`).
type GitHubIdentityConfig struct {
	ClientID       string `json:"client_id,omitempty"`
	AppID          string `json:"app_id,omitempty"`
	InstallationID string `json:"installation_id,omitempty"`
	PrivateKeyPath string `json:"private_key_path,omitempty"`
	TokenEnv       string `json:"token_env,omitempty"`
	BotLogin       string `json:"bot_login,omitempty"`
}

// IsAppConfigured reports whether any GitHub App credential field is populated.
func (c GitHubIdentityConfig) IsAppConfigured() bool {
	return strings.TrimSpace(c.ClientID) != "" ||
		strings.TrimSpace(c.AppID) != "" ||
		strings.TrimSpace(c.InstallationID) != "" ||
		strings.TrimSpace(c.PrivateKeyPath) != ""
}

// JWTIssuer returns the GitHub App JWT iss claim value, preferring client_id over app_id.
func (c GitHubIdentityConfig) JWTIssuer() string {
	if clientID := strings.TrimSpace(c.ClientID); clientID != "" {
		return clientID
	}
	return strings.TrimSpace(c.AppID)
}

func isValidClientID(s string) bool {
	if len(s) == 0 || len(s) > 128 {
		return false
	}
	hasAlphaNum := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlphaNum := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if isAlphaNum {
			hasAlphaNum = true
			continue
		}
		if c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return hasAlphaNum
}

func isPositiveDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	val, err := strconv.ParseInt(s, 10, 64)
	return err == nil && val > 0
}

// Validate checks consistency of optional GitHub App or token-env identity settings.
func (c GitHubIdentityConfig) Validate() error {
	clientID := strings.TrimSpace(c.ClientID)
	appID := strings.TrimSpace(c.AppID)
	instID := strings.TrimSpace(c.InstallationID)
	keyPath := strings.TrimSpace(c.PrivateKeyPath)
	tokenEnv := strings.TrimSpace(c.TokenEnv)
	botLogin := strings.TrimSpace(c.BotLogin)

	if c.IsAppConfigured() {
		if (clientID == "" && appID == "") || instID == "" || keyPath == "" {
			return errors.New("GitHub App identity requires client_id (or app_id), installation_id, and private_key_path")
		}
		if botLogin == "" {
			return errors.New("GitHub App identity requires bot_login (e.g. my-app[bot]) so gate, watcher, and reviewer trust bot-authored PRs and reviews")
		}
		if clientID != "" && !isValidClientID(clientID) {
			return fmt.Errorf("invalid GitHub App client_id %q (expected 1-128 ASCII letters, digits, '.', '_', or '-', with at least one letter or digit)", clientID)
		}
		if appID != "" && !isPositiveDigits(appID) {
			return fmt.Errorf("invalid GitHub App app_id %q (expected positive ASCII integer)", appID)
		}
		if !isPositiveDigits(instID) {
			return fmt.Errorf("invalid GitHub App installation_id %q (expected positive ASCII integer)", instID)
		}
		if tokenEnv != "" {
			return errors.New("GitHub identity cannot specify both App fields and token_env")
		}
		if strings.HasPrefix(keyPath, "~/") {
			return fmt.Errorf("private_key_path %q must be expanded before validation", keyPath)
		}
	}
	if tokenEnv != "" {
		for _, r := range tokenEnv {
			if !((r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_') {
				return fmt.Errorf("invalid token_env variable name %q", tokenEnv)
			}
		}
	}
	if botLogin != "" && !c.IsAppConfigured() && tokenEnv == "" {
		return errors.New("bot_login requires GitHub App fields or token_env (cannot be set on gh_cli fallback)")
	}
	return nil
}

// GitHubCredentialOptions configures ResolveGitHubCredentials.
type GitHubCredentialOptions struct {
	Identity   GitHubIdentityConfig
	GHBin      string
	BaseURL    string
	HTTPClient *http.Client
	Now        func() time.Time
}

// GitHubCredentials holds the resolved bearer token and optional bot login.
// ActorLogin is empty when using ambient/gh credentials so callers fall back to GET /user.
type GitHubCredentials struct {
	Token      string
	ActorLogin string
	Source     string // "github_app" | "token_env" | "ambient_env" | "gh_cli"
}

// ReadPrivateKeyFile loads an owner-private, non-symlink RSA private key PEM file (<=64 KiB).
func ReadPrivateKeyFile(path string) (*rsa.PrivateKey, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, errors.New("private_key_path is required")
	}
	if strings.HasPrefix(path, "~/") {
		return nil, fmt.Errorf("private_key_path %q contains unexpanded '~/' prefix", path)
	}
	raw, err := readNoFollowOwnerFile(path, maxGitHubAppPrivateKeyBytes, 0o077, true)
	if err != nil {
		return nil, fmt.Errorf("private key: %w", err)
	}

	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, fmt.Errorf("private key %q does not contain a valid PEM block", path)
	}
	if pkcs1, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return pkcs1, nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse RSA private key %q: %w", path, err)
	}
	rsaKey, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("private key %q is not an RSA key", path)
	}
	return rsaKey, nil
}

// SignGitHubAppJWT signs an RS256 GitHub App JWT valid for 9 minutes (iat=now-60s, exp=now+540s).
// issuer is the GitHub App Client ID (recommended) or legacy numeric App ID.
func SignGitHubAppJWT(issuer string, key *rsa.PrivateKey, now time.Time) (string, error) {
	issuer = strings.TrimSpace(issuer)
	if issuer == "" {
		return "", errors.New("client_id or app_id is required")
	}
	if key == nil {
		return "", errors.New("RSA private key is required")
	}
	if now.IsZero() {
		now = time.Now()
	}
	nowUnix := now.UTC().Unix()

	headerJSON, err := json.Marshal(struct {
		Alg string `json:"alg"`
		Typ string `json:"typ"`
	}{Alg: "RS256", Typ: "JWT"})
	if err != nil {
		return "", err
	}
	payloadJSON, err := json.Marshal(struct {
		IAT int64  `json:"iat"`
		EXP int64  `json:"exp"`
		ISS string `json:"iss"`
	}{
		IAT: nowUnix - 60,
		EXP: nowUnix + 540,
		ISS: issuer,
	})
	if err != nil {
		return "", err
	}

	signingInput := base64.RawURLEncoding.EncodeToString(headerJSON) + "." + base64.RawURLEncoding.EncodeToString(payloadJSON)
	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		return "", fmt.Errorf("sign GitHub App JWT: %w", err)
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

func newAppJWTClient(baseURL, jwtToken string, httpClient *http.Client) *GitHubClient {
	return &GitHubClient{
		BaseURL:    strings.TrimSpace(baseURL),
		Token:      jwtToken,
		HTTPClient: httpClient,
	}
}

// ExchangeInstallationToken mints a short-lived installation access token using a GitHub App JWT.
func ExchangeInstallationToken(ctx context.Context, httpClient *http.Client, baseURL, jwtToken, installationID string) (string, error) {
	installationID = strings.TrimSpace(installationID)
	if !isPositiveDigits(installationID) {
		return "", fmt.Errorf("invalid installation_id %q (expected positive ASCII integer)", installationID)
	}
	client := newAppJWTClient(baseURL, jwtToken, httpClient)
	endpoint := fmt.Sprintf("%s/app/installations/%s/access_tokens", client.baseURL(), installationID)
	body, _, err := client.doRequest(ctx, http.MethodPost, endpoint, []byte("{}"))
	if err != nil {
		return "", err
	}
	var payload struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", fmt.Errorf("decode installation token response: %w", err)
	}
	if strings.TrimSpace(payload.Token) == "" {
		return "", errors.New("GitHub installation token response was empty")
	}
	return strings.TrimSpace(payload.Token), nil
}

// ResolveGitHubCredentials resolves GitHub API credentials from an optional
// GitHub App identity, an explicit token env var, or the ambient/gh CLI fallback.
func ResolveGitHubCredentials(ctx context.Context, opts GitHubCredentialOptions) (*GitHubCredentials, error) {
	id := opts.Identity
	if err := id.Validate(); err != nil {
		return nil, err
	}
	botLogin := strings.TrimSpace(id.BotLogin)

	if id.IsAppConfigured() {
		key, err := ReadPrivateKeyFile(id.PrivateKeyPath)
		if err != nil {
			return nil, err
		}
		now := time.Now()
		if opts.Now != nil {
			now = opts.Now()
		}
		jwtToken, err := SignGitHubAppJWT(id.JWTIssuer(), key, now)
		if err != nil {
			return nil, err
		}
		tok, err := ExchangeInstallationToken(ctx, opts.HTTPClient, opts.BaseURL, jwtToken, id.InstallationID)
		if err != nil {
			return nil, err
		}
		return &GitHubCredentials{
			Token:      tok,
			ActorLogin: botLogin,
			Source:     "github_app",
		}, nil
	}

	if tokenEnv := strings.TrimSpace(id.TokenEnv); tokenEnv != "" {
		tok := strings.TrimSpace(os.Getenv(tokenEnv))
		if tok == "" {
			return nil, fmt.Errorf("configured token env var %s is unset or empty", tokenEnv)
		}
		return &GitHubCredentials{
			Token:      tok,
			ActorLogin: botLogin,
			Source:     "token_env",
		}, nil
	}

	tok, src, err := ResolveGitHubTokenWithSource(ctx, opts.GHBin)
	if err != nil {
		return nil, err
	}
	return &GitHubCredentials{
		Token:      tok,
		ActorLogin: "",
		Source:     src,
	}, nil
}
