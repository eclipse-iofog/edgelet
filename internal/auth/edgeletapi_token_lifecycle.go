package auth

import (
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/config"
	"github.com/eclipse-iofog/edgelet/internal/store"
	"github.com/eclipse-iofog/edgelet/internal/utils"
	"github.com/golang-jwt/jwt/v5"
)

const (
	bootstrapEdgeletAPISubject = "system:edgeletadmin:bootstrap"
	bootstrapEdgeletAPITTL     = 10 * time.Minute
)

// bootstrapSigningKey signs and verifies the edgelet-api token while the node has no key
// from a Controller. It exists only in the memory of this process: every start writes a
// new token before the API listens.
var bootstrapSigningKey = sync.OnceValues(func() (ed25519.PrivateKey, error) {
	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		return nil, fmt.Errorf("failed to generate bootstrap signing key: %w", err)
	}
	return key, nil
})

// EnsureEdgeletAPITokenForCurrentState reconciles /etc/edgelet/edgelet-api token contents.
// - Unprovisioned: bootstrap JWT, signed with the key of this process
// - Provisioned: JWT signed with the provisioned private key
func EnsureEdgeletAPITokenForCurrentState() error {
	tokenManager := GetLocalTokenManager()
	if err := os.MkdirAll(utils.GetConfigDir(), 0700); err != nil {
		return fmt.Errorf("failed to ensure config directory for edgelet-api JWT: %w", err)
	}

	isProvisioned, err := hydrateProvisionedPrivateKeyFromDB()
	if err != nil {
		return fmt.Errorf("failed to resolve provisioning state from sqlite: %w", err)
	}
	if !isProvisioned {
		token, err := GenerateBootstrapEdgeletAPIJWT(bootstrapEdgeletAPITTL)
		if err != nil {
			return fmt.Errorf("failed to generate bootstrap edgelet-api JWT: %w", err)
		}
		if err := tokenManager.SaveToken(token); err != nil {
			return fmt.Errorf("failed to save bootstrap edgelet-api JWT: %w", err)
		}
		return nil
	}

	extraClaims := map[string]any{
		"edgelet.iofog.org": map[string]any{
			"rules": map[string]any{
				"*": []any{"*"},
			},
		},
	}
	token, _, _, _, err := GetJWTManager().GenerateEdgeletAPITokenJWT("", bootstrapEdgeletAPITTL, extraClaims)
	if err != nil {
		return fmt.Errorf("failed to generate signed edgelet-api JWT: %w", err)
	}
	if err := tokenManager.SaveToken(token); err != nil {
		return fmt.Errorf("failed to save signed edgelet-api JWT: %w", err)
	}
	return nil
}

// GenerateBootstrapEdgeletAPIJWT creates a JWT for unprovisioned bootstrap mode,
// signed with the key of this process.
func GenerateBootstrapEdgeletAPIJWT(ttl time.Duration) (string, error) {
	if ttl <= 0 {
		ttl = bootstrapEdgeletAPITTL
	}
	now := time.Now()
	claims := jwt.MapClaims{
		"sub":      bootstrapEdgeletAPISubject,
		"iss":      jwtIssuer,
		"aud":      []string{edgeletAPIAudience},
		"exp":      now.Add(ttl).Unix(),
		"iat":      now.Unix(),
		"nbf":      now.Unix(),
		"tokenUse": tokenUseEdgeletAPI,
		"edgelet.iofog.org": map[string]any{
			"rules": map[string]any{
				"*": []any{"*"},
			},
		},
	}
	jti, err := generateJWTID(claims)
	if err != nil {
		return "", err
	}
	claims["jti"] = jti
	key, err := bootstrapSigningKey()
	if err != nil {
		return "", err
	}
	return jwt.NewWithClaims(jwt.SigningMethodEdDSA, claims).SignedString(key)
}

func hydrateProvisionedPrivateKeyFromDB() (bool, error) {
	cfg := config.GetInstance()
	if strings.TrimSpace(cfg.IOFogUUID) == "" {
		return false, nil
	}

	db := store.GetInstance()
	privateKey, found, err := db.GetAgentPrivateKey()
	if err != nil {
		return false, err
	}
	if !found || strings.TrimSpace(privateKey) == "" {
		cfg.SetPrivateKey("")
		return false, nil
	}

	// JWT manager reads from config, so keep it hydrated from DB.
	cfg.SetPrivateKey(privateKey)
	return true, nil
}

// ShouldRotateEdgeletAPIToken returns true when token should be rotated
// according to token lifetime policy.
func ShouldRotateEdgeletAPIToken(tokenString string, now time.Time) (bool, error) {
	claims, _, err := parseClaimsUnverified(strings.TrimSpace(tokenString))
	if err != nil {
		return true, err
	}
	iat, err := claimAsInt64(claims, "iat")
	if err != nil {
		return true, err
	}
	exp, err := claimAsInt64(claims, "exp")
	if err != nil {
		return true, err
	}
	return ShouldRotateByLifetime(iat, exp, now), nil
}

func claimAsInt64(claims jwt.MapClaims, key string) (int64, error) {
	raw, ok := claims[key]
	if !ok {
		return 0, fmt.Errorf("missing %s claim", key)
	}
	switch v := raw.(type) {
	case float64:
		return int64(v), nil
	case int64:
		return v, nil
	case int:
		return int64(v), nil
	case json.Number:
		return v.Int64()
	case string:
		return strconv.ParseInt(v, 10, 64)
	default:
		return 0, fmt.Errorf("invalid %s claim type", key)
	}
}
