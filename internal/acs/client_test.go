package acs

import (
	"bytes"
	"context"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/github/gh-aw-mcpg/internal/config"
	"github.com/github/gh-aw-mcpg/internal/proxy"
	"github.com/gowebpki/jcs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var testSecret = []byte("0123456789abcdef0123456789abcdef")

type recordedRequest struct {
	JSONRPC string         `json:"jsonrpc"`
	Method  string         `json:"method"`
	ID      string         `json:"id"`
	Params  recordedParams `json:"params"`
}

type recordedParams struct {
	Version   string         `json:"acs_version"`
	RequestID string         `json:"request_id"`
	Timestamp string         `json:"timestamp"`
	Nonce     string         `json:"nonce"`
	Metadata  map[string]any `json:"metadata"`
	Payload   map[string]any `json:"payload"`
	Signature signature      `json:"signature"`
}

type mockGuardian struct {
	server   *httptest.Server
	mu       sync.Mutex
	requests []recordedRequest
	mutate   func(recordedRequest, map[string]any, []byte) []byte
}

func newMockGuardian(t *testing.T, mutate func(recordedRequest, map[string]any, []byte) []byte) *mockGuardian {
	t.Helper()
	mock := &mockGuardian{mutate: mutate}
	mock.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if !assert.NoError(t, err) {
			http.Error(w, "read", http.StatusBadRequest)
			return
		}
		var request recordedRequest
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if !assert.NoError(t, decoder.Decode(&request)) {
			http.Error(w, "decode", http.StatusBadRequest)
			return
		}
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		assert.Equal(t, "2.0", request.JSONRPC)
		assert.Equal(t, ProtocolVersion, request.Params.Version)
		assert.Equal(t, request.ID, request.Params.RequestID)
		assert.Regexp(t, `^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`, request.ID)
		assert.Equal(t, agentID, request.Params.Metadata["agent_id"])
		_, err = time.Parse(time.RFC3339Nano, request.Params.Timestamp)
		assert.NoError(t, err)
		nonce, err := base64.StdEncoding.Strict().DecodeString(request.Params.Nonce)
		assert.NoError(t, err)
		assert.Len(t, nonce, 32)
		key, err := hkdf.Key(sha256.New, testSecret, nil, request.Params.Metadata["session_id"].(string), 32)
		if !assert.NoError(t, err) {
			return
		}
		assert.Equal(t, "HMAC-SHA256", request.Params.Signature.Algorithm)
		assert.Equal(t, "test-key", request.Params.Signature.KeyID)
		assert.True(t, independentlyVerify(raw, "params", key), "request must cover the whole envelope")
		mock.mu.Lock()
		mock.requests = append(mock.requests, request)
		mock.mu.Unlock()
		result := map[string]any{
			"type": "final", "acs_version": ProtocolVersion,
			"request_id": request.ID, "decision": "allow",
			"chain_hash":        strings.Repeat("a", 64),
			"policy_references": []any{map[string]any{"policy_id": "allow-rule"}},
		}
		if request.Method == helloMethod {
			result = map[string]any{
				"negotiated_version": ProtocolVersion, "selected_transport": "http",
				"methods_evaluated":              []string{startMethod, requestMethod, resultMethod, endMethod},
				"signature_algorithms_supported": []string{"HMAC-SHA256"},
				"timeout_config":                 map[string]any{"default_ms": 10000},
				"profiles_accepted":              []string{}, "policy_requires_provenance": false,
				"on_decision_failure": "proceed",
				"future_extension":    map[string]any{"opaque": true},
			}
		}
		response := map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": result}
		var output []byte
		if mock.mutate == nil {
			output = independentlySign(response, "result", key)
		} else {
			output = mock.mutate(request, response, key)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(output)
	}))
	t.Cleanup(mock.server.Close)
	return mock
}

func (m *mockGuardian) snapshot() []recordedRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.requests)
}

func testConfig(t *testing.T, endpoint string) *config.GuardianConfig {
	t.Helper()
	t.Setenv("ACS_CLIENT_TEST_SECRET", base64.StdEncoding.EncodeToString(testSecret))
	return &config.GuardianConfig{
		Endpoint: endpoint, SecretEnv: "ACS_CLIENT_TEST_SECRET", KeyID: "test-key",
	}
}

func testClient(t *testing.T, endpoint string) *Client {
	t.Helper()
	client, err := NewClient(testConfig(t, endpoint))
	require.NoError(t, err)
	return client
}

// Deliberately independent of production signingInput, signEnvelope and
// verifyEnvelope: this models the pinned reference Guardian's full-envelope MAC.
func independentlySign(envelope map[string]any, container string, key []byte) []byte {
	body := envelope[container].(map[string]any)
	delete(body, "signature")
	raw, err := json.Marshal(envelope)
	if err != nil {
		panic(err)
	}
	canonical, err := jcs.Transform(raw)
	if err != nil {
		panic(err)
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(canonical)
	body["signature"] = map[string]any{
		"algorithm": "HMAC-SHA256", "key_id": "test-key",
		"value": base64.StdEncoding.EncodeToString(mac.Sum(nil)),
	}
	raw, err = json.Marshal(envelope)
	if err != nil {
		panic(err)
	}
	return raw
}

func independentlyVerify(raw []byte, container string, key []byte) bool {
	var envelope map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&envelope) != nil {
		return false
	}
	body := envelope[container].(map[string]any)
	sig := body["signature"].(map[string]any)
	value, err := base64.StdEncoding.Strict().DecodeString(sig["value"].(string))
	if err != nil {
		return false
	}
	delete(body, "signature")
	raw, err = json.Marshal(envelope)
	if err != nil {
		return false
	}
	canonical, err := jcs.Transform(raw)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(canonical)
	return hmac.Equal(value, mac.Sum(nil))
}

