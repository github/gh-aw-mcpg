package server

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/github/gh-aw-mcpg/internal/config"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFailCall(t *testing.T) {
	for _, code := range []int{http.StatusForbidden, http.StatusTooManyRequests, http.StatusInternalServerError} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			status := http.StatusOK
			cause := errors.New("tool call failed")
			result, data, err := failCall(&status, code, cause)

			assert.Equal(t, code, status)
			require.ErrorIs(t, err, cause)
			assert.Nil(t, data)
			require.NotNil(t, result)
			assert.True(t, result.IsError)
			assert.Equal(t, []sdk.Content{&sdk.TextContent{Text: cause.Error()}}, result.Content)
		})
	}
}

func TestWithToolTimeout(t *testing.T) {
	tests := []struct {
		name        string
		cfg         *config.Config
		wantTimeout time.Duration
	}{
		{name: "nil config"},
		{name: "empty config", cfg: &config.Config{}},
		{
			name: "per-server only",
			cfg: &config.Config{
				Servers: map[string]*config.ServerConfig{"backend": {ToolTimeout: 10}},
			},
			wantTimeout: 10 * time.Second,
		},
		{
			name: "per-server overrides global",
			cfg: &config.Config{
				Gateway: &config.GatewayConfig{ToolTimeout: 5},
				Servers: map[string]*config.ServerConfig{"backend": {ToolTimeout: 10}},
			},
			wantTimeout: 10 * time.Second,
		},
		{
			name: "global only",
			cfg: &config.Config{
				Gateway: &config.GatewayConfig{ToolTimeout: 20},
			},
			wantTimeout: 20 * time.Second,
		},
		{
			name: "zero per-server falls back to global",
			cfg: &config.Config{
				Gateway: &config.GatewayConfig{ToolTimeout: 20},
				Servers: map[string]*config.ServerConfig{"backend": {}},
			},
			wantTimeout: 20 * time.Second,
		},
		{
			name: "negative per-server falls back to global",
			cfg: &config.Config{
				Gateway: &config.GatewayConfig{ToolTimeout: 20},
				Servers: map[string]*config.ServerConfig{"backend": {ToolTimeout: -1}},
			},
			wantTimeout: 20 * time.Second,
		},
		{
			name: "nil server falls back to global",
			cfg: &config.Config{
				Gateway: &config.GatewayConfig{ToolTimeout: 20},
				Servers: map[string]*config.ServerConfig{"backend": nil},
			},
			wantTimeout: 20 * time.Second,
		},
		{
			name: "neither timeout set",
			cfg: &config.Config{
				Gateway: &config.GatewayConfig{},
				Servers: map[string]*config.ServerConfig{"backend": {}},
			},
		},
		{
			name: "negative global timeout",
			cfg: &config.Config{
				Gateway: &config.GatewayConfig{ToolTimeout: -1},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			us := &UnifiedServer{cfg: tt.cfg}
			parent := context.Background()
			before := time.Now()
			ctx, cancel := us.withToolTimeout(parent, "backend", "test")
			require.NotNil(t, cancel)
			defer cancel()
			after := time.Now()

			deadline, ok := ctx.Deadline()
			if tt.wantTimeout == 0 {
				assert.False(t, ok)
				assert.Equal(t, parent, ctx)
				cancel()
				assert.NoError(t, ctx.Err())
				return
			}

			require.True(t, ok)
			assert.False(t, deadline.Before(before.Add(tt.wantTimeout)))
			assert.False(t, deadline.After(after.Add(tt.wantTimeout)))
			cancel()
			require.ErrorIs(t, ctx.Err(), context.Canceled)
			assert.NoError(t, parent.Err())
		})
	}
}

func TestWithToolTimeout_PreservesParentDeadline(t *testing.T) {
	for _, timeout := range []int{0, 60} {
		t.Run((time.Duration(timeout) * time.Second).String(), func(t *testing.T) {
			us := &UnifiedServer{cfg: &config.Config{
				Gateway: &config.GatewayConfig{ToolTimeout: timeout},
			}}
			wantDeadline := time.Now().Add(time.Second)
			parent, parentCancel := context.WithDeadline(context.Background(), wantDeadline)
			defer parentCancel()

			ctx, cancel := us.withToolTimeout(parent, "backend", "test")
			defer cancel()

			deadline, ok := ctx.Deadline()
			require.True(t, ok)
			assert.Equal(t, wantDeadline, deadline)
			parentCancel()
			assert.ErrorIs(t, ctx.Err(), context.Canceled)
		})
	}
}
