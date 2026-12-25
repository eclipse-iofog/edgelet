package auth

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"os"
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/utils"
)

func TestEnsureEdgeletAPIPKIRepairsDamagedFiles(t *testing.T) {
	orig := utils.SNAPCommon
	utils.SNAPCommon = t.TempDir()
	t.Cleanup(func() { utils.SNAPCommon = orig })

	caPath, certPath, keyPath, err := EnsureEdgeletAPIPKI()
	if err != nil {
		t.Fatal(err)
	}
	before := readAll(t, caPath, certPath, keyPath)
	if _, _, _, err := EnsureEdgeletAPIPKI(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, readAll(t, caPath, certPath, keyPath)) {
		t.Fatal("intact files were generated again")
	}

	for _, path := range []string{caPath, certPath, keyPath} {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := EnsureEdgeletAPIPKI(); err != nil {
			t.Fatalf("empty %s: %v", path, err)
		}
		pair, err := tls.LoadX509KeyPair(certPath, keyPath)
		if err != nil {
			t.Fatalf("empty %s: key pair does not load: %v", path, err)
		}
		pool := x509.NewCertPool()
		pool.AppendCertsFromPEM(readAll(t, caPath))
		if _, err := pair.Leaf.Verify(x509.VerifyOptions{Roots: pool, DNSName: edgeletapiServerDNSName}); err != nil {
			t.Fatalf("empty %s: server certificate does not verify: %v", path, err)
		}
	}
}

// Power can fail after the new server files are written and before the CA is.
func TestEnsureEdgeletAPIPKIFinishesInterruptedGeneration(t *testing.T) {
	orig := utils.SNAPCommon
	utils.SNAPCommon = t.TempDir()
	t.Cleanup(func() { utils.SNAPCommon = orig })

	caPath, certPath, keyPath, err := EnsureEdgeletAPIPKI()
	if err != nil {
		t.Fatal(err)
	}
	oldCA := readAll(t, caPath)
	if err := generateEdgeletAPIPKI(caPath, certPath, keyPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(caPath, oldCA, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, _, _, err := EnsureEdgeletAPIPKI(); err != nil {
		t.Fatal(err)
	}
	if !edgeletAPIPKIUsable(caPath, certPath, keyPath) {
		t.Fatal("the server certificate is not signed by the CA")
	}
}

func readAll(t *testing.T, paths ...string) []byte {
	t.Helper()
	var all []byte
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, data...)
	}
	return all
}