func TestSignedLifecycleAndWire(t *testing.T) {
	mock := newMockGuardian(t, nil)
	client := testClient(t, mock.server.URL)
	args := json.RawMessage(` { "text": "private-content", "number": 1.0 } `)
	invocation, err := client.NewInvocation("backend", "lookup", args)
	require.NoError(t, err)
	assert.Regexp(t, `^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`, invocation.SessionID())
	assert.NotEqual(t, invocation.ID(), invocation.SessionID())
	frozen := invocation.Arguments().(json.RawMessage)
	assert.Equal(t, args, frozen)
	frozen[2] = 'X'
	args[2] = 'X'
	decision, err := invocation.Authorize(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "allow", decision.Disposition)
	assert.Equal(t, []string{"allow-rule"}, decision.PolicyIDs)
	assert.Equal(t, strings.Repeat("a", 64), decision.ChainHash)
	decision, err = invocation.Inspect(context.Background(), map[string]any{"content": "private-result", "isError": true})
	require.NoError(t, err)
	assert.Equal(t, "allow", decision.Disposition)
	require.NoError(t, invocation.Close(context.Background()))
	require.NoError(t, invocation.Close(context.Background()))
	requests := mock.snapshot()
	require.Len(t, requests, 5)
	assert.Equal(t, []string{helloMethod, startMethod, requestMethod, resultMethod, endMethod},
		[]string{requests[0].Method, requests[1].Method, requests[2].Method, requests[3].Method, requests[4].Method})
	hello := requests[0].Params.Payload
	assert.Equal(t, []any{ProtocolVersion}, hello["acs_versions_supported"])
	assert.Equal(t, "none", hello["provenance_producer"])
	assert.Empty(t, hello["profiles_supported"])
	assert.Empty(t, hello["wrapped_protocols"])
	assert.Equal(t, []any{"http"}, hello["transports_supported"])
	assert.Equal(t, []any{"allow", "deny"}, hello["supported_dispositions"])
	assert.Equal(t, json.Number("1048576"), hello["max_payload_size_bytes"])
	assert.False(t, hello["modify_capable"].(bool))
	assert.False(t, hello["approver_capable"].(bool))
	assert.Equal(t, "deny", hello["on_decision_failure"])
	assert.Equal(t, "HMAC-SHA256", hello["authentication_mechanism"])
	assert.Equal(t, "strict", requests[1].Params.Payload["policy_mode"])
	assert.Equal(t, map[string]any{"gateway": agentID}, requests[1].Params.Payload["platform_context"])
	assert.Empty(t, requests[2].Params.Payload["arguments"])
	assert.Equal(t, invocation.ID(), requests[2].ID)
	assert.Equal(t, operation, requests[2].Params.Payload["operation"])
	assert.Equal(t, map[string]any{"name": "lookup", "provider": "backend"}, requests[2].Params.Payload["tool"])
	commitment := requests[2].Params.Payload["mcp_gateway"].(map[string]any)
	assert.False(t, commitment["payloads_included"].(bool))
	assert.Regexp(t, `^[0-9a-f]{64}$`, commitment["operation_digest"])
	assert.NotContains(t, string(mustJSON(t, requests[2])), "private-content")
	assert.Equal(t, invocation.ID(), requests[3].Params.Payload["request_id_ref"])
	assert.Equal(t, "failure", requests[3].Params.Payload["exit_status"])
	assert.Equal(t, commitment["operation_digest"], requests[3].Params.Payload["mcp_gateway"].(map[string]any)["operation_digest"])
	assert.NotContains(t, string(mustJSON(t, requests[3])), "private-result")
	assert.Equal(t, strings.Repeat("a", 64), requests[4].Params.Payload["final_chain_hash"])
	for _, request := range requests[2:] {
		assert.Equal(t, map[string]any{"chain_hash": strings.Repeat("a", 64)}, request.Params.Metadata["session_state"])
	}
	ids, nonces := map[string]bool{}, map[string]bool{}
	for _, request := range requests {
		assert.False(t, ids[request.ID])
		assert.False(t, nonces[request.Params.Nonce])
		ids[request.ID], nonces[request.Params.Nonce] = true, true
		assert.Equal(t, invocation.SessionID(), request.Params.Metadata["session_id"])
	}
}

func mustJSON(t testing.TB, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	require.NoError(t, err)
	return raw
}

func TestDecisionsFailClosed(t *testing.T) {
	for _, disposition := range []string{"allow", "deny", "ask", "defer", "modify"} {
		for _, phase := range []string{startMethod, requestMethod, resultMethod} {
			t.Run(disposition+"/"+phase, func(t *testing.T) {
				mock := newMockGuardian(t, func(request recordedRequest, response map[string]any, key []byte) []byte {
					if request.Method == phase {
						result := response["result"].(map[string]any)
						result["decision"], result["reasoning"] = disposition, "not exposed"
					}
					return independentlySign(response, "result", key)
				})
				client := testClient(t, mock.server.URL)
				invocation, err := client.NewInvocation("backend", "tool", nil)
				require.NoError(t, err)
				decision, err := invocation.Authorize(context.Background())
				if phase == resultMethod {
					require.NoError(t, err)
					decision, err = invocation.Inspect(context.Background(), map[string]any{})
				}
				assert.Equal(t, disposition, decision.Disposition)
				switch disposition {
				case "allow":
					require.NoError(t, err)
				case "deny":
					require.ErrorIs(t, err, ErrDenied)
				default:
					require.ErrorIs(t, err, ErrUnsupported)
				}
				if disposition != "allow" {
					_, err = invocation.Authorize(context.Background())
					require.ErrorIs(t, err, ErrState)
					_, err = invocation.Inspect(context.Background(), map[string]any{})
					require.ErrorIs(t, err, ErrState)
				}
				assert.NoError(t, invocation.Close(context.Background()))
			})
		}
	}
}

