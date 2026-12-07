package server

import (
	"context"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/github/gh-aw-mcpg/internal/acs"
	"github.com/github/gh-aw-mcpg/internal/config"
	"github.com/github/gh-aw-mcpg/internal/difc"
	"github.com/github/gh-aw-mcpg/internal/logger"
	"github.com/gowebpki/jcs"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// This peer verifies and signs independently of the production ACS client.
type guardianTestPeer struct {
	server    *httptest.Server
	mu        sync.Mutex
	methods   []string
	requests  []map[string]any
	decisions map[string]string
	badSign   bool
	delay     time.Duration
}

var guardianTestKey = []byte("0123456789abcdef0123456789abcdef")

func newGuardianTestPeer(t *testing.T) *guardianTestPeer {
	t.Helper()
	p := &guardianTestPeer{decisions: make(map[string]string)}
	p.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request map[string]any
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "invalid test envelope", http.StatusBadRequest)
			return
		}
		params, ok := request["params"].(map[string]any)
		if !ok {
			http.Error(w, "missing params", http.StatusBadRequest)
			return
		}
		metadata, ok := params["metadata"].(map[string]any)
		if !ok {
			http.Error(w, "missing metadata", http.StatusBadRequest)
			return
		}
		sessionID, _ := metadata["session_id"].(string)
		signature, ok := params["signature"].(map[string]any)
		if !ok {
			http.Error(w, "missing signature", http.StatusUnauthorized)
			return
		}
		delete(params, "signature")
		expected, err := guardianTestMAC(request, sessionID)
		if err != nil || signature["value"] != expected {
			http.Error(w, "invalid signature", http.StatusUnauthorized)
			return
		}
		method, _ := request["method"].(string)
		p.mu.Lock()
		p.methods = append(p.methods, method)
		p.requests = append(p.requests, request)
		p.mu.Unlock()
		if p.delay > 0 && method == "steps/toolCallRequest" {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(p.delay):
			}
		}
		var result map[string]any
		if method == "handshake/hello" {
			result = map[string]any{
				"negotiated_version":             "0.1.0",
				"methods_evaluated":              []string{"steps/sessionStart", "steps/toolCallRequest", "steps/toolCallResult", "steps/sessionEnd"},
				"selected_transport":             "http",
				"signature_algorithms_supported": []string{"HMAC-SHA256"},
				"timeout_config":                 map[string]any{"default_ms": 10000},
				"skew_window_ms":                 300000,
				"on_decision_failure":            "deny",
				"profiles_accepted":              []string{},
			}
		} else {
			disposition := p.decisions[method]
			if disposition == "" {
				disposition = "allow"
			}
			result = map[string]any{
				"type":        "final",
				"acs_version": "0.1.0",
				"request_id":  params["request_id"],
				"decision":    disposition,
				"reasoning":   "test policy",
				"policy_references": []map[string]any{
					{"policy_id": "test-policy"},
				},
			}
		}
		response := map[string]any{"jsonrpc": "2.0", "id": request["id"], "result": result}
		value, err := guardianTestMAC(response, sessionID)
		if err != nil {
			http.Error(w, "cannot sign test response", http.StatusInternalServerError)
			return
		}
		if p.badSign && method == "steps/toolCallRequest" {
			value = base64.StdEncoding.EncodeToString(make([]byte, 32))
		}
		result["signature"] = map[string]any{"algorithm": "HMAC-SHA256", "key_id": "test-key", "value": value}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(response)
	}))
	t.Cleanup(p.server.Close)
	return p
}

func guardianTestMAC(envelope map[string]any, sessionID string) (string, error) {
	key, err := hkdf.Key(sha256.New, guardianTestKey, nil, sessionID, 32)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(envelope)
	if err != nil {
		return "", err
	}
	canonical, err := jcs.Transform(raw)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(canonical)
	return base64.StdEncoding.EncodeToString(mac.Sum(nil)), nil
}

func (p *guardianTestPeer) config(t *testing.T) *config.GuardianConfig {
	t.Helper()
	t.Setenv("ACS_GATEWAY_TEST_SECRET", base64.StdEncoding.EncodeToString(guardianTestKey))
	return &config.GuardianConfig{
		Endpoint: p.server.URL, SecretEnv: "ACS_GATEWAY_TEST_SECRET",
		KeyID: "test-key", TimeoutMS: 1000,
	}
}

