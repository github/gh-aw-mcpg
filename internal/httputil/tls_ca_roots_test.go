package httputil_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/github/gh-aw-mcpg/internal/httputil"
)

func TestLoadSystemCARoots(t *testing.T) {
	dir := t.TempDir()

	t.Run("missing file", func(t *testing.T) {
		pool, err := httputil.LoadSystemCARoots(filepath.Join(dir, "does-not-exist.pem"))
		require.Error(t, err)
		assert.Nil(t, pool)
		assert.ErrorContains(t, err, "unable to read custom CA certificate file")
	})

	t.Run("valid CA adds to system roots", func(t *testing.T) {
		certs := generateMTLSCerts(t, t.TempDir())
		pool, err := httputil.LoadSystemCARoots(certs.caCertPath)
		require.NoError(t, err)
		require.NotNil(t, pool)
	})

	validCerts := generateMTLSCerts(t, t.TempDir())
	validCAPEM, err := os.ReadFile(validCerts.caCertPath)
	require.NoError(t, err)

	invalidTests := []struct {
		name    string
		content string
		wantErr string
	}{
		{name: "empty file", content: "", wantErr: "contains no valid CA certificates"},
		{name: "garbage text", content: "NOT A VALID PEM", wantErr: "contains invalid PEM data"},
		{
			name:    "non-certificate PEM block",
			content: "-----BEGIN PRIVATE KEY-----\nbm90IHZhbGlk\n-----END PRIVATE KEY-----\n",
			wantErr: "non-certificate PEM block",
		},
		{
			name:    "invalid DER certificate body",
			content: "-----BEGIN CERTIFICATE-----\nbm90IHZhbGlk\n-----END CERTIFICATE-----\n",
			wantErr: "invalid CA certificate",
		},
		{
			name:    "text glued to BEGIN marker without newline",
			content: "junk-----BEGIN CERTIFICATE-----\nbm90IHZhbGlk\n-----END CERTIFICATE-----\n",
			wantErr: "contains invalid PEM data",
		},
		{
			name:    "END marker before BEGIN marker",
			content: "-----END CERTIFICATE-----\n-----BEGIN CERTIFICATE-----\nbm90IHZhbGlk\n-----END CERTIFICATE-----\n",
			wantErr: "contains invalid PEM data",
		},
		{
			name:    "second BEGIN marker glued to first block body",
			content: "-----BEGIN CERTIFICATE-----\nbm90IHZhbGlk-----BEGIN CERTIFICATE-----\n-----END CERTIFICATE-----\n",
			wantErr: "contains invalid PEM data",
		},
		{
			name:    "stray END marker after valid certificate block",
			content: string(validCAPEM) + "-----END CERTIFICATE-----\n",
			wantErr: "contains invalid PEM data",
		},
	}
	for _, tt := range invalidTests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(dir, "bad-"+tt.name+".pem")
			require.NoError(t, os.WriteFile(path, []byte(tt.content), 0o600))

			pool, err := httputil.LoadSystemCARoots(path)
			require.Error(t, err)
			assert.Nil(t, pool)
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}