func TestHelloValidation(t *testing.T) {
	tests := []struct {
		name   string
		change func(map[string]any)
		err    error
	}{
		{"version", func(r map[string]any) { r["negotiated_version"] = "0.1.1" }, ErrUnsupported},
		{"transport", func(r map[string]any) { r["selected_transport"] = "https" }, ErrUnsupported},
		{"algorithm", func(r map[string]any) { r["signature_algorithms_supported"] = []string{"RSA-PSS-SHA256"} }, ErrUnsupported},
		{"unevaluated", func(r map[string]any) { r["methods_evaluated"] = []string{requestMethod} }, ErrUnsupported},
		{"provenance", func(r map[string]any) { r["policy_requires_provenance"] = true }, ErrUnsupported},
		{"profile", func(r map[string]any) { r["profiles_accepted"] = []string{"acs-core"} }, ErrUnsupported},
		{"null profile", func(r map[string]any) { r["profiles_accepted"] = nil }, ErrProtocol},
		{"null provenance", func(r map[string]any) { r["policy_requires_provenance"] = nil }, ErrProtocol},
		{"null methods", func(r map[string]any) { r["methods_evaluated"] = nil }, ErrProtocol},
		{"null method item", func(r map[string]any) { r["methods_evaluated"] = []any{nil} }, ErrProtocol},
		{"missing timeout", func(r map[string]any) { delete(r, "timeout_config") }, ErrProtocol},
		{"null timeout", func(r map[string]any) { r["timeout_config"] = nil }, ErrProtocol},
		{"zero timeout", func(r map[string]any) { r["timeout_config"] = map[string]any{"default_ms": 0} }, ErrProtocol},
		{"fraction timeout", func(r map[string]any) { r["timeout_config"] = map[string]any{"default_ms": 1.5} }, ErrProtocol},
		{"huge timeout", func(r map[string]any) { r["timeout_config"] = map[string]any{"default_ms": 1e100} }, ErrProtocol},
		{"overflow timeout", func(r map[string]any) { r["timeout_config"] = map[string]any{"default_ms": maxTimeoutMS + 1} }, ErrProtocol},
		{"per method", func(r map[string]any) {
			r["timeout_config"] = map[string]any{"default_ms": 1, "per_method_ms": map[string]any{requestMethod: 0}}
		}, ErrProtocol},
		{"null per method", func(r map[string]any) { r["timeout_config"] = map[string]any{"default_ms": 1, "per_method_ms": nil} }, ErrProtocol},
		{"missing version", func(r map[string]any) { delete(r, "negotiated_version") }, ErrProtocol},
		{"final envelope hello", func(r map[string]any) { r["type"], r["decision"] = "final", "allow" }, ErrProtocol},
		{"invalid posture", func(r map[string]any) { r["on_decision_failure"] = "allow" }, ErrProtocol},
		{"null skew", func(r map[string]any) { r["skew_window_ms"] = nil }, ErrProtocol},
		{"negative skew", func(r map[string]any) { r["skew_window_ms"] = -1 }, ErrProtocol},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mock := newMockGuardian(t, func(_ recordedRequest, response map[string]any, key []byte) []byte {
				tt.change(response["result"].(map[string]any))
				return independentlySign(response, "result", key)
			})
			invocation, err := testClient(t, mock.server.URL).NewInvocation("backend", "tool", map[string]any{})
			require.NoError(t, err)
			_, err = invocation.Authorize(context.Background())
			require.ErrorIs(t, err, tt.err)
			require.NoError(t, invocation.Close(context.Background()))
			assert.Len(t, mock.snapshot(), 1)
		})
	}
}

