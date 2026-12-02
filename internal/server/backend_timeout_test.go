package server

import (
	"context"
	"testing"
	"time"

	"github.com/github/gh-aw-mcpg/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWithToolTimeoutAdditionalCoverage(t *testing.T) {
	for _, tt := range []struct {
		name        string
		cfg         *config.Config
		wantSeconds int
	}{
		{name: "nil config"},
		{name: "empty config", cfg: &config.Config{}},
		{
			name: "gateway only",
			cfg: &config.Config{
				Gateway: &config.GatewayConfig{ToolTimeout: 60},
			},
			wantSeconds: 60,
		},
		{
			name: "per-server only",
			cfg: &config.Config{
				Servers: map[string]*config.ServerConfig{"backend": {ToolTimeout: 30}},
			},
			wantSeconds: 30,
		},
		{
			name: "per-server overrides shorter gateway",
			cfg: &config.Config{
				Gateway: &config.GatewayConfig{ToolTimeout: 10},
				Servers: map[string]*config.ServerConfig{"backend": {ToolTimeout: 30}},
			},
			wantSeconds: 30,
		},
		{
			name: "per-server overrides longer gateway",
			cfg: &config.Config{
				Gateway: &config.GatewayConfig{ToolTimeout: 60},
				Servers: map[string]*config.ServerConfig{"backend": {ToolTimeout: 30}},
			},
			wantSeconds: 30,
		},
		{
			name: "zero per-server falls back",
			cfg: &config.Config{
				Gateway: &config.GatewayConfig{ToolTimeout: 60},
				Servers: map[string]*config.ServerConfig{"backend": {}},
			},
			wantSeconds: 60,
		},
		{
			name: "negative per-server falls back",
			cfg: &config.Config{
				Gateway: &config.GatewayConfig{ToolTimeout: 60},
				Servers: map[string]*config.ServerConfig{"backend": {ToolTimeout: -1}},
			},
			wantSeconds: 60,
		},
		{
			name: "nil server falls back",
			cfg: &config.Config{
				Gateway: &config.GatewayConfig{ToolTimeout: 60},
				Servers: map[string]*config.ServerConfig{"backend": nil},
			},
			wantSeconds: 60,
		},
		{
			name: "other server ignored",
			cfg: &config.Config{
				Servers: map[string]*config.ServerConfig{"other": {ToolTimeout: 30}},
			},
		},
		{
			name: "non-positive timeouts ignored",
			cfg: &config.Config{
				Gateway: &config.GatewayConfig{ToolTimeout: -1},
				Servers: map[string]*config.ServerConfig{"backend": {}},
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			us := &UnifiedServer{cfg: tt.cfg}
			parent, cancelParent := context.WithCancel(context.Background())
			defer cancelParent()

			before := time.Now()
			ctx, cancel := us.withToolTimeout(parent, "backend", "test")
			defer cancel()
			after := time.Now()

			deadline, ok := ctx.Deadline()
			if tt.wantSeconds == 0 {
				assert.False(t, ok)
				assert.Same(t, parent, ctx)
				cancel()
				assert.NoError(t, parent.Err(), "no-op cancel must not cancel the parent")
				return
			}
			require.True(t, ok)
			timeout := time.Duration(tt.wantSeconds) * time.Second
			assert.WithinRange(t, deadline, before.Add(timeout), after.Add(timeout))
			cancel()
			require.ErrorIs(t, ctx.Err(), context.Canceled)
			assert.NoError(t, parent.Err())
		})
	}
}

func TestWithToolTimeoutPreservesParentDeadline(t *testing.T) {
	us := &UnifiedServer{cfg: &config.Config{Gateway: &config.GatewayConfig{ToolTimeout: 60}}}
	parent, cancelParent := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelParent()

	ctx, cancel := us.withToolTimeout(parent, "backend", "test")
	defer cancel()

	wantDeadline, _ := parent.Deadline()
	deadline, ok := ctx.Deadline()
	require.True(t, ok)
	assert.Equal(t, wantDeadline, deadline)
	cancelParent()
	assert.ErrorIs(t, ctx.Err(), context.Canceled)
}
