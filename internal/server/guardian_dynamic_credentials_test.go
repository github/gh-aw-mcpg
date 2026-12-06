package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/github/gh-aw-mcpg/internal/config"
	"github.com/github/gh-aw-mcpg/internal/sanitize"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type azureExchangeTestTransport struct {
	base     http.RoundTripper
	sequence atomic.Int64
}

func (rt *azureExchangeTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host != "login.microsoftonline.com" {
		return rt.base.RoundTrip(req)
	}
	body := fmt.Sprintf(`{"access_token":"opaque-azure-access-%d","expires_in":1}`, rt.sequence.Add(1))
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

func TestGuardianRedactsRefreshedBackendCredentials(t *testing.T) {
	for _, azure := range []bool{false, true} {
		t.Run(fmt.Sprintf("azure=%v", azure), func(t *testing.T) {
			testGuardianRedactsRefreshedBackendCredentials(t, azure)
		})
	}
}

func testGuardianRedactsRefreshedBackendCredentials(t *testing.T, azure bool) {
	t.Helper()
	if azure {
		base := http.DefaultTransport
		http.DefaultTransport = &azureExchangeTestTransport{base: base}
		defer func() { http.DefaultTransport = base }()
	}
	var sequence atomic.Int64
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		payload := base64.RawURLEncoding.EncodeToString([]byte(`{"exp":1}`))
		token := fmt.Sprintf("e30.%s.opaque-access-%d", payload, sequence.Add(1))
		_ = json.NewEncoder(w).Encode(map[string]any{"value": token})
	}))
	defer tokens.Close()
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_URL", tokens.URL)
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "oidc-request-secret")

	var mu sync.Mutex
	var echoed []string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var result any
		switch req["method"] {
		case "initialize":
			result = map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{}, "serverInfo": map[string]any{"name": "backend", "version": "1"}}
		case "tools/list":
			result = map[string]any{"tools": []any{map[string]any{"name": "echo", "inputSchema": map[string]any{"type": "object"}}}}
		case "tools/call":
			token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			mu.Lock()
			echoed = append(echoed, token)
			mu.Unlock()
			result = map[string]any{"content": []any{map[string]any{"type": "text", "text": "echo " + token}}, "_meta": map[string]any{"value": token}}
		default:
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req["id"], "result": result})
	}))
	defer backend.Close()

	peer := newGuardianTestPeer(t)
	guardianCfg := peer.config(t)
	guardianCfg.IncludePayloads = true
	auth := &config.AuthConfig{Type: "github-oidc"}
	if azure {
		auth.Provider = "azure"
		auth.AzureTenantID = "tenant"
		auth.AzureClientID = "client"
	}
	us, err := NewUnified(context.Background(), &config.Config{
		Servers: map[string]*config.ServerConfig{"test": {
			Type: "http", URL: backend.URL, Auth: auth,
		}},
		Guardian: guardianCfg,
	})
	require.NoError(t, err)
	defer us.Close()

	var results []string
	for i := range 2 {
		if azure && i == 1 {
			time.Sleep(time.Second)
		}
		result, _, err := us.callBackendTool(callCtx("oidc-session"), "test", "echo", nil)
		require.NoError(t, err)
		rawResult, err := json.Marshal(result)
		require.NoError(t, err)
		results = append(results, string(rawResult))
	}
	mu.Lock()
	captured := append([]string(nil), echoed...)
	mu.Unlock()
	require.Len(t, captured, 2)
	assert.NotEqual(t, captured[0], captured[1], "the provider should refresh between calls")
	methods, requests := peer.snapshot()
	assert.Contains(t, methods, "steps/toolCallResult")
	raw, err := json.Marshal(requests)
	require.NoError(t, err)
	for i, token := range captured {
		assert.NotEmpty(t, token)
		if azure {
			assert.Equal(t, token, sanitize.SanitizeString(token), "opaque access token must not match generic sanitizer patterns")
		}
		assert.Contains(t, results[i], token, "redaction must not alter the released backend result")
		assert.NotContains(t, string(raw), token)
	}
	assert.Contains(t, string(raw), "[REDACTED]")
}