func TestMalformedAndTamperedResponses(t *testing.T) {
	tests := []struct {
		name   string
		change func(map[string]any)
		raw    func([]byte) []byte
		err    error
	}{
		{name: "rpc id", change: func(r map[string]any) { r["id"] = "another-request" }, err: ErrProtocol},
		{name: "null id", change: func(r map[string]any) { r["id"] = nil }, err: ErrProtocol},
		{name: "numeric id", change: func(r map[string]any) { r["id"] = 1 }, err: ErrProtocol},
		{name: "rpc version", change: func(r map[string]any) { r["jsonrpc"] = "1.0" }, err: ErrProtocol},
		{name: "result and error", change: func(r map[string]any) { r["error"] = map[string]any{"code": -1, "message": "private"} }, err: ErrProtocol},
		{name: "request id", change: func(r map[string]any) { r["result"].(map[string]any)["request_id"] = "other" }, err: ErrProtocol},
		{name: "null request id", change: func(r map[string]any) { r["result"].(map[string]any)["request_id"] = nil }, err: ErrProtocol},
		{name: "missing version", change: func(r map[string]any) { delete(r["result"].(map[string]any), "acs_version") }, err: ErrProtocol},
		{name: "wrong version", change: func(r map[string]any) { r["result"].(map[string]any)["acs_version"] = "0.2.0" }, err: ErrProtocol},
		{name: "progress", change: func(r map[string]any) { r["result"].(map[string]any)["type"] = "progress" }, err: ErrProtocol},
		{name: "missing decision", change: func(r map[string]any) { delete(r["result"].(map[string]any), "decision") }, err: ErrProtocol},
		{name: "null decision", change: func(r map[string]any) { r["result"].(map[string]any)["decision"] = nil }, err: ErrProtocol},
		{name: "unknown decision", change: func(r map[string]any) { r["result"].(map[string]any)["decision"] = "ALLOW" }, err: ErrProtocol},
		{name: "deny missing reasoning", change: func(r map[string]any) { r["result"].(map[string]any)["decision"] = "deny" }, err: ErrProtocol},
		{name: "deny null reasoning", change: func(r map[string]any) {
			r["result"].(map[string]any)["decision"], r["result"].(map[string]any)["reasoning"] = "deny", nil
		}, err: ErrProtocol},
		{name: "invalid chain", change: func(r map[string]any) { r["result"].(map[string]any)["chain_hash"] = strings.Repeat("A", 64) }, err: ErrProtocol},
		{name: "null chain", change: func(r map[string]any) { r["result"].(map[string]any)["chain_hash"] = nil }, err: ErrProtocol},
		{name: "null policy id", change: func(r map[string]any) {
			r["result"].(map[string]any)["policy_references"] = []any{map[string]any{"policy_id": nil}}
		}, err: ErrProtocol},
		{name: "null policy reference", change: func(r map[string]any) { r["result"].(map[string]any)["policy_references"] = []any{nil} }, err: ErrProtocol},
		{name: "null policy references", change: func(r map[string]any) { r["result"].(map[string]any)["policy_references"] = nil }, err: ErrProtocol},
		{name: "trailing JSON", raw: func(b []byte) []byte { return append(b, []byte(` {}`)...) }, err: ErrProtocol},
		{name: "duplicate top", raw: func(b []byte) []byte {
			return bytes.Replace(b, []byte(`"jsonrpc":"2.0"`), []byte(`"jsonrpc":"2.0","jsonrpc":"2.0"`), 1)
		}, err: ErrProtocol},
		{name: "duplicate nested", raw: func(b []byte) []byte {
			return bytes.Replace(b, []byte(`"decision":"allow"`), []byte(`"decision":"allow","decision":"allow"`), 1)
		}, err: ErrProtocol},
		{name: "escaped duplicate", raw: func(b []byte) []byte {
			return bytes.Replace(b, []byte(`"decision":"allow"`), []byte(`"decision":"allow","\u0064ecision":"allow"`), 1)
		}, err: ErrProtocol},
		{name: "invalid unicode", raw: func(b []byte) []byte { return bytes.Replace(b, []byte(`"allow-rule"`), []byte(`"\ud800"`), 1) }, err: ErrProtocol},
		{name: "invalid utf8", raw: func(b []byte) []byte { return bytes.Replace(b, []byte(`"allow-rule"`), []byte{'"', 0xff, '"'}, 1) }, err: ErrProtocol},
		{name: "tampered decision", raw: func(b []byte) []byte {
			return bytes.Replace(b, []byte(`"decision":"allow"`), []byte(`"decision":"deny"`), 1)
		}, err: ErrSignature},
		{name: "algorithm", raw: func(b []byte) []byte { return bytes.Replace(b, []byte("HMAC-SHA256"), []byte("RSA-PSS-SHA256"), 1) }, err: ErrSignature},
		{name: "key id", raw: func(b []byte) []byte { return bytes.Replace(b, []byte("test-key"), []byte("unknown-key"), 1) }, err: ErrSignature},
		{name: "oversize", raw: func(b []byte) []byte { return append(b, bytes.Repeat([]byte(" "), maxEnvelopeBytes)...) }, err: ErrSize},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mock := newMockGuardian(t, func(request recordedRequest, response map[string]any, key []byte) []byte {
				if request.Method != requestMethod {
					return independentlySign(response, "result", key)
				}
				if tt.change != nil {
					tt.change(response)
				}
				raw := independentlySign(response, "result", key)
				if tt.raw != nil {
					raw = tt.raw(raw)
				}
				return raw
			})
			invocation, err := testClient(t, mock.server.URL).NewInvocation("backend", "tool", map[string]any{})
			require.NoError(t, err)
			_, err = invocation.Authorize(context.Background())
			require.ErrorIs(t, err, tt.err)
			assert.NoError(t, invocation.Close(context.Background()))
		})
	}
}

func TestUnsignedResponsesIncludingHello(t *testing.T) {
	for _, phase := range []string{helloMethod, startMethod, requestMethod, resultMethod, endMethod} {
		for _, malformed := range []string{"missing", "null", "bad base64", "short MAC", "null value", "null key", "noncanonical base64"} {
			t.Run(phase+"/"+malformed, func(t *testing.T) {
				mock := newMockGuardian(t, func(request recordedRequest, response map[string]any, key []byte) []byte {
					raw := independentlySign(response, "result", key)
					if request.Method != phase {
						return raw
					}
					body := response["result"].(map[string]any)
					switch malformed {
					case "missing":
						delete(body, "signature")
					case "null":
						body["signature"] = nil
					case "bad base64":
						body["signature"].(map[string]any)["value"] = "???"
					case "short MAC":
						body["signature"].(map[string]any)["value"] = base64.StdEncoding.EncodeToString([]byte("short"))
					case "null value":
						body["signature"].(map[string]any)["value"] = nil
					case "null key":
						body["signature"].(map[string]any)["key_id"] = nil
					case "noncanonical base64":
						sig := body["signature"].(map[string]any)
						sig["value"] = sig["value"].(string) + "\n"
					}
					return mustJSON(t, response)
				})
				invocation, err := testClient(t, mock.server.URL).NewInvocation("backend", "tool", map[string]any{})
				require.NoError(t, err)
				_, err = invocation.Authorize(context.Background())
				if phase == resultMethod || phase == endMethod {
					require.NoError(t, err)
					_, err = invocation.Inspect(context.Background(), map[string]any{})
				}
				if phase == endMethod {
					require.NoError(t, err)
					err = invocation.Close(context.Background())
				}
				assert.ErrorIs(t, err, ErrSignature)
			})
		}
	}
}