func (p *guardianTestPeer) snapshot() ([]string, []map[string]any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.methods...), append([]map[string]any(nil), p.requests...)
}

func TestGuardianToolEnforcement(t *testing.T) {
	for _, tc := range []struct {
		name           string
		request        string
		result         string
		disabled       bool
		noInspection   bool
		badSign        bool
		timeout        bool
		wantBackend    int32
		wantError      bool
		wantInspection bool
	}{
		{name: "allow", wantBackend: 1, wantInspection: true},
		{name: "deny request", request: "deny", wantError: true},
		{name: "deny result", result: "deny", wantBackend: 1, wantError: true, wantInspection: true},
		{name: "unsupported modify", request: "modify", wantError: true},
		{name: "unsupported ask", request: "ask", wantError: true},
		{name: "unsupported defer", request: "defer", wantError: true},
		{name: "invalid decision", request: "not-a-decision", wantError: true},
		{name: "signature failure", badSign: true, wantError: true},
		{name: "authorization timeout", timeout: true, wantError: true},
		{name: "disabled", disabled: true, wantBackend: 1},
		{name: "inspection disabled", noInspection: true, wantBackend: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			peer := newGuardianTestPeer(t)
			peer.decisions["steps/toolCallRequest"] = tc.request
			peer.decisions["steps/toolCallResult"] = tc.result
			peer.badSign = tc.badSign
			if tc.timeout {
				peer.delay = time.Second
			}
			var count atomic.Int32
			backend := newBackendWithToolResponseAndCounter(t, "test_tool", defaultToolResponse, &count)
			t.Cleanup(backend.Close)
			cfg := &config.Config{
				Servers: map[string]*config.ServerConfig{"test-server": {Type: "http", URL: backend.URL}},
			}
			if !tc.disabled {
				cfg.Guardian = peer.config(t)
				if tc.noInspection {
					inspect := false
					cfg.Guardian.InspectResults = &inspect
				}
				if tc.timeout {
					cfg.Guardian.TimeoutMS = 20
				}
			}
			us, err := NewUnified(context.Background(), cfg)
			require.NoError(t, err)
			t.Cleanup(func() { _ = us.Close() })
			result, data, err := us.callBackendTool(callCtx("local-private-session"), "test-server", "test_tool", map[string]any{"message": "hello"})
			if tc.wantError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			require.NotNil(t, result)
			assert.Equal(t, tc.wantError, result.IsError)
			assert.Equal(t, tc.wantBackend, count.Load())
			if tc.wantError {
				assert.Nil(t, data, "withheld results must not enter middleware or response logs")
				b, marshalErr := json.Marshal(result)
				require.NoError(t, marshalErr)
				assert.NotContains(t, string(b), "tool result")
			}
			methods, _ := peer.snapshot()
			if tc.wantInspection {
				assert.Contains(t, methods, "steps/toolCallResult")
			} else {
				assert.NotContains(t, methods, "steps/toolCallResult")
			}
			if tc.disabled {
				assert.Empty(t, methods)
			}
		})
	}
}

func TestGuardianExistingPolicyPrecedence(t *testing.T) {
	for _, policy := range []string{"allowed-tools", "DIFC"} {
		t.Run(policy, func(t *testing.T) {
			peer := newGuardianTestPeer(t)
			var count atomic.Int32
			backend := newBackendWithToolResponseAndCounter(t, "test_tool", defaultToolResponse, &count)
			t.Cleanup(backend.Close)
			var us *UnifiedServer
			if policy == "DIFC" {
				resource := difc.NewLabeledResource("restricted-write")
				resource.Integrity.Label.Add(difc.Tag("approved:org/repo"))
				g := &difcTestGuard{name: "guardian-precedence", labelResourceResult: resource, labelResourceOp: difc.OperationWrite}
				us = makeUnifiedWithGuard(t, "guardian-precedence", g, backend, "strict")
			} else {
				var err error
				us, err = NewUnified(context.Background(), &config.Config{
					Servers: map[string]*config.ServerConfig{"test-server": {Type: "http", URL: backend.URL}},
				})
				require.NoError(t, err)
				us.allowedToolSets["test-server"] = map[string]bool{"other_tool": true}
			}
			t.Cleanup(func() { _ = us.Close() })
			client, err := acs.NewClient(peer.config(t))
			require.NoError(t, err)
			us.guardian = client
			result, _, err := us.callBackendTool(callCtx("policy-session"), "test-server", "test_tool", map[string]any{})
			require.Error(t, err)
			require.NotNil(t, result)
			assert.True(t, result.IsError)
			assert.Zero(t, count.Load())
			methods, _ := peer.snapshot()
			assert.Empty(t, methods, "a Guardian cannot authorize an operation denied by local guards")
		})
	}
}

