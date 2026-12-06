package server

import (
	"context"
	"encoding/base64"
	"os"
	"sync/atomic"
	"testing"

	"github.com/github/gh-aw-mcpg/internal/acs"
	"github.com/github/gh-aw-mcpg/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestGuardianUpstreamReference exercises the unchanged pinned upstream Go
// custom-engine Guardian over HTTP. It is opt-in to keep normal tests offline.
func TestGuardianUpstreamReference(t *testing.T) {
	endpoint := os.Getenv("AWMG_ACS_REFERENCE_URL")
	if endpoint == "" {
		t.Skip("set AWMG_ACS_REFERENCE_URL, AWMG_ACS_REFERENCE_SECRET and AWMG_ACS_REFERENCE_KEY_ID for the pinned upstream Guardian")
	}
	require.NotEmpty(t, os.Getenv("AWMG_ACS_REFERENCE_SECRET"))
	keyID := os.Getenv("AWMG_ACS_REFERENCE_KEY_ID")
	require.NotEmpty(t, keyID)
	t.Logf("ACS v%s reference pin %s", acs.ProtocolVersion, acs.UpstreamCommit)
	for _, invalidKey := range []bool{false, true} {
		name := "signed request and result allowed"
		secretEnv := "AWMG_ACS_REFERENCE_SECRET"
		if invalidKey {
			name = "reference rejects invalid request signature"
			secretEnv = "AWMG_ACS_INVALID_REFERENCE_SECRET"
			t.Setenv(secretEnv, base64.StdEncoding.EncodeToString(make([]byte, 32)))
		}
		t.Run(name, func(t *testing.T) {
			var count atomic.Int32
			backend := newBackendWithToolResponseAndCounter(t, "test_tool", defaultToolResponse, &count)
			t.Cleanup(backend.Close)
			us, err := NewUnified(context.Background(), &config.Config{
				Servers: map[string]*config.ServerConfig{"test-server": {Type: "http", URL: backend.URL}},
				Guardian: &config.GuardianConfig{
					Endpoint: endpoint, SecretEnv: secretEnv, KeyID: keyID, TimeoutMS: 5000,
				},
			})
			require.NoError(t, err)
			t.Cleanup(func() { _ = us.Close() })
			result, data, err := us.callBackendTool(callCtx("local-reference-session"), "test-server", "test_tool", map[string]any{"message": "interoperability"})
			require.NotNil(t, result)
			if invalidKey {
				require.Error(t, err)
				assert.True(t, result.IsError)
				assert.Nil(t, data)
				assert.Zero(t, count.Load())
			} else {
				require.NoError(t, err)
				assert.False(t, result.IsError)
				assert.NotNil(t, data)
				assert.EqualValues(t, 1, count.Load())
			}
		})
	}
}