func TestJSONRPCErrorsNeverExposeDetails(t *testing.T) {
	for _, signed := range []bool{false, true} {
		t.Run(map[bool]string{false: "unsigned", true: "signed"}[signed], func(t *testing.T) {
			mock := newMockGuardian(t, func(_ recordedRequest, response map[string]any, key []byte) []byte {
				delete(response, "result")
				response["error"] = map[string]any{
					"code": -32603, "message": "secret remote URL and reasoning",
					"data": map[string]any{"secret": "must-not-leak"},
				}
				if signed {
					return independentlySign(response, "error", key)
				}
				return mustJSON(t, response)
			})
			invocation, err := testClient(t, mock.server.URL).NewInvocation("backend", "tool", nil)
			require.NoError(t, err)
			_, err = invocation.Authorize(context.Background())
			if signed {
				require.ErrorIs(t, err, ErrRemote)
			} else {
				require.ErrorIs(t, err, ErrSignature)
			}
			assert.NotContains(t, err.Error(), "secret")
			assert.NotContains(t, err.Error(), "URL")
		})
	}
}

func TestNullOrMissingRequiredResponseObjects(t *testing.T) {
	for _, change := range []string{"null result", "missing result", "null rpc", "missing id"} {
		t.Run(change, func(t *testing.T) {
			mock := newMockGuardian(t, func(_ recordedRequest, response map[string]any, _ []byte) []byte {
				switch change {
				case "null result":
					response["result"] = nil
				case "missing result":
					delete(response, "result")
				case "null rpc":
					response["jsonrpc"] = nil
				case "missing id":
					delete(response, "id")
				}
				return mustJSON(t, response)
			})
			invocation, err := testClient(t, mock.server.URL).NewInvocation("backend", "tool", json.RawMessage(nil))
			require.NoError(t, err)
			_, err = invocation.Authorize(context.Background())
			assert.ErrorIs(t, err, ErrProtocol)
		})
	}
}

func TestSuccessfulDecisionsAreSingleUseAndEndIsAuditOnly(t *testing.T) {
	mock := newMockGuardian(t, func(request recordedRequest, response map[string]any, key []byte) []byte {
		if request.Method == endMethod {
			response["result"].(map[string]any)["decision"] = "deny"
			response["result"].(map[string]any)["reasoning"] = "audit only"
		}
		return independentlySign(response, "result", key)
	})
	client := testClient(t, mock.server.URL)
	invocation, err := client.NewInvocation("backend", "tool", nil)
	require.NoError(t, err)
	decision, err := invocation.Authorize(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "allow", decision.Disposition)
	_, err = invocation.Authorize(context.Background())
	require.ErrorIs(t, err, ErrState)
	decision, err = invocation.Inspect(context.Background(), nil)
	require.NoError(t, err)
	assert.Equal(t, "allow", decision.Disposition)
	_, err = invocation.Inspect(context.Background(), nil)
	require.ErrorIs(t, err, ErrState)
	require.ErrorIs(t, invocation.Close(context.Background()), ErrDenied)
	require.NoError(t, invocation.Close(context.Background()))
	assert.Len(t, mock.snapshot(), 5)
	require.NoError(t, client.Close())
}

func TestScopeDisabledInspectionAndImmutableConfig(t *testing.T) {
	mock := newMockGuardian(t, nil)
	cfg := testConfig(t, mock.server.URL)
	disabled := false
	cfg.InspectResults = &disabled
	cfg.Servers = []string{"backend"}
	client, err := NewClient(cfg)
	require.NoError(t, err)
	cfg.Servers[0] = "changed"
	disabled = true
	cfg.Endpoint = "https://changed.example"
	assert.True(t, client.InScope("backend"))
	assert.False(t, client.InScope("other"))
	assert.False(t, client.InspectResults())
	_, err = client.NewInvocation("other", "tool", nil)
	require.ErrorIs(t, err, ErrOutOfScope)
	invocation, err := client.NewInvocation("backend", "tool", nil)
	require.NoError(t, err)
	_, err = invocation.Authorize(context.Background())
	require.NoError(t, err)
	_, err = invocation.Inspect(context.Background(), nil)
	require.NoError(t, err)
	require.NoError(t, invocation.Close(context.Background()))
	requests := mock.snapshot()
	require.Len(t, requests, 4)
	assert.NotContains(t, requests[0].Params.Payload["methods_implemented"], resultMethod)
	for _, request := range requests {
		assert.NotEqual(t, resultMethod, request.Method)
	}
}