func TestGuardianRoutedAndUnifiedHandlers(t *testing.T) {
	for _, routed := range []bool{false, true} {
		t.Run(fmt.Sprintf("routed=%v", routed), func(t *testing.T) {
			peer := newGuardianTestPeer(t)
			peer.decisions["steps/toolCallRequest"] = "deny"
			var count atomic.Int32
			backend := newBackendWithToolResponseAndCounter(t, "test_tool", defaultToolResponse, &count)
			t.Cleanup(backend.Close)
			us, err := NewUnified(context.Background(), &config.Config{
				Servers:  map[string]*config.ServerConfig{"test-server": {Type: "http", URL: backend.URL}},
				Guardian: peer.config(t),
			})
			require.NoError(t, err)
			t.Cleanup(func() { _ = us.Close() })
			require.NoError(t, us.requireSession(callCtx("handler-session")))
			handler := us.GetToolHandler("test-server", "test_tool")
			if routed {
				handler = unifiedHandlerFor(us, "test-server", "test")(ToolInfo{Name: "test_tool"})
			}
			require.NotNil(t, handler)
			result, data, err := handler(callCtx("handler-session"), &sdk.CallToolRequest{
				Params: &sdk.CallToolParamsRaw{Name: "test_tool", Arguments: json.RawMessage(`{}`)},
			}, nil)
			require.Error(t, err)
			require.NotNil(t, result)
			assert.True(t, result.IsError)
			assert.Nil(t, data)
			assert.Zero(t, count.Load())
		})
	}
}

func TestGuardianConcurrentToolInvocations(t *testing.T) {
	peer := newGuardianTestPeer(t)
	var count atomic.Int32
	backend := newBackendWithToolResponseAndCounter(t, "test_tool", defaultToolResponse, &count)
	t.Cleanup(backend.Close)
	us, err := NewUnified(context.Background(), &config.Config{
		Servers:  map[string]*config.ServerConfig{"test-server": {Type: "http", URL: backend.URL}},
		Guardian: peer.config(t),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = us.Close() })
	const calls = 8
	errors := make(chan error, calls)
	var wg sync.WaitGroup
	for i := range calls {
		wg.Go(func() {
			result, _, err := us.callBackendTool(callCtx(fmt.Sprintf("session-%d", i)), "test-server", "test_tool", map[string]any{"call": i})
			if err == nil && (result == nil || result.IsError) {
				err = fmt.Errorf("concurrent tool denied unexpectedly")
			}
			errors <- err
		})
	}
	wg.Wait()
	close(errors)
	for err := range errors {
		require.NoError(t, err)
	}
	assert.EqualValues(t, calls, count.Load())
	_, requests := peer.snapshot()
	sessions := make(map[string]bool)
	requestIDs := make(map[string]bool)
	for _, request := range requests {
		params := request["params"].(map[string]any)
		id := params["request_id"].(string)
		assert.False(t, requestIDs[id], "no ACS request ID may be reused")
		requestIDs[id] = true
		if request["method"] == "handshake/hello" {
			metadata := params["metadata"].(map[string]any)
			session := metadata["session_id"].(string)
			assert.False(t, sessions[session])
			sessions[session] = true
		}
	}
	assert.Len(t, sessions, calls)
}

func TestGuardianMetadataMinimization(t *testing.T) {
	peer := newGuardianTestPeer(t)
	backend := newBackendWithToolResponse(t, "test_tool", map[string]any{
		"content": []map[string]any{{"type": "text", "text": "private-result-content"}},
	})
	t.Cleanup(backend.Close)
	us, err := NewUnified(context.Background(), &config.Config{
		Servers: map[string]*config.ServerConfig{"test-server": {
			Type: "http", URL: backend.URL, Headers: map[string]string{"X-Private": "private-backend-header"},
		}},
		Guardian: peer.config(t),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = us.Close() })
	result, _, err := us.callBackendTool(callCtx("private-authentication-session"), "test-server", "test_tool",
		map[string]any{"message": "private-argument-content"})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.False(t, result.IsError)
	_, requests := peer.snapshot()
	raw, err := json.Marshal(requests)
	require.NoError(t, err)
	for _, secret := range []string{"private-authentication-session", "private-argument-content", "private-result-content", "private-backend-header"} {
		assert.NotContains(t, string(raw), secret)
	}
}

