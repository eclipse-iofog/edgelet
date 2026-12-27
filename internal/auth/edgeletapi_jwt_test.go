package auth

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/config"
	"github.com/eclipse-iofog/edgelet/internal/store"
	"github.com/golang-jwt/jwt/v5"
)

func bootstrapClaims() jwt.MapClaims {
	nowSec := time.Now().Unix()
	return jwt.MapClaims{
		"iat":      nowSec,
		"nbf":      nowSec,
		"exp":      nowSec + 300,
		"jti":      "bootstrap-jti",
		"iss":      jwtIssuer,
		"aud":      []string{edgeletAPIAudience},
		"tokenUse": tokenUseEdgeletAPI,
	}
}

func createEd25519JWKBase64(t *testing.T) string {
	t.Helper()
	publicKey, privateKey, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("failed to generate key pair: %v", err)
	}
	seed := privateKey.Seed()
	jwk := map[string]any{
		"kty": "OKP",
		"crv": "Ed25519",
		"d":   base64.RawURLEncoding.EncodeToString(seed),
		"x":   base64.RawURLEncoding.EncodeToString(publicKey),
	}
	jwkJSON, err := json.Marshal(jwk)
	if err != nil {
		t.Fatalf("failed to marshal JWK: %v", err)
	}
	return base64.StdEncoding.EncodeToString(jwkJSON)
}

// A token without a signature, or signed with a key of someone else, is refused in every
// state of the node. The Controller connection plays no part in this check.
func TestValidateLocalJWT_RejectsForeignTokensInEveryState(t *testing.T) {
	openTestSQLite(t)
	cfg := config.GetInstance()
	t.Cleanup(func() {
		cfg.IOFogUUID, cfg.PrivateKey = "", ""
		GetJWTManager().Reset()
	})

	claims := bootstrapClaims()
	claims["sub"] = bootstrapEdgeletAPISubject
	unsigned, err := jwt.NewWithClaims(jwt.SigningMethodNone, claims).SignedString(jwt.UnsafeAllowNoneSignatureType)
	if err != nil {
		t.Fatal(err)
	}
	_, foreignKey, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := jwt.NewWithClaims(jwt.SigningMethodEdDSA, claims).SignedString(foreignKey)
	if err != nil {
		t.Fatal(err)
	}

	joined := ""
	states := []struct {
		name  string
		enter func()
	}{
		{"never joined", func() { cfg.IOFogUUID = "" }},
		{"UUID without a private key", func() { cfg.IOFogUUID = "agent-uuid" }},
		{"joined", func() {
			if err := store.GetInstance().UpsertAgentPrivateKey(createEd25519JWKBase64(t)); err != nil {
				t.Fatal(err)
			}
			token, _, _, _, err := GetJWTManager().GenerateEdgeletAPITokenJWT("", 10*time.Minute, nil)
			if err != nil {
				t.Fatal(err)
			}
			joined = token
		}},
		{"deprovisioned", func() {
			if err := store.GetInstance().DeleteAgentPrivateKey(); err != nil {
				t.Fatal(err)
			}
			cfg.IOFogUUID, cfg.PrivateKey = "", ""
		}},
	}
	bootstrap, err := GenerateBootstrapEdgeletAPIJWT(10 * time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range states {
		GetJWTManager().Reset()
		state.enter()
		for name, token := range map[string]string{"unsigned": unsigned, "signed with another key": foreign} {
			if _, err := ValidateEdgeletAPIJWT(token); err == nil {
				t.Errorf("%s: %s token accepted", state.name, name)
			}
		}
		_, err := ValidateEdgeletAPIJWT(bootstrap)
		if state.name == "joined" && err == nil {
			t.Error("joined: bootstrap token accepted")
		}
		if state.name != "joined" && err != nil {
			t.Errorf("%s: bootstrap token refused: %v", state.name, err)
		}
	}
	if _, err := ValidateEdgeletAPIJWT(joined); err == nil {
		t.Error("deprovisioned: token from before the deprovision accepted")
	}
}

// The clock of a node can jump in both directions at the first time synchronization.
func TestValidateLocalJWT_UnprovisionedAcceptsOwnTokenAfterClockChange(t *testing.T) {
	cfg := config.GetInstance()
	cfg.IOFogUUID = ""
	cfg.PrivateKey = ""

	key, err := bootstrapSigningKey()
	if err != nil {
		t.Fatal(err)
	}
	for _, jump := range []int64{-3600, 3600} {
		claims := bootstrapClaims()
		for _, name := range []string{"iat", "nbf", "exp"} {
			at, ok := claims[name].(int64)
			if !ok {
				t.Fatalf("claim %s is not a number", name)
			}
			claims[name] = at + jump
		}
		token, err := jwt.NewWithClaims(jwt.SigningMethodEdDSA, claims).SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ValidateEdgeletAPIJWT(token); err != nil {
			t.Errorf("token issued %d seconds from now refused: %v", jump, err)
		}
	}
}

func TestValidateLocalJWT_UnprovisionedRejectsOtherSigningMethod(t *testing.T) {
	cfg := config.GetInstance()
	cfg.IOFogUUID = ""
	cfg.PrivateKey = ""

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, bootstrapClaims())
	tokenString, err := token.SignedString([]byte("secret"))
	if err != nil {
		t.Fatalf("failed to sign hs256 token: %v", err)
	}

	if _, err := ValidateEdgeletAPIJWT(tokenString); err == nil {
		t.Fatal("expected rejection of another signing method while unprovisioned")
	}
}

