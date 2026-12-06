package mcp

import (
	"context"
	"sync"
)

type credentialCollectorKey struct{}

// CredentialCollector holds credentials used by HTTP requests in one invocation.
type CredentialCollector struct {
	mu     sync.Mutex
	values map[string]struct{}
}

// WithCredentialCollector associates a new invocation-scoped collector with ctx.
func WithCredentialCollector(ctx context.Context) (context.Context, *CredentialCollector) {
	c := &CredentialCollector{values: make(map[string]struct{})}
	return context.WithValue(ctx, credentialCollectorKey{}, c), c
}

func collectCredential(ctx context.Context, value string) {
	if value == "" {
		return
	}
	c, ok := ctx.Value(credentialCollectorKey{}).(*CredentialCollector)
	if !ok || c == nil {
		return
	}
	c.mu.Lock()
	c.values[value] = struct{}{}
	c.mu.Unlock()
}

// Credentials returns a snapshot, independent of concurrent HTTP requests.
func (c *CredentialCollector) Credentials() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	values := make([]string, 0, len(c.values))
	for value := range c.values {
		values = append(values, value)
	}
	return values
}