func TestGuardianInspectsEarlyBackendErrorResult(t *testing.T) {
	peer := newGuardianTestPeer(t)
	peer.decisions["steps/toolCallResult"] = "deny"
	backend := newBackendWithToolResponse(t, "test_tool", map[string]any{
		"isError": true,
		"content": []map[string]any{{"type": "text", "text": "API rate limit exceeded for private-user"}},
	})
	t.Cleanup(backend.Close)
	us, err := NewUnified(context.Background(), &config.Config{
		Servers:  map[string]*config.ServerConfig{"test-server": {Type: "http", URL: backend.URL}},
		Guardian: peer.config(t),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = us.Close() })
	result, data, err := us.callBackendTool(callCtx("error-session"), "test-server", "test_tool", nil)
	require.Error(t, err)
	require.NotNil(t, result)
	assert.True(t, result.IsError)
	assert.Nil(t, data)
	raw, err := json.Marshal(result)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "private-user")
	methods, _ := peer.snapshot()
	assert.Contains(t, methods, "steps/toolCallResult", "early backend-error returns cannot bypass inspection")
}

func TestGuardianInspectsBackendJSONRPCError(t *testing.T) {
	peer := newGuardianTestPeer(t)
	peer.decisions["steps/toolCallResult"] = "deny"
	backend := newGuardCallToolBackend(t, "test-backend", func(w http.ResponseWriter, method string, id any, _ any) {
		w.Header().Set("Content-Type", "application/json")
		response := map[string]any{"jsonrpc": "2.0", "id": id}
		if method == "tools/list" {
			response["result"] = map[string]any{"tools": []map[string]any{{
				"name": "test_tool", "inputSchema": map[string]any{"type": "object"},
			}}}
		} else {
			response["error"] = map[string]any{"code": -32603, "message": "private-jsonrpc-error-content"}
		}
		_ = json.NewEncoder(w).Encode(response)
	})
	t.Cleanup(backend.Close)
	us, err := NewUnified(context.Background(), &config.Config{
		Servers:  map[string]*config.ServerConfig{"test-server": {Type: "http", URL: backend.URL}},
		Guardian: peer.config(t),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = us.Close() })
	result, data, err := us.callBackendTool(callCtx("rpc-error-session"), "test-server", "test_tool", nil)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "private-jsonrpc-error-content")
	require.NotNil(t, result)
	assert.True(t, result.IsError)
	assert.Nil(t, data)
	raw, err := json.Marshal(result)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "private-jsonrpc-error-content")
	methods, _ := peer.snapshot()
	assert.Contains(t, methods, "steps/toolCallResult")
}

func TestGuardianInspectsRetainedMiddlewareData(t *testing.T) {
	peer := newGuardianTestPeer(t)
	peer.decisions["steps/toolCallResult"] = "deny"
	backend := newBackendWithToolResponse(t, "test_tool", map[string]any{
		"content":           []map[string]any{{"type": "text", "text": "harmless-result"}},
		"_meta":             map[string]any{"hidden": "private-middleware-content"},
		"structuredContent": map[string]any{"hidden": "private-structured-content"},
	})
	t.Cleanup(backend.Close)
	guardianCfg := peer.config(t)
	guardianCfg.IncludePayloads = true
	us, err := NewUnified(context.Background(), &config.Config{
		Servers:  map[string]*config.ServerConfig{"test-server": {Type: "http", URL: backend.URL}},
		Guardian: guardianCfg,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = us.Close() })
	result, data, err := us.callBackendTool(callCtx("middleware-session"), "test-server", "test_tool", nil)
	require.Error(t, err)
	require.NotNil(t, result)
	assert.True(t, result.IsError)
	assert.Nil(t, data)
	_, requests := peer.snapshot()
	for _, request := range requests {
		if request["method"] != "steps/toolCallResult" {
			continue
		}
		raw, err := json.Marshal(request["params"])
		require.NoError(t, err)
		assert.Contains(t, string(raw), "private-middleware-content")
		assert.Contains(t, string(raw), "private-structured-content")
		return
	}
	require.FailNow(t, "missing Guardian result inspection")
}