func TestValidateLocalJWT_ProvisionedRejectsUnsignedToken(t *testing.T) {
	openTestSQLite(t)

	cfg := config.GetInstance()
	cfg.IOFogUUID = "agent-uuid"
	cfg.PrivateKey = ""
	if err := store.GetInstance().UpsertAgentPrivateKey(createEd25519JWKBase64(t)); err != nil {
		t.Fatalf("failed to seed private key: %v", err)
	}

	token := jwt.NewWithClaims(jwt.SigningMethodNone, bootstrapClaims())
	tokenString, err := token.SignedString(jwt.UnsafeAllowNoneSignatureType)
	if err != nil {
		t.Fatalf("failed to sign unsigned token: %v", err)
	}

	if _, err := ValidateEdgeletAPIJWT(tokenString); err == nil {
		t.Fatal("expected unsigned token rejection while provisioned")
	}
}

func TestValidateLocalJWT_ProvisionedAcceptsSignedEd25519Token(t *testing.T) {
	openTestSQLite(t)

	cfg := config.GetInstance()
	cfg.IOFogUUID = "agent-uuid"
	cfg.PrivateKey = ""
	if err := store.GetInstance().UpsertAgentPrivateKey(createEd25519JWKBase64(t)); err != nil {
		t.Fatalf("failed to seed private key: %v", err)
	}

	manager := GetJWTManager()
	manager.Reset()

	tokenString, _, _, _, err := manager.GenerateEdgeletAPITokenJWT("", 10*time.Minute, nil)
	if err != nil {
		t.Fatalf("failed to generate signed token: %v", err)
	}

	if _, err := ValidateEdgeletAPIJWT(tokenString); err != nil {
		t.Fatalf("expected signed token to be accepted while provisioned, got %v", err)
	}
}

func TestValidateLocalJWT_ProvisionedRejectsInvalidIssuer(t *testing.T) {
	openTestSQLite(t)

	cfg := config.GetInstance()
	cfg.IOFogUUID = "agent-uuid"
	cfg.PrivateKey = ""
	if err := store.GetInstance().UpsertAgentPrivateKey(createEd25519JWKBase64(t)); err != nil {
		t.Fatalf("failed to seed private key: %v", err)
	}

	manager := GetJWTManager()
	manager.Reset()
	tokenString, _, _, _, err := manager.GenerateEdgeletAPITokenJWT("", 10*time.Minute, nil)
	if err != nil {
		t.Fatalf("failed to generate signed token: %v", err)
	}

	claims, alg, err := parseClaimsUnverified(tokenString)
	if err != nil {
		t.Fatalf("failed to parse token: %v", err)
	}
	claims["iss"] = "https://invalid.example"
	tampered := jwt.NewWithClaims(jwt.GetSigningMethod(alg), claims)
	priv := manager.privateKey
	tokenString, err = tampered.SignedString(priv)
	if err != nil {
		t.Fatalf("failed to sign tampered token: %v", err)
	}

	if _, err := ValidateEdgeletAPIJWT(tokenString); err == nil {
		t.Fatal("expected invalid issuer rejection")
	}
}
