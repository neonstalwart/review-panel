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
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func generateTestRSAKeyPEM(t *testing.T, pkcs8 bool) (*rsa.PrivateKey, []byte) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	if pkcs8 {
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		return key, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	}
	return key, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
}

func TestGitHubIdentityConfigValidationAndKeyGuards(t *testing.T) {
	dir := t.TempDir()
	key, pkcs1PEM := generateTestRSAKeyPEM(t, false)
	_, pkcs8PEM := generateTestRSAKeyPEM(t, true)

	keyPath := filepath.Join(dir, "app.pem")
	if err := os.WriteFile(keyPath, pkcs1PEM, 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := ReadPrivateKeyFile(keyPath)
	if err != nil || loaded.N.Cmp(key.N) != 0 {
		t.Fatalf("ReadPrivateKeyFile PKCS1 = (%v, %v)", loaded != nil, err)
	}

	keyPath8 := filepath.Join(dir, "app8.pem")
	if err := os.WriteFile(keyPath8, pkcs8PEM, 0o400); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadPrivateKeyFile(keyPath8); err != nil {
		t.Fatalf("ReadPrivateKeyFile PKCS8: %v", err)
	}

	// Refuse group/world-readable key.
	insecureKey := filepath.Join(dir, "insecure.pem")
	if err := os.WriteFile(insecureKey, pkcs1PEM, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadPrivateKeyFile(insecureKey); err == nil {
		t.Fatal("expected insecure key permissions to be rejected")
	}

	// Refuse symlink key.
	symKey := filepath.Join(dir, "sym.pem")
	if err := os.Symlink(keyPath, symKey); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadPrivateKeyFile(symKey); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected symlink key rejection, got %v", err)
	}

	// Config validation errors.
	if err := (GitHubIdentityConfig{AppID: "123"}).Validate(); err == nil {
		t.Fatal("expected incomplete App config error")
	}
	if err := (GitHubIdentityConfig{ClientID: "Iv23liTest12345"}).Validate(); err == nil {
		t.Fatal("expected incomplete ClientID App config error")
	}
	if err := (GitHubIdentityConfig{AppID: "abc", InstallationID: "2", PrivateKeyPath: keyPath, BotLogin: "app[bot]"}).Validate(); err == nil {
		t.Fatal("expected non-numeric app_id error")
	}
	if err := (GitHubIdentityConfig{ClientID: "Iv23liTest12345", AppID: "abc", InstallationID: "2", PrivateKeyPath: keyPath, BotLogin: "app[bot]"}).Validate(); err == nil {
		t.Fatal("expected invalid app_id error even when client_id is set")
	}
	for _, badClientID := range []string{"Iv23 bad", "Iv23\nfoo", "...", "Iv23/foo", strings.Repeat("a", 129)} {
		if err := (GitHubIdentityConfig{ClientID: badClientID, InstallationID: "2", PrivateKeyPath: keyPath, BotLogin: "app[bot]"}).Validate(); err == nil {
			t.Errorf("expected invalid client_id %q error", badClientID)
		}
	}
	if err := (GitHubIdentityConfig{AppID: "1", InstallationID: "2", PrivateKeyPath: keyPath, TokenEnv: "BOT_TOKEN"}).Validate(); err == nil {
		t.Fatal("expected mutual exclusivity error")
	}
	if err := (GitHubIdentityConfig{ClientID: "Iv23liTest12345", InstallationID: "2", PrivateKeyPath: keyPath, BotLogin: "app[bot]", TokenEnv: "BOT_TOKEN"}).Validate(); err == nil {
		t.Fatal("expected mutual exclusivity error for client_id + token_env")
	}
	// Valid client_id-only, legacy app_id-only, and combined configs.
	for _, validClientID := range []string{"Iv23liTest12345", "Iv1.1a2b3c4d5e6f7g8h"} {
		cfg := GitHubIdentityConfig{ClientID: validClientID, InstallationID: "2", PrivateKeyPath: keyPath, BotLogin: "app[bot]"}
		if err := cfg.Validate(); err != nil {
			t.Errorf("expected valid client_id %q, got %v", validClientID, err)
		}
		if got := cfg.JWTIssuer(); got != validClientID {
			t.Errorf("JWTIssuer() = %q, want %q", got, validClientID)
		}
	}
	bothCfg := GitHubIdentityConfig{ClientID: "Iv23liPreferred", AppID: "12345", InstallationID: "2", PrivateKeyPath: keyPath, BotLogin: "app[bot]"}
	if err := bothCfg.Validate(); err != nil {
		t.Fatalf("expected valid combined client_id+app_id config, got %v", err)
	}
	if got := bothCfg.JWTIssuer(); got != "Iv23liPreferred" {
		t.Fatalf("JWTIssuer() with both set = %q, want Iv23liPreferred", got)
	}
	appOnlyCfg := GitHubIdentityConfig{AppID: "12345", InstallationID: "2", PrivateKeyPath: keyPath, BotLogin: "app[bot]"}
	if err := appOnlyCfg.Validate(); err != nil {
		t.Fatalf("expected valid app_id-only config, got %v", err)
	}
	if got := appOnlyCfg.JWTIssuer(); got != "12345" {
		t.Fatalf("JWTIssuer() app_id-only = %q, want 12345", got)
	}
	if err := (GitHubIdentityConfig{TokenEnv: "BAD-NAME"}).Validate(); err == nil {
		t.Fatal("expected invalid token_env error")
	}
	// Standalone bot_login without App or token_env must be rejected.
	if err := (GitHubIdentityConfig{BotLogin: "builder[bot]"}).Validate(); err == nil {
		t.Fatal("expected standalone bot_login error")
	}
	// GitHub App identity requires bot_login so all roles trust bot-authored PRs/reviews.
	if err := (GitHubIdentityConfig{AppID: "1", InstallationID: "2", PrivateKeyPath: keyPath}).Validate(); err == nil {
		t.Fatal("expected missing bot_login error for GitHub App identity")
	}
	// Reject +123, 00, and unexpanded ~/ key paths.
	for _, badID := range []string{"+123", "00", "0", "-1"} {
		if err := (GitHubIdentityConfig{AppID: badID, InstallationID: "2", PrivateKeyPath: keyPath, BotLogin: "app[bot]"}).Validate(); err == nil {
			t.Errorf("expected invalid app_id %q error", badID)
		}
		if err := (GitHubIdentityConfig{AppID: "1", InstallationID: badID, PrivateKeyPath: keyPath, BotLogin: "app[bot]"}).Validate(); err == nil {
			t.Errorf("expected invalid installation_id %q error", badID)
		}
	}
	if err := (GitHubIdentityConfig{AppID: "1", InstallationID: "2", PrivateKeyPath: "~/app.pem", BotLogin: "app[bot]"}).Validate(); err == nil {
		t.Fatal("expected unexpanded ~/ private_key_path error")
	}
	if _, err := ReadPrivateKeyFile("~/app.pem"); err == nil {
		t.Fatal("expected ReadPrivateKeyFile to reject unexpanded ~/ path")
	}
}

func TestSignGitHubAppJWTAndResolveCredentials(t *testing.T) {
	dir := t.TempDir()
	key, keyPEM := generateTestRSAKeyPEM(t, false)
	keyPath := filepath.Join(dir, "builder.pem")
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 19, 18, 0, 0, 0, time.UTC)
	jwtTok, err := SignGitHubAppJWT("12345", key, now)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(jwtTok, ".")
	if len(parts) != 3 {
		t.Fatalf("expected 3 JWT segments, got %d", len(parts))
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, digest[:], sig); err != nil {
		t.Fatalf("JWT signature invalid: %v", err)
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var claims struct {
		IAT int64  `json:"iat"`
		EXP int64  `json:"exp"`
		ISS string `json:"iss"`
	}
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		t.Fatal(err)
	}
	if claims.ISS != "12345" || claims.IAT != now.Unix()-60 || claims.EXP != now.Unix()+540 {
		t.Fatalf("unexpected JWT claims: %+v", claims)
	}

	appCalls := 0
	var lastJWTISS string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "Bearer ") {
			http.Error(w, "missing bearer", http.StatusUnauthorized)
			return
		}
		tokParts := strings.Split(strings.TrimPrefix(auth, "Bearer "), ".")
		if len(tokParts) == 3 {
			if rawPayload, err := base64.RawURLEncoding.DecodeString(tokParts[1]); err == nil {
				var c struct {
					ISS string `json:"iss"`
				}
				if json.Unmarshal(rawPayload, &c) == nil {
					lastJWTISS = c.ISS
				}
			}
		}
		switch r.URL.Path {
		case "/app/installations/67890/access_tokens":
			if r.Method != http.MethodPost {
				http.Error(w, "bad method", http.StatusMethodNotAllowed)
				return
			}
			_, _ = w.Write([]byte(`{"token":"ghs_bot_token"}`))
		case "/app":
			appCalls++
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	})

	// ResolveGitHubCredentials uses configured bot_login directly without calling GET /app.
	creds, err := ResolveGitHubCredentials(context.Background(), GitHubCredentialOptions{
		Identity: GitHubIdentityConfig{
			AppID:          "12345",
			InstallationID: "67890",
			PrivateKeyPath: keyPath,
			BotLogin:       "review-panel-reviewer[bot]",
		},
		BaseURL:    "http://github.test",
		HTTPClient: newTestHTTPClient(handler),
		Now:        func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("ResolveGitHubCredentials app: %v", err)
	}
	if creds.Token != "ghs_bot_token" || creds.ActorLogin != "review-panel-reviewer[bot]" || creds.Source != "github_app" || appCalls != 0 || lastJWTISS != "12345" {
		t.Fatalf("unexpected app credentials: %+v (appCalls=%d, iss=%q)", creds, appCalls, lastJWTISS)
	}

	// ClientID-only uses client_id as JWT iss claim.
	lastJWTISS = ""
	if _, err := ResolveGitHubCredentials(context.Background(), GitHubCredentialOptions{
		Identity: GitHubIdentityConfig{
			ClientID:       "Iv23liClientOnly",
			InstallationID: "67890",
			PrivateKeyPath: keyPath,
			BotLogin:       "review-panel-reviewer[bot]",
		},
		BaseURL:    "http://github.test",
		HTTPClient: newTestHTTPClient(handler),
		Now:        func() time.Time { return now },
	}); err != nil {
		t.Fatalf("ResolveGitHubCredentials client_id-only: %v", err)
	}
	if lastJWTISS != "Iv23liClientOnly" {
		t.Fatalf("client_id-only JWT iss = %q, want Iv23liClientOnly", lastJWTISS)
	}

	// When both ClientID and AppID are configured, ClientID takes precedence for JWT iss.
	lastJWTISS = ""
	if _, err := ResolveGitHubCredentials(context.Background(), GitHubCredentialOptions{
		Identity: GitHubIdentityConfig{
			ClientID:       "Iv23liPreferred",
			AppID:          "12345",
			InstallationID: "67890",
			PrivateKeyPath: keyPath,
			BotLogin:       "review-panel-reviewer[bot]",
		},
		BaseURL:    "http://github.test",
		HTTPClient: newTestHTTPClient(handler),
		Now:        func() time.Time { return now },
	}); err != nil {
		t.Fatalf("ResolveGitHubCredentials client_id+app_id: %v", err)
	}
	if lastJWTISS != "Iv23liPreferred" {
		t.Fatalf("combined JWT iss = %q, want Iv23liPreferred", lastJWTISS)
	}

	// token_env path fails closed when unset, succeeds when set.
	t.Setenv("TEST_BOT_TOKEN", "")
	if _, err := ResolveGitHubCredentials(context.Background(), GitHubCredentialOptions{
		Identity: GitHubIdentityConfig{TokenEnv: "TEST_BOT_TOKEN"},
	}); err == nil {
		t.Fatal("expected error when token_env is unset")
	}
	t.Setenv("TEST_BOT_TOKEN", "ghp_explicit_bot")
	envCreds, err := ResolveGitHubCredentials(context.Background(), GitHubCredentialOptions{
		Identity: GitHubIdentityConfig{TokenEnv: "TEST_BOT_TOKEN", BotLogin: "builder[bot]"},
	})
	if err != nil || envCreds.Token != "ghp_explicit_bot" || envCreds.ActorLogin != "builder[bot]" || envCreds.Source != "token_env" {
		t.Fatalf("unexpected token_env credentials: (%+v, %v)", envCreds, err)
	}

	// Ambient env token reports Source="ambient_env" and always leaves ActorLogin empty.
	t.Setenv("GITHUB_TOKEN", "ghp_ambient")
	fbCreds, err := ResolveGitHubCredentials(context.Background(), GitHubCredentialOptions{})
	if err != nil || fbCreds.Token != "ghp_ambient" || fbCreds.ActorLogin != "" || fbCreds.Source != "ambient_env" {
		t.Fatalf("unexpected fallback credentials: (%+v, %v)", fbCreds, err)
	}
	if _, err := ResolveGitHubCredentials(context.Background(), GitHubCredentialOptions{
		Identity: GitHubIdentityConfig{BotLogin: "builder[bot]"},
	}); err == nil {
		t.Fatal("expected standalone bot_login rejected by ResolveGitHubCredentials")
	}
}