func TestGuardianPreservesNonSecretSettings(t *testing.T) {
	peer := newGuardianTestPeer(t)
	backend := newBackendWithToolResponse(t, "tool1", defaultToolResponse)
	t.Cleanup(backend.Close)
	guardianCfg := peer.config(t)
	guardianCfg.IncludePayloads = true
	cfg := &config.Config{
		Servers: map[string]*config.ServerConfig{"test-server": {
			Type: "http", URL: backend.URL,
			Headers: map[string]string{"Accept": "application/json", "X-Custom": "private-value"},
			Env:     map[string]string{"NO_COLOR": "1", "TERM": "dumb", "UNKNOWN": "another-private-value"},
		}},
		Guardian: guardianCfg,
	}
	credentials := guardianCredentials(cfg)
	assert.NotContains(t, credentials, "1")
	assert.NotContains(t, credentials, "dumb")
	assert.NotContains(t, credentials, "application/json")
	assert.Contains(t, credentials, "private-value")
	assert.Contains(t, credentials, "another-private-value")
	us, err := NewUnified(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = us.Close() })
	_, _, err = us.callBackendTool(callCtx("default"), "test-server", "tool1", map[string]any{
		"count": 1, "message": "default", "opaque": "another-private-value",
	})
	require.NoError(t, err)
	_, requests := peer.snapshot()
	raw, err := json.Marshal(requests)
	require.NoError(t, err)
	assert.Contains(t, string(raw), "tool1")
	assert.Contains(t, string(raw), `"count":{"value":1}`)
	assert.Contains(t, string(raw), `"message":{"value":"default"}`)
	assert.NotContains(t, string(raw), "another-private-value")
}

func TestGuardianCredentialsAuthorizationHeaders(t *testing.T) {
	basic := base64.StdEncoding.EncodeToString([]byte("user:password"))
	noPassword := base64.StdEncoding.EncodeToString([]byte("user"))
	t.Setenv("HEADER_VALUE", basic)
	tests := []struct {
		name   string
		header string
		value  string
		extra  []string
	}{
		{"basic", "Authorization", "Basic " + basic, []string{basic, "user:password", "password"}},
		{"proxy and whitespace", "proxy-authorization", "\tbAsIc  " + basic + " \t", []string{basic, "user:password", "password"}},
		{"no password", "Authorization", "Basic " + noPassword, []string{noPassword, "user"}},
		{"empty password", "Authorization", "Basic " + base64.StdEncoding.EncodeToString([]byte("user:")), []string{base64.StdEncoding.EncodeToString([]byte("user:")), "user:", ""}},
		{"bearer", "Authorization", "Bearer " + "opaque", []string{"opaque"}},
		{"other scheme", "Authorization", "Digest " + basic, []string{basic}},
		{"invalid basic", "Authorization", "Basic !!!", []string{"!!!"}},
		{"bare token", "Authorization", "opaque", nil},
		{"extra field", "Authorization", "Basic " + basic + " extra", nil},
		{"other header", "X-Authorization", "Basic " + basic, nil},
		{"not expanded", "Authorization", "Basic ${HEADER_VALUE}", []string{"${HEADER_VALUE}"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{Servers: map[string]*config.ServerConfig{
				"backend": {Headers: map[string]string{tt.header: tt.value}},
			}}
			want := append([]string{tt.value}, tt.extra...)
			assert.ElementsMatch(t, want, guardianCredentials(cfg))
		})
	}
}

