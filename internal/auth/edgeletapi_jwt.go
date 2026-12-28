package auth

import (
	"errors"
	"fmt"
	"strings"

	"github.com/golang-jwt/jwt/v5"
)

const (
	edgeletAPIModuleName = "Edgelet API JWT"
)

// LocalJWTValidationResult captures parsed/validated token metadata.
type LocalJWTValidationResult struct {
	Claims jwt.MapClaims
	Alg    string
}

// ValidateEdgeletAPIJWT validates EdgeletAPI JWTs. Every token needs a signature:
// - unprovisioned: from the bootstrap key of this process
// - provisioned: from the provisioned private key
func ValidateEdgeletAPIJWT(tokenString string) (*LocalJWTValidationResult, error) {
	tokenString = strings.TrimSpace(tokenString)
	if tokenString == "" {
		return nil, errors.New("empty token")
	}

	claims, alg, err := parseClaimsUnverified(tokenString)
	if err != nil {
		return nil, fmt.Errorf("failed to parse JWT: %w", err)
	}
	if strings.EqualFold(alg, "none") {
		return nil, errors.New("unsigned JWT not allowed")
	}
	if err := validateRequiredTemporalClaims(claims); err != nil {
		return nil, err
	}

	provisioned, err := isProvisionedForJWT()
	if err != nil {
		return nil, fmt.Errorf("failed to resolve provisioning state: %w", err)
	}
	if provisioned {
		_, err = GetJWTManager().ValidateJWT(tokenString)
	} else {
		err = validateBootstrapSignature(tokenString)
	}
	if err != nil {
		return nil, fmt.Errorf("signed JWT validation failed: %w", err)
	}
	if err := validateEdgeletAPITokenClaims(claims); err != nil {
		return nil, err
	}
	if tokenUse, ok := claims["tokenUse"].(string); !provisioned && ok && tokenUse != tokenUseEdgeletAPI {
		return nil, errors.New("bootstrap mode only accepts edgeletapi tokenUse")
	}
	return &LocalJWTValidationResult{Claims: claims, Alg: alg}, nil
}

// validateBootstrapSignature checks the signature only. The clock of a new node can jump
// at its first time synchronization, and a token that is expired for this reason must not
// block the provisioning. The key, and with it every token, ends with this process.
func validateBootstrapSignature(tokenString string) error {
	key, err := bootstrapSigningKey()
	if err != nil {
		return err
	}
	_, err = jwt.Parse(tokenString, func(*jwt.Token) (any, error) {
		return key.Public(), nil
	}, jwt.WithValidMethods([]string{jwt.SigningMethodEdDSA.Alg()}), jwt.WithoutClaimsValidation())
	return err
}

func parseClaimsUnverified(tokenString string) (jwt.MapClaims, string, error) {
	parser := jwt.NewParser()
	claims := jwt.MapClaims{}
	token, _, err := parser.ParseUnverified(tokenString, claims)
	if err != nil {
		return nil, "", err
	}

	alg, ok := token.Header["alg"].(string)
	if !ok {
		alg = ""
	}
	return claims, alg, nil
}

func validateRequiredTemporalClaims(claims jwt.MapClaims) error {
	required := []string{"iat", "nbf", "exp", "jti"}
	for _, key := range required {
		if _, exists := claims[key]; !exists {
			return fmt.Errorf("missing required claim: %s", key)
		}
	}
	return nil
}

func validateEdgeletAPITokenClaims(claims jwt.MapClaims) error {
	iss, ok := claims["iss"].(string)
	if !ok {
		iss = ""
	}
	if strings.TrimSpace(iss) != jwtIssuer {
		return errors.New("invalid issuer")
	}
	tokenUse, ok := claims["tokenUse"].(string)
	if !ok {
		tokenUse = ""
	}
	tokenUse = strings.TrimSpace(tokenUse)
	if tokenUse != tokenUseEdgeletAPI && tokenUse != tokenUseServiceAccount {
		return errors.New("invalid token use")
	}
	expectedAudience := edgeletAPIAudience
	if tokenUse == tokenUseServiceAccount {
		expectedAudience = serviceAccountAudience
	}

	if audRaw, exists := claims["aud"]; exists {
		switch v := audRaw.(type) {
		case string:
			if strings.TrimSpace(v) != expectedAudience {
				return errors.New("invalid audience")
			}
		case []any:
			for _, item := range v {
				if aud, ok := item.(string); ok && strings.TrimSpace(aud) == expectedAudience {
					return nil
				}
			}
			return errors.New("invalid audience")
		case []string:
			for _, aud := range v {
				if strings.TrimSpace(aud) == expectedAudience {
					return nil
				}
			}
			return errors.New("invalid audience")
		default:
			return errors.New("invalid audience")
		}
		return nil
	}
	return errors.New("missing audience")
}

func isProvisionedForJWT() (bool, error) {
	return hydrateProvisionedPrivateKeyFromDB()
}
