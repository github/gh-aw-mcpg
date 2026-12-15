package config

import (
	"bytes"
	"os"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAuthorizationDebugLogging(t *testing.T) {
	const marker = "AUTHORIZATION_DEBUG_TEST"
	if os.Getenv(marker) == "1" {
		scheme, value, ok := SplitAuthorizationHeader("Authorization", "sensitive-first-field sensitive-second-field")
		require.True(t, ok)
		assert.Equal(t, "sensitive-first-field", scheme)
		assert.Equal(t, "sensitive-second-field", value)

		decoded, ok := DecodeBasicCredential(scheme, value)
		assert.False(t, ok)
		assert.Empty(t, decoded)

		decoded, ok = DecodeBasicCredential("Basic", "dXNlcjpwYXNz")
		assert.True(t, ok)
		assert.Equal(t, "user:pass", decoded)

		_, ok = DecodeBasicCredential("Basic", "invalid-base64!")
		assert.False(t, ok)
		_, _, ok = SplitAuthorizationHeader("Proxy-Authorization", "only-one-field")
		assert.False(t, ok)
		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestAuthorizationDebugLogging$")
	cmd.Env = append(os.Environ(), marker+"=1", "DEBUG=config:authorization")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	require.NoError(t, cmd.Run(), stderr.String())
	output := stderr.String()
	assert.Contains(t, output, "Split Authorization header")
	assert.Contains(t, output, "Skipping basic credential decode")
	assert.Contains(t, output, "Failed to base64-decode basic credential")
	assert.Contains(t, output, "Ignoring Proxy-Authorization header")
	for _, sensitive := range []string{"sensitive-first-field", "sensitive-second-field", "dXNlcjpwYXNz", "user:pass", "invalid-base64!", "only-one-field"} {
		assert.NotContains(t, output, sensitive)
	}
}