func TestKnownCredentialsAreScrubbedOnlyFromInspectionCopies(t *testing.T) {
	mock := newMockGuardian(t, nil)
	cfg := testConfig(t, mock.server.URL)
	cfg.IncludePayloads = true
	cfg.TokenEnv = "ARBITRARY_DEPLOYMENT_AUTH"
	token := "opaque-credential-with-no-known-prefix"
	gatewayID := "literal-gateway-auth-credential"
	numericSecret := "1234567890"
	t.Setenv(cfg.TokenEnv, token)
	t.Setenv("GITHUB_MCP_SERVER_TOKEN", "github-opaque-value")
	client, err := NewClient(cfg)
	require.NoError(t, err)
	client = client.WithCredentials(gatewayID, numericSecret)
	// Mutating deployment environment after construction cannot rotate silently.
	t.Setenv(cfg.TokenEnv, "rotated")
	secret := base64.StdEncoding.EncodeToString(testSecret)
	args := map[string]any{
		"normal":       "inspect me",
		"unknown_name": token, "embedded": "prefix " + gatewayID + " suffix",
		"encoded": secret, "decoded": string(testSecret),
		"known_env": "github-opaque-value",
		"password":  "unrecognized-password",
		token:       "credential inside property name",
		"nested":    []any{map[string]any{"x": token}},
		"numeric":   json.Number(numericSecret),
	}
	invocation, err := client.NewInvocation("backend", "tool", args)
	require.NoError(t, err)
	args["normal"] = "mutated"
	_, err = invocation.Authorize(context.Background())
	require.NoError(t, err)
	_, err = invocation.Inspect(context.Background(), map[string]any{"content": token, "gateway": gatewayID})
	require.NoError(t, err)
	require.NoError(t, invocation.Close(context.Background()))
	requests := mock.snapshot()
	require.Len(t, requests, 5)
	inspection := string(mustJSON(t, requests[2].Params.Payload))
	assert.Contains(t, inspection, "inspect me")
	assert.NotContains(t, inspection, "mutated")
	for _, credential := range []string{token, gatewayID, secret, string(testSecret), "github-opaque-value", "unrecognized-password", numericSecret} {
		assert.NotContains(t, inspection, credential)
		assert.NotContains(t, string(mustJSON(t, requests[3].Params.Payload)), credential)
	}
	assert.Contains(t, inspection, "[REDACTED]")
	frozen := string(invocation.Arguments().(json.RawMessage))
	assert.Contains(t, frozen, token)
	assert.Contains(t, frozen, gatewayID)
	assert.NotContains(t, frozen, "mutated")
	assert.NotEmpty(t, requests[2].Params.Payload["arguments"])
}

func TestRequestSizeLimitAndMetadataOnlyLargeArguments(t *testing.T) {
	for _, include := range []bool{false, true} {
		t.Run(map[bool]string{false: "metadata only", true: "include payloads"}[include], func(t *testing.T) {
			mock := newMockGuardian(t, nil)
			cfg := testConfig(t, mock.server.URL)
			cfg.IncludePayloads = include
			client, err := NewClient(cfg)
			require.NoError(t, err)
			invocation, err := client.NewInvocation("backend", "tool", map[string]any{"large": strings.Repeat("z", maxEnvelopeBytes)})
			require.NoError(t, err)
			_, err = invocation.Authorize(context.Background())
			if include {
				require.ErrorIs(t, err, ErrSize)
				assert.Len(t, mock.snapshot(), 2, "oversize tool payload never leaves the process")
			} else {
				require.NoError(t, err)
				assert.Len(t, mock.snapshot(), 3)
			}
			assert.NoError(t, invocation.Close(context.Background()))
		})
	}
}

func TestOperationDigestBindsOriginalArgumentsServerAndTool(t *testing.T) {
	client := testClient(t, "http://127.0.0.1:1")
	original, err := client.NewInvocation("server", "tool", json.RawMessage(`{"a":1}`))
	require.NoError(t, err)
	wanted := original.commitment(original.args)["operation_digest"]
	for _, tt := range []struct {
		server, tool, args string
	}{
		{"server", "tool", `{"a":2}`},
		{"other", "tool", `{"a":1}`},
		{"server", "other", `{"a":1}`},
		{"server", "tool", ` { "a":1 } `},
	} {
		invocation, err := client.NewInvocation(tt.server, tt.tool, json.RawMessage(tt.args))
		require.NoError(t, err)
		assert.NotEqual(t, wanted, invocation.commitment(invocation.args)["operation_digest"])
	}
}

func TestInvalidOriginalArgumentsAndState(t *testing.T) {
	client := testClient(t, "http://127.0.0.1:1")
	for _, args := range []any{
		json.RawMessage(`{"x":1,"x":2}`), json.RawMessage(`{} {}`),
		json.RawMessage(`{"x":"\ud800"}`), json.RawMessage(`[]`),
		json.RawMessage(``), make(chan int), map[string]any{"n": json.Number("NaN")},
	} {
		_, err := client.NewInvocation("backend", "tool", args)
		require.ErrorIs(t, err, ErrArguments)
	}
	invocation, err := client.NewInvocation("backend", "tool", nil)
	require.NoError(t, err)
	_, err = invocation.Inspect(context.Background(), nil)
	require.ErrorIs(t, err, ErrState)
	require.NoError(t, invocation.Close(context.Background()))
	_, err = invocation.Authorize(context.Background())
	require.ErrorIs(t, err, ErrState)
	_, err = client.NewInvocation("", "tool", nil)
	assert.ErrorIs(t, err, ErrArguments)
}

