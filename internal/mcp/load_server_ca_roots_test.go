package mcp

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func generateTestCertPEM(t *testing.T, isCA bool) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  isCA,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func writeTempFile(t *testing.T, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(path, data, 0o600))
	return path
}

func TestLoadServerCARoots(t *testing.T) {
	validCA := generateTestCertPEM(t, true)
	nonCA := generateTestCertPEM(t, false)
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("x")})
	badCert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("not der")})

	tests := []struct {
		name    string
		content []byte
		errPart string
	}{
		{"valid CA", validCA, ""},
		{"multiple CAs with trailing whitespace", append(append([]byte{}, validCA...), append(generateTestCertPEM(t, true), []byte("\n  \n")...)...), ""},
		{"multiple CRLF CAs", []byte(strings.ReplaceAll(string(validCA)+string(generateTestCertPEM(t, true)), "\n", "\r\n")), ""},
		{"annotated CAs", []byte("# bundle\nBag Attributes\n    friendlyName: first\n" + string(validCA) + "\nBag Attributes\n    friendlyName: second\n" + string(generateTestCertPEM(t, true)) + "# end\n"), ""},
		{"invalid PEM data", []byte("garbage"), "invalid PEM data"},
		{"malformed block before valid CA", append([]byte("-----BEGIN CERTIFICATE-----\ninvalid\n"), validCA...), "invalid PEM data"},
		{"malformed block after valid CA", append(append([]byte{}, validCA...), []byte("-----BEGIN CERTIFICATE-----\ninvalid\n")...), "invalid PEM data"},
		{"annotated non-CA certificate", []byte("# bundle\n" + string(validCA) + "Bag Attributes\n" + string(nonCA)), "invalid CA certificate"},
		{"labeled CAs", append(append(append([]byte("Bag Attributes\n    friendlyName: test CA\n"), validCA...), []byte("# Issuer: test CA\n")...), validCA...), ""},
		{"complete malformed block before valid CA", append([]byte("-----BEGIN CERTIFICATE-----\ninvalid\n-----END CERTIFICATE-----\n"), validCA...), "invalid PEM data"},
		{"labeled malformed block before valid CA", append([]byte("# Issuer: test CA\n-----BEGIN CERTIFICATE-----\ninvalid\n-----END CERTIFICATE-----\n"), validCA...), "invalid PEM data"},
		{"labeled malformed block after valid CA", append(append([]byte{}, validCA...), []byte("# Issuer: bad CA\n-----BEGIN CERTIFICATE-----\ninvalid\n-----END CERTIFICATE-----\n")...), "invalid PEM data"},
		{"non-CA after valid CA", append(append([]byte{}, validCA...), nonCA...), "invalid CA certificate"},
		{"non-certificate block", keyPEM, "non-certificate PEM block"},
		{"unparseable certificate", badCert, "invalid CA certificate"},
		{"non-CA certificate", nonCA, "invalid CA certificate"},
		{"empty file", []byte{}, "no valid CA certificates"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			roots, err := loadServerCARoots("srv", writeTempFile(t, tt.content))
			if tt.errPart != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.errPart)
				assert.Contains(t, err.Error(), `"srv"`)
				assert.Nil(t, roots)
				return
			}
			require.NoError(t, err)
			assert.NotNil(t, roots)
		})
	}

	t.Run("empty path returns nil pool", func(t *testing.T) {
		roots, err := loadServerCARoots("srv", "")
		require.NoError(t, err)
		assert.Nil(t, roots)
	})

	t.Run("missing file", func(t *testing.T) {
		roots, err := loadServerCARoots("srv", filepath.Join(t.TempDir(), "missing.pem"))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "unable to read custom CA certificate file")
		assert.Nil(t, roots)
	})
}
