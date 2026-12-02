package delegation

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewControlCapabilityRejectsShortSecret(t *testing.T) {
	tests := []struct {
		name   string
		secret string
	}{
		{name: "short literal", secret: "too-short"},
		{name: "empty", secret: ""},
		{name: "one byte below floor", secret: strings.Repeat("a", minControlCapabilityBytes-1)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			capability, err := NewControlCapability(tt.secret)
			require.Error(t, err)
			assert.Nil(t, capability)
			assert.ErrorContains(t, err, "must be at least 32 bytes")
		})
	}
}

func TestNewControlCapabilityAcceptsFloorLengthSecret(t *testing.T) {
	capability, err := NewControlCapability(strings.Repeat("a", minControlCapabilityBytes))
	require.NoError(t, err)
	require.NotNil(t, capability)
}

func TestControlCapabilityAuthenticate(t *testing.T) {
	secret := strings.Repeat("a", 40)
	capability, err := NewControlCapability(secret)
	require.NoError(t, err)

	const missing = "missing delegation-control capability"
	const invalid = "invalid delegation-control capability"

	tests := []struct {
		name    string
		header  string
		wantErr string
	}{
		{name: "accepts bearer scheme", header: "Bearer " + secret},
		{name: "accepts bare value per MCP spec 7.1", header: secret},
		{name: "rejects empty header", header: "", wantErr: missing},
		{name: "rejects empty bearer", header: "Bearer ", wantErr: missing},
		{name: "rejects lowercase bearer prefix", header: "bearer " + secret, wantErr: invalid},
		{name: "rejects uppercase bearer prefix", header: "BEARER " + secret, wantErr: invalid},
		{name: "rejects bearer with double space", header: "Bearer  " + secret, wantErr: invalid},
		{name: "rejects bearer with tab separator", header: "Bearer\t" + secret, wantErr: invalid},
		{name: "rejects leading space before bearer", header: " Bearer " + secret, wantErr: invalid},
		{name: "rejects nested bearer prefix", header: "Bearer Bearer " + secret, wantErr: invalid},
		{name: "rejects token scheme", header: "token " + secret, wantErr: invalid},
		{name: "rejects wrong secret", header: strings.Repeat("b", 40), wantErr: invalid},
		{name: "rejects truncated secret", header: secret[:len(secret)-1], wantErr: invalid},
		{name: "rejects arbitrary secret of same length", header: strings.Repeat("c", 40), wantErr: invalid},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := capability.Authenticate(tt.header)
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestControlCapabilityAuthenticateSecretWithBearerPrefix(t *testing.T) {
	secret := "Bearer " + strings.Repeat("a", 40)
	capability, err := NewControlCapability(secret)
	require.NoError(t, err)

	assert.NoError(t, capability.Authenticate("Bearer "+secret), "one Bearer prefix is stripped from the header before comparison")
	assert.Error(t, capability.Authenticate(secret), "bare secret that itself starts with Bearer must not match a stripped header")
}