func TestConfigurationCredentialsAndEndpointValidation(t *testing.T) {
	for _, endpoint := range []string{
		"https://guardian..example.com/acs", "https://example.com/acs#",
		"http://example.com/acs", "http://localhost/acs",
		"https://bad_host.example/acs", "https://example.com/acs#",
		"******example.com/acs", "https://example.com?token=x",
		"https://example.com/#secret", "file:///acs", "https://example.com:99999",
	} {
		t.Run(endpoint, func(t *testing.T) {
			_, err := NewClient(testConfig(t, endpoint))
			require.ErrorIs(t, err, ErrConfig)
			assert.NotContains(t, err.Error(), endpoint)
		})
	}
	_, err := NewClient(nil)
	require.ErrorIs(t, err, ErrConfig)
	for _, value := range []string{"", "not-base64", base64.StdEncoding.EncodeToString([]byte("short"))} {
		t.Run("secret/"+value, func(t *testing.T) {
			cfg := testConfig(t, "http://127.0.0.1:1")
			t.Setenv(cfg.SecretEnv, value)
			_, err := NewClient(cfg)
			require.ErrorIs(t, err, ErrConfig)
		})
	}
	cfg := testConfig(t, "http://127.0.0.1:1")
	cfg.SecretEnv = "UNSET_ACS_DEPLOYMENT_SECRET"
	t.Setenv(cfg.SecretEnv, "")
	_, err = NewClient(cfg)
	require.ErrorIs(t, err, ErrConfig)
	cfg = testConfig(t, "http://127.0.0.1:1")
	cfg.TokenEnv = "ACS_DEPLOYMENT_BEARER"
	for _, token := range []string{"", "\nheader-injection", " space ", "x=y"} {
		t.Setenv(cfg.TokenEnv, token)
		_, err := NewClient(cfg)
		require.ErrorIs(t, err, ErrConfig)
	}
	assert.False(t, validBearerToken("x\x00"))
	t.Setenv(cfg.TokenEnv, "opaque-auth-token")
	cfg.KeyID = "opaque-auth-token"
	_, err = NewClient(cfg)
	require.ErrorIs(t, err, ErrConfig)
	assert.Equal(t, "other", ErrorCode(errorsForTest{}))
	assert.Empty(t, ErrorCode(nil))
	assert.Equal(t, "signature_invalid", ErrorCode(ErrSignature))
}

type errorsForTest struct{}

func (errorsForTest) Error() string { return "private remote message" }

func TestNetworkAuthenticationRedirectsAndNoProxy(t *testing.T) {
	var redirected atomic.Int32
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redirected.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer destination.Close()
	token := "deployment-bearer-value"
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer "+token, r.Header.Get("Authorization"))
		http.Redirect(w, r, destination.URL, http.StatusTemporaryRedirect)
	}))
	defer source.Close()
	cfg := testConfig(t, source.URL)
	cfg.TokenEnv = "ACS_AUTH_HEADER"
	t.Setenv(cfg.TokenEnv, token)
	t.Setenv("HTTP_PROXY", destination.URL)
	t.Setenv("HTTPS_PROXY", destination.URL)
	client, err := NewClient(cfg)
	require.NoError(t, err)
	assert.Nil(t, client.http.Transport.(*http.Transport).Proxy)
	invocation, err := client.NewInvocation("backend", "tool", nil)
	require.NoError(t, err)
	_, err = invocation.Authorize(context.Background())
	require.ErrorIs(t, err, ErrTransport)
	assert.NotContains(t, err.Error(), source.URL)
	assert.Zero(t, redirected.Load())
}

func TestTimeoutBudgetAndCancellation(t *testing.T) {
	for _, phase := range []string{helloMethod, startMethod, requestMethod, resultMethod, endMethod} {
		t.Run(phase, func(t *testing.T) {
			release := make(chan struct{})
			mock := newMockGuardian(t, func(request recordedRequest, response map[string]any, key []byte) []byte {
				if request.Method == phase {
					<-release
				}
				return independentlySign(response, "result", key)
			})
			t.Cleanup(func() { close(release) })
			cfg := testConfig(t, mock.server.URL)
			cfg.TimeoutMS = 500
			client, err := NewClient(cfg)
			require.NoError(t, err)
			invocation, err := client.NewInvocation("backend", "tool", nil)
			require.NoError(t, err)
			started := time.Now()
			_, err = invocation.Authorize(context.Background())
			if phase == resultMethod || phase == endMethod {
				require.NoError(t, err)
				_, err = invocation.Inspect(context.Background(), nil)
			}
			if phase == endMethod {
				require.NoError(t, err)
				err = invocation.Close(context.Background())
			}
			require.ErrorIs(t, err, ErrTimeout)
			requests := mock.snapshot()
			require.NotEmpty(t, requests)
			assert.Equal(t, phase, requests[len(requests)-1].Method)
			assert.Less(t, time.Since(started), 5*time.Second)
		})
	}
	mock := newMockGuardian(t, nil)
	invocation, err := testClient(t, mock.server.URL).NewInvocation("backend", "tool", nil)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = invocation.Authorize(ctx)
	require.ErrorIs(t, err, ErrTimeout)
	assert.Empty(t, mock.snapshot())
}

func TestNegotiatedTimeoutsCannotIncreaseConfiguredBudget(t *testing.T) {
	for _, perMethod := range []bool{false, true} {
		t.Run(map[bool]string{false: "default", true: "per method"}[perMethod], func(t *testing.T) {
			mock := newMockGuardian(t, func(request recordedRequest, response map[string]any, key []byte) []byte {
				if request.Method == helloMethod {
					timeout := map[string]any{"default_ms": 20}
					if perMethod {
						timeout = map[string]any{"default_ms": 10000, "per_method_ms": map[string]any{requestMethod: 20}}
					}
					response["result"].(map[string]any)["timeout_config"] = timeout
				}
				if request.Method == requestMethod {
					time.Sleep(70 * time.Millisecond)
				}
				return independentlySign(response, "result", key)
			})
			invocation, err := testClient(t, mock.server.URL).NewInvocation("backend", "tool", nil)
			require.NoError(t, err)
			_, err = invocation.Authorize(context.Background())
			assert.ErrorIs(t, err, ErrTimeout)
		})
	}
}

