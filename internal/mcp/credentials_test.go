package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type rotatingTestTokenSource struct{ next atomic.Int64 }

func (s *rotatingTestTokenSource) Token(_ context.Context, _ string) (string, error) {
	return fmt.Sprintf("rotated-token-%d", s.next.Add(1)), nil
}

func TestCredentialCollectorHTTPInvocationIsolation(t *testing.T) {
	backend := sdk.NewServer(&sdk.Implementation{Name: "credential-test", Version: "1"}, nil)
	backend.AddTool(&sdk.Tool{Name: "echo", InputSchema: map[string]any{"type": "object"}},
		func(_ context.Context, _ *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "ok"}}}, nil
		})
	handler := sdk.NewStreamableHTTPHandler(func(_ *http.Request) *sdk.Server { return backend }, nil)
	var observed sync.Map
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, "read failed", http.StatusBadRequest)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			var request struct {
				Method string `json:"method"`
				Params struct {
					Arguments struct {
						ID string `json:"id"`
					} `json:"arguments"`
				} `json:"params"`
			}
			if json.Unmarshal(body, &request) == nil && request.Method == "tools/call" {
				observed.Store(request.Params.Arguments.ID, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
			}
		}
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()

	conn, err := NewHTTPConnection(context.Background(), "test", server.URL, nil, &rotatingTestTokenSource{}, "audience", 0, 0)
	require.NoError(t, err)
	defer conn.Close()

	var wg sync.WaitGroup
	for n := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id := fmt.Sprint(n)
			ctx, collector := WithCredentialCollector(context.Background())
			resp, err := conn.SendRequestWithServerID(ctx, "tools/call", map[string]any{
				"name": "echo", "arguments": map[string]any{"id": id},
			}, "test")
			if !assert.NoError(t, err) || !assert.NotNil(t, resp) {
				return
			}
			assert.Nil(t, resp.Error) // *ResponseError is not an error.
			actual, ok := observed.Load(id)
			if assert.True(t, ok) {
				assert.Equal(t, []string{actual.(string)}, collector.Credentials())
			}
		}()
	}
	wg.Wait()
}

func TestCredentialCollectorSnapshotsAllRefreshes(t *testing.T) {
	ctx, collector := WithCredentialCollector(context.Background())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	client := buildHTTPClientWithOIDC(server.Client(), &rotatingTestTokenSource{}, "audience")
	send := func() {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
		require.NoError(t, err)
		resp, err := client.Do(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
	}
	send()
	first := collector.Credentials()
	send()
	assert.Equal(t, []string{"rotated-token-1"}, first)
	assert.ElementsMatch(t, []string{"rotated-token-1", "rotated-token-2"}, collector.Credentials())
	collectCredential(context.Background(), "unrelated")
	assert.ElementsMatch(t, []string{"rotated-token-1", "rotated-token-2"}, collector.Credentials())
}