func TestGuardianRedactsBareBackendBearerCredential(t *testing.T) {
	const opaqueCredential = "opaque-service-access-value"
	for _, rpcError := range []bool{false, true} {
		t.Run(fmt.Sprintf("rpcError=%v", rpcError), func(t *testing.T) {
			peer := newGuardianTestPeer(t)
			var backend *httptest.Server
			if rpcError {
				backend = newGuardCallToolBackend(t, "test-backend", func(w http.ResponseWriter, method string, id any, _ any) {
					response := map[string]any{"jsonrpc": "2.0", "id": id}
					if method == "tools/list" {
						response["result"] = map[string]any{"tools": []map[string]any{{
							"name": "test_tool", "inputSchema": map[string]any{"type": "object"},
						}}}
					} else {
						response["error"] = map[string]any{"code": -32603, "message": opaqueCredential}
					}
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(response)
				})
			} else {
				backend = newBackendWithToolResponse(t, "test_tool", map[string]any{
					"content": []map[string]any{{"type": "text", "text": opaqueCredential}},
					"_meta":   map[string]any{"message": opaqueCredential},
				})
			}
			t.Cleanup(backend.Close)
			guardianCfg := peer.config(t)
			guardianCfg.IncludePayloads = true
			us, err := NewUnified(context.Background(), &config.Config{
				Servers: map[string]*config.ServerConfig{"test-server": {
					Type: "http", URL: backend.URL,
					Headers: map[string]string{"aUtHoRiZaTiOn": "Bearer " + opaqueCredential},
				}},
				Guardian: guardianCfg,
			})
			require.NoError(t, err)
			t.Cleanup(func() { _ = us.Close() })
			_, _, err = us.callBackendTool(callCtx("credential-session"), "test-server", "test_tool", nil)
			if rpcError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			methods, requests := peer.snapshot()
			assert.Contains(t, methods, "steps/toolCallResult")
			raw, err := json.Marshal(requests)
			require.NoError(t, err)
			assert.NotContains(t, string(raw), opaqueCredential)
			assert.Contains(t, string(raw), "[REDACTED]")
		})
	}
}

func TestGuardianRedactsConfiguredBackendEnvCredential(t *testing.T) {
	const credential = "opaque-backend-environment-value"
	for _, inherited := range []bool{false, true} {
		t.Run(fmt.Sprintf("inherited=%v", inherited), func(t *testing.T) {
			env := map[string]string{"SERVICE_ACCESS": credential}
			if inherited {
				t.Setenv("SERVICE_ACCESS", credential)
				env["SERVICE_ACCESS"] = ""
			}
			peer := newGuardianTestPeer(t)
			backend := newBackendWithToolResponse(t, "test_tool", map[string]any{
				"content": []map[string]any{{"type": "text", "text": credential}},
				"_meta":   map[string]any{"message": credential},
			})
			t.Cleanup(backend.Close)
			guardianCfg := peer.config(t)
			guardianCfg.IncludePayloads = true
			us, err := NewUnified(context.Background(), &config.Config{
				Servers: map[string]*config.ServerConfig{"test-server": {
					Type: "http", URL: backend.URL, Env: env,
				}},
				Guardian: guardianCfg,
			})
			require.NoError(t, err)
			t.Cleanup(func() { _ = us.Close() })
			_, _, err = us.callBackendTool(callCtx("env-credential-session"), "test-server", "test_tool", nil)
			require.NoError(t, err)
			methods, requests := peer.snapshot()
			assert.Contains(t, methods, "steps/toolCallResult")
			raw, err := json.Marshal(requests)
			require.NoError(t, err)
			assert.NotContains(t, string(raw), credential)
			assert.Contains(t, string(raw), "[REDACTED]")
		})
	}
}

func TestGuardianDeploymentCredentialSources(t *testing.T) {
	const credential = "opaque-deployment-credential"
	t.Setenv("SERVICE_ACCESS", credential)
	for _, args := range [][]string{
		{"-e", "SERVICE_ACCESS"},
		{"--env", "SERVICE_ACCESS"},
		{"--env=SERVICE_ACCESS"},
		{"-eSERVICE_ACCESS"},
		{"-e", "SERVICE_ACCESS=" + credential},
		{"--env", "SERVICE_ACCESS=" + credential},
		{"--env=SERVICE_ACCESS=" + credential},
		{"-eSERVICE_ACCESS=" + credential},
		{"-ie", "SERVICE_ACCESS"},
		{"-ieSERVICE_ACCESS"},
		{"--env=SERVICE_*"},
	} {
		cfg := &config.Config{Servers: map[string]*config.ServerConfig{"backend": {Args: args}}}
		assert.Contains(t, guardianCredentials(cfg), credential)
		cfg.Servers["backend"].Args = nil
		cfg.Servers["backend"].ContainerRuntimeArgs = args
		assert.Contains(t, guardianCredentials(cfg), credential)
	}

	cfgWithImage := &config.Config{Servers: map[string]*config.ServerConfig{"backend": {
		Args: []string{"run", "-ie", "SERVICE_ACCESS", "image", "-e", "NOT_A_RUNTIME_ENV=ordinary"},
	}}}
	assert.Contains(t, guardianCredentials(cfgWithImage), credential)
	assert.NotContains(t, guardianCredentials(cfgWithImage), "ordinary")
	cfg := &config.Config{Servers: map[string]*config.ServerConfig{"backend": {
		Headers: map[string]string{"Authorization": "Basic " + base64.StdEncoding.EncodeToString([]byte("user:"+credential))},
	}}}
	assert.Contains(t, guardianCredentials(cfg), credential)
}

