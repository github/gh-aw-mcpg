package config

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExpandAuthVariables(t *testing.T) {
	t.Run("nil config", func(t *testing.T) {
		require.NoError(t, expandAuthVariables(nil, "backend"))
	})

	t.Run("expands all fields", func(t *testing.T) {
		t.Setenv("TEST_AUTH_FIELD", "expanded")
		auth := &AuthConfig{
			Audience:      "${TEST_AUTH_FIELD}/audience",
			AzureTenantID: "${TEST_AUTH_FIELD}/tenant",
			AzureClientID: "${TEST_AUTH_FIELD}/client",
			AzureScope:    "${TEST_AUTH_FIELD}/scope",
			AzureCloud:    "${TEST_AUTH_FIELD}/cloud",
		}

		require.NoError(t, expandAuthVariables(auth, "backend"))
		assert.Equal(t, &AuthConfig{
			Audience:      "expanded/audience",
			AzureTenantID: "expanded/tenant",
			AzureClientID: "expanded/client",
			AzureScope:    "expanded/scope",
			AzureCloud:    "expanded/cloud",
		}, auth)
	})

	t.Run("empty and literal fields", func(t *testing.T) {
		t.Setenv("TEST_AUTH_FIELD", "")
		auth := &AuthConfig{Audience: "${TEST_AUTH_FIELD}", AzureCloud: "public"}

		require.NoError(t, expandAuthVariables(auth, "backend"))
		assert.Equal(t, &AuthConfig{AzureCloud: "public"}, auth)
	})

	t.Run("first error preserves earlier expansions and leaves later fields alone", func(t *testing.T) {
		t.Setenv("TEST_AUTH_FIELD", "expanded")
		t.Setenv("UNDEFINED_AUTH_FIELD_XYZZY", "")
		t.Setenv("LATER_UNDEFINED_AUTH_FIELD_XYZZY", "")
		require.NoError(t, os.Unsetenv("UNDEFINED_AUTH_FIELD_XYZZY"))
		require.NoError(t, os.Unsetenv("LATER_UNDEFINED_AUTH_FIELD_XYZZY"))
		auth := &AuthConfig{
			Audience:      "${TEST_AUTH_FIELD}",
			AzureClientID: "${UNDEFINED_AUTH_FIELD_XYZZY}",
			AzureScope:    "${LATER_UNDEFINED_AUTH_FIELD_XYZZY}",
		}
		err := expandAuthVariables(auth, "my-backend")
		require.Error(t, err)
		require.ErrorContains(t, err, "servers.my-backend.auth.azureClientId")
		require.ErrorContains(t, err, "UNDEFINED_AUTH_FIELD_XYZZY")
		assert.Equal(t, "expanded", auth.Audience)
		assert.Equal(t, "${UNDEFINED_AUTH_FIELD_XYZZY}", auth.AzureClientID)
		assert.Equal(t, "${LATER_UNDEFINED_AUTH_FIELD_XYZZY}", auth.AzureScope)
	})
}
