package auth

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/utils"
	"github.com/eclipse-iofog/edgelet/internal/utils/fsutil"
)

const (
	edgeletapiCACertFilename     = "edgeletapi-ca.crt"
	edgeletapiServerCertFilename = "edgeletapi-server.crt"
	edgeletapiServerKeyFilename  = "edgeletapi-server.key"
	edgeletapiServerDNSName      = "edgelet.default.svc.bridge.local"
)

func EdgeletAPIPKIPaths() (caPath, certPath, keyPath string) {
	base := utils.GetConfigDir()
	return filepath.Join(base, edgeletapiCACertFilename), filepath.Join(base, edgeletapiServerCertFilename), filepath.Join(base, edgeletapiServerKeyFilename)
}

func EnsureEdgeletAPIPKI() (string, string, string, error) {
	caPath, certPath, keyPath := EdgeletAPIPKIPaths()
	if err := os.MkdirAll(filepath.Dir(caPath), 0700); err != nil {
		return "", "", "", fmt.Errorf("failed to ensure edgeletapi pki directory: %w", err)
	}
	if edgeletAPIPKIUsable(caPath, certPath, keyPath) {
		return caPath, certPath, keyPath, nil
	}
	if err := generateEdgeletAPIPKI(caPath, certPath, keyPath); err != nil {
		return "", "", "", err
	}
	return caPath, certPath, keyPath, nil
}

func ReadEdgeletAPICACertPEM() ([]byte, error) {
	caPath, _, _, err := EnsureEdgeletAPIPKI()
	if err != nil {
		return nil, err
	}
	return os.ReadFile(caPath) // #nosec G304
}

// edgeletAPIPKIUsable reports whether the CA certificate and the server key pair
// can be loaded and belong together. If not, they are generated again. Validity
// dates are not checked, because the clock can be wrong right after a boot.
func edgeletAPIPKIUsable(caPath, certPath, keyPath string) bool {
	caPEM, err := os.ReadFile(caPath) // #nosec G304 -- fixed name in the config directory
	if err != nil {
		return false
	}
	block, _ := pem.Decode(caPEM)
	if block == nil {
		return false
	}
	ca, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return false
	}
	pair, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return false
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	return err == nil && leaf.CheckSignatureFrom(ca) == nil
}

func generateEdgeletAPIPKI(caPath, certPath, keyPath string) error {
	caPub, caPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return fmt.Errorf("failed to generate edgeletapi ca key: %w", err)
	}
	caTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject: pkix.Name{
			CommonName:   "edgelet-api-ca",
			Organization: []string{"edgelet"},
		},
		NotBefore:             time.Now().Add(-5 * time.Minute),
		NotAfter:              time.Now().Add(10 * 365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, caPub, caPriv)
	if err != nil {
		return fmt.Errorf("failed to create edgeletapi ca cert: %w", err)
	}

	srvPub, srvPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return fmt.Errorf("failed to generate edgeletapi server key: %w", err)
	}
	srvTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano() + 1),
		Subject: pkix.Name{
			CommonName:   edgeletapiServerDNSName,
			Organization: []string{"edgelet"},
		},
		NotBefore:             time.Now().Add(-5 * time.Minute),
		NotAfter:              time.Now().Add(3 * 365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{edgeletapiServerDNSName, "localhost"},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}
	caParsed, err := x509.ParseCertificate(caDER)
	if err != nil {
		return fmt.Errorf("failed to parse edgeletapi ca cert: %w", err)
	}
	srvDER, err := x509.CreateCertificate(rand.Reader, srvTemplate, caParsed, srvPub, caPriv)
	if err != nil {
		return fmt.Errorf("failed to create edgeletapi server cert: %w", err)
	}

	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	srvPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srvDER})
	keyPEM, err := x509.MarshalPKCS8PrivateKey(srvPriv)
	if err != nil {
		return fmt.Errorf("failed to marshal edgeletapi server key: %w", err)
	}
	srvKeyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyPEM})

	// If this stops halfway, the files don't belong together and are generated again.
	if err := writeFileAtomically(certPath, srvPEM, 0644); err != nil {
		return err
	}
	if err := writeFileAtomically(keyPath, srvKeyPEM, 0600); err != nil {
		return err
	}
	return writeFileAtomically(caPath, caPEM, 0644)
}

func writeFileAtomically(path string, data []byte, mode os.FileMode) error {
	if err := fsutil.WriteFileAtomic(path, data, mode); err != nil {
		return fmt.Errorf("failed to write pki file %s: %w", path, err)
	}
	return nil
}