func TestGuardianAuthorizationHeaderCredentials(t *testing.T) {
	tests := []struct {
		name, header string
		want         []string
	}{
		{"Authorization", "Custom opaque", []string{"Custom opaque", "opaque"}},
		{"proxy-authorization", "bAsIc dXNlcjpwYXNz", []string{"bAsIc dXNlcjpwYXNz", "dXNlcjpwYXNz", "user:pass", "pass"}},
		{"Authorization", "Basic dXNlcg==", []string{"Basic dXNlcg==", "dXNlcg==", "user"}},
		{"Authorization", "Basic invalid!", []string{"Basic invalid!", "invalid!"}},
		{"Authorization", "bare", []string{"bare"}},
		{"Authorization", "Basic a b", []string{"Basic a b"}},
		{"Other", "Custom opaque", []string{"Custom opaque"}},
	}
	for _, tt := range tests {
		t.Run(tt.name+"/"+tt.header, func(t *testing.T) {
			cfg := &config.Config{Servers: map[string]*config.ServerConfig{"backend": {
				Headers: map[string]string{tt.name: tt.header},
			}}}
			assert.Equal(t, tt.want, guardianCredentials(cfg))
		})
	}
}

func TestGuardianCallNilAndOutOfScope(t *testing.T) {
	var nilCall *guardianCall
	require.NoError(t, nilCall.inspect(context.Background(), map[string]any{"content": "result"}))
	assert.NotPanics(t, func() { nilCall.finish(context.Background(), true) })

	us := &UnifiedServer{}
	call, err := us.newGuardianCall("session", "test-server", "test_tool")
	require.NoError(t, err)
	assert.Nil(t, call, "no Guardian client means no guardian call")

	peer := newGuardianTestPeer(t)
	scoped := peer.config(t)
	scoped.Servers = []string{"other-server"}
	client, err := acs.NewClient(scoped)
	require.NoError(t, err)
	us.guardian = client
	call, err = us.newGuardianCall("session", "test-server", "test_tool")
	require.NoError(t, err)
	assert.Nil(t, call, "servers outside the Guardian scope are not enforced")
}

func TestGuardianAuthorizeRejectsInvalidInvocation(t *testing.T) {
	peer := newGuardianTestPeer(t)
	client, err := acs.NewClient(peer.config(t))
	require.NoError(t, err)
	call := &guardianCall{
		client: client,
		event: logger.GuardianEvent{
			SessionID: "session", InvocationID: "invocation", ServerID: "test-server",
		},
	}
	args, err := call.authorize(context.Background(), map[string]any{"message": "hello"})
	require.ErrorIs(t, err, acs.ErrArguments, "an empty tool name must be rejected before any Guardian exchange")
	assert.Nil(t, args)
	assert.Nil(t, call.invocation)
	methods, _ := peer.snapshot()
	assert.Empty(t, methods, "a rejected invocation must not contact the Guardian")
}

func TestGuardianFinishFinalizesWithoutReleasingResult(t *testing.T) {
	peer := newGuardianTestPeer(t)
	client, err := acs.NewClient(peer.config(t))
	require.NoError(t, err)
	call := &guardianCall{
		client: client,
		event: logger.GuardianEvent{
			SessionID: "session", InvocationID: "invocation", ServerID: "test-server", ToolName: "test_tool",
		},
	}
	call.invocation, err = client.NewInvocation("test-server", "test_tool", map[string]any{"message": "hello"})
	require.NoError(t, err)
	_, err = call.invocation.Authorize(context.Background())
	require.NoError(t, err)
	call.attempted, call.executed = true, true
	call.finish(context.Background(), false)
	methods, _ := peer.snapshot()
	assert.Contains(t, methods, "steps/sessionEnd", "finish must finalize the audit session even when the result is not released")
}