func TestConcurrentInvocationsAndNoDecisionReuse(t *testing.T) {
	mock := newMockGuardian(t, nil)
	client := testClient(t, mock.server.URL)
	var group sync.WaitGroup
	for range 12 {
		group.Go(func() {
			invocation, err := client.NewInvocation("backend", "tool", map[string]any{"x": 1})
			//nolint:testifylint // require must not call FailNow from a worker goroutine.
			if !assert.NoError(t, err) {
				return
			}
			_, err = invocation.Authorize(context.Background())
			//nolint:testifylint // require must not call FailNow from a worker goroutine.
			assert.NoError(t, err)
			_, err = invocation.Inspect(context.Background(), map[string]any{"value": "result"})
			assert.NoError(t, err)
			assert.NoError(t, invocation.Close(context.Background()))
		})
	}
	group.Wait()
	requests := mock.snapshot()
	require.Len(t, requests, 60)
	ids, sessions := map[string]bool{}, map[string]bool{}
	for _, request := range requests {
		assert.False(t, ids[request.ID])
		ids[request.ID] = true
		if request.Method == helloMethod {
			id := request.Params.Metadata["session_id"].(string)
			assert.False(t, sessions[id])
			sessions[id] = true
		}
	}
	assert.Len(t, sessions, 12)
}

func TestReplayAndSessionSubstitution(t *testing.T) {
	var captured []byte
	mock := newMockGuardian(t, func(request recordedRequest, response map[string]any, key []byte) []byte {
		if request.Method == requestMethod {
			if captured != nil {
				return captured
			}
			captured = independentlySign(response, "result", key)
			return captured
		}
		return independentlySign(response, "result", key)
	})
	client := testClient(t, mock.server.URL)
	first, err := client.NewInvocation("backend", "tool", nil)
	require.NoError(t, err)
	_, err = first.Authorize(context.Background())
	require.NoError(t, err)
	_, err = first.Authorize(context.Background())
	require.ErrorIs(t, err, ErrState)
	second, err := client.NewInvocation("backend", "tool", nil)
	require.NoError(t, err)
	_, err = second.Authorize(context.Background())
	require.ErrorIs(t, err, ErrProtocol)
	// Even replacing the captured ids cannot reuse a MAC in another session.
	rebound := bytes.ReplaceAll(captured, []byte(first.ID()), []byte(second.ID()))
	assert.ErrorIs(t, verifyEnvelope(rebound, "result", client.keyID, second.key), ErrSignature)
}

func TestNewClientRejectsNonCACertificate(t *testing.T) {
	certs, err := proxy.GenerateSelfSignedTLS(t.TempDir())
	require.NoError(t, err)
	cfg := testConfig(t, "https://guardian.example")
	cfg.CACertFile = certs.CertPath
	client, err := NewClient(cfg)
	require.ErrorIs(t, err, ErrConfig)
	require.ErrorContains(t, err, "guardian.caCertFile")
	assert.Nil(t, client)
}

func TestHTTPSSystemTrustAndAdditionalCA(t *testing.T) {
	var contacted atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		contacted.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	cfg := testConfig(t, server.URL)
	client, err := NewClient(cfg)
	require.NoError(t, err)
	invocation, err := client.NewInvocation("backend", "tool", nil)
	require.NoError(t, err)
	_, err = invocation.Authorize(context.Background())
	require.ErrorIs(t, err, ErrTransport)
	assert.Zero(t, contacted.Load())
	id, err := newUUID()
	require.NoError(t, err)
	filename := "acs-test-ca-" + id + ".pem"
	require.NoError(t, os.WriteFile(filename, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600))
	defer os.Remove(filename)
	workingDirectory, err := os.Getwd()
	require.NoError(t, err)
	cfg.CACertFile = workingDirectory + "/" + filename
	client, err = NewClient(cfg)
	require.NoError(t, err)
	tlsConfig := client.http.Transport.(*http.Transport).TLSClientConfig
	assert.GreaterOrEqual(t, tlsConfig.MinVersion, uint16(0x0303))
	assert.False(t, tlsConfig.InsecureSkipVerify)
	invocation, err = client.NewInvocation("backend", "tool", nil)
	require.NoError(t, err)
	_, err = invocation.Authorize(context.Background())
	require.ErrorIs(t, err, ErrTransport) // Trusted TLS succeeds; HTTP 503 still fails closed.
	assert.EqualValues(t, 1, contacted.Load())
	ca := server.Certificate()
	leaf := *ca
	leaf.IsCA = false
	der, err := x509.CreateCertificate(rand.Reader, &leaf, ca, ca.PublicKey, server.TLS.Certificates[0].PrivateKey)
	require.NoError(t, err)
	bundle := append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Raw}),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	require.NoError(t, os.WriteFile(filename, bundle, 0600))
	_, err = NewClient(cfg)
	require.ErrorIs(t, err, ErrConfig)
	require.NoError(t, os.WriteFile(filename, []byte("invalid PEM"), 0600))
	_, err = NewClient(cfg)
	assert.ErrorIs(t, err, ErrConfig)
}
