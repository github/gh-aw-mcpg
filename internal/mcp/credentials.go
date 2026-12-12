package mcp

import (
	"context"
	"sync"

	"github.com/github/gh-aw-mcpg/internal/logger"
)

var logCredentials = logger.ForFile()

type credentialCollectorKey struct{}

// CredentialCollector holds credentials used by HTTP requests in one invocation.
type CredentialCollector struct {
	mu     sync.Mutex
	values map[string]struct{}
}

// WithCredentialCollector associates a new invocation-scoped collector with ctx.
func WithCredentialCollector(ctx context.Context) (context.Context, *CredentialCollector) {
	logCredentials.Print("Attaching new credential collector to context")
	c := &CredentialCollector{values: make(map[string]struct{})}
	return context.WithValue(ctx, credentialCollectorKey{}, c), c
}

func collectCredential(ctx context.Context, value string) {
	if value == "" {
		return
	}
	c, ok := ctx.Value(credentialCollectorKey{}).(*CredentialCollector)
	if !ok || c == nil {
		logCredentials.Print("No credential collector in context, skipping credential collection")
		return
	}
	c.mu.Lock()
	c.values[value] = struct{}{}
	count := len(c.values)
	c.mu.Unlock()
	logCredentials.Printf("Collected credential: uniqueCount=%d", count)
}

// Credentials returns a snapshot, independent of concurrent HTTP requests.
func (c *CredentialCollector) Credentials() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	values := make([]string, 0, len(c.values))
	for value := range c.values {
		values = append(values, value)
	}
	logCredentials.Printf("Returning credential snapshot: count=%d", len(values))
	return values
}
