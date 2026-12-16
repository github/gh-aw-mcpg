package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/github/gh-aw-mcpg/internal/config"
	"github.com/github/gh-aw-mcpg/internal/logger"
	"github.com/github/gh-aw-mcpg/internal/mcp"
	"github.com/github/gh-aw-mcpg/internal/sanitize"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// makeJSONRPCErrorResponse returns a JSON-encoded JSON-RPC error response body.
func makeJSONRPCErrorResponse(id interface{}, code int, msg string) []byte {
	b, _ := json.Marshal(map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      id,
		"error": map[string]interface{}{
			"code":    code,
			"message": msg,
		},
	})
	return b
}

// makeJSONRPCSuccessResponse returns a JSON-encoded JSON-RPC success response body.
func makeJSONRPCSuccessResponse(id interface{}, result interface{}) []byte {
	b, _ := json.Marshal(map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  result,
	})
	return b
}

// makeJSONRPCRequest returns a JSON-encoded JSON-RPC request body.
func makeJSONRPCRequest(method string, id interface{}) []byte {
	b, _ := json.Marshal(map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
	})
	return b
}

// handlerCapture is a helper to track what an inner handler received.
type handlerCapture struct {
	called bool
	body   []byte
}

// makeInnerHandler creates an http.Handler that records the request body and returns the given response.
func makeInnerHandler(capture *handlerCapture, statusCode int, responseBody []byte) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capture.called = true
		if r.Body != nil {
			capture.body, _ = io.ReadAll(r.Body)
		}
		w.WriteHeader(statusCode)
		if len(responseBody) > 0 {
			w.Write(responseBody) // response write errors are irrelevant in test helpers
		}
	})
}

// TestWithSDKLogging_PassesResponseThrough verifies that the outer handler forwards
// the inner handler's response status code and body unchanged.
func TestWithSDKLogging_PassesResponseThrough(t *testing.T) {
	tests := []struct {
		name           string
		method         string
		requestBody    []byte
		responseStatus int
		responseBody   []byte
	}{
		{
			name:           "GET request with success response",
			method:         "GET",
			requestBody:    nil,
			responseStatus: http.StatusOK,
			responseBody:   makeJSONRPCSuccessResponse(1, map[string]interface{}{"ok": true}),
		},
		{
			name:           "POST request with JSON-RPC success response",
			method:         "POST",
			requestBody:    makeJSONRPCRequest("tools/list", 1),
			responseStatus: http.StatusOK,
			responseBody:   makeJSONRPCSuccessResponse(1, map[string]interface{}{"tools": []interface{}{}}),
		},
		{
			name:           "POST request with JSON-RPC error response",
			method:         "POST",
			requestBody:    makeJSONRPCRequest("tools/call", 2),
			responseStatus: http.StatusOK,
			responseBody:   makeJSONRPCErrorResponse(2, -32601, "method not found"),
		},
		{
			name:           "POST request with non-JSON response",
			method:         "POST",
			requestBody:    makeJSONRPCRequest("initialize", 3),
			responseStatus: http.StatusAccepted,
			responseBody:   []byte("event: message\ndata: {}\n\n"),
		},
		{
			name:           "POST request with empty response body",
			method:         "POST",
			requestBody:    makeJSONRPCRequest("notifications/initialized", nil),
			responseStatus: http.StatusAccepted,
			responseBody:   nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert := assert.New(t)
			require := require.New(t)

			capture := &handlerCapture{}
			inner := makeInnerHandler(capture, tt.responseStatus, tt.responseBody)
			wrapped := WithSDKLogging(inner, "test-mode", nil)

			var reqBody io.Reader
			if tt.requestBody != nil {
				reqBody = bytes.NewBuffer(tt.requestBody)
			}
			req := httptest.NewRequest(tt.method, "/mcp", reqBody)
			w := httptest.NewRecorder()

			wrapped.ServeHTTP(w, req)

			require.True(capture.called, "inner handler must be called")
			assert.Equal(tt.responseStatus, w.Code, "response status code should pass through")
			if tt.responseBody != nil {
				assert.Equal(tt.responseBody, w.Body.Bytes(), "response body should pass through unchanged")
			} else {
				assert.Empty(w.Body.Bytes(), "response body should be empty")
			}
		})
	}
}

// TestWithSDKLogging_PreservesRequestBodyForInnerHandler verifies that after the
// outer handler reads the body for logging, it restores it so the inner handler
// can also read the complete body.
func TestWithSDKLogging_PreservesRequestBodyForInnerHandler(t *testing.T) {
	requestBody := makeJSONRPCRequest("tools/call", 42)

	capture := &handlerCapture{}
	inner := makeInnerHandler(capture, http.StatusOK, makeJSONRPCSuccessResponse(42, "ok"))
	wrapped := WithSDKLogging(inner, "routed", nil)

	req := httptest.NewRequest("POST", "/mcp", bytes.NewBuffer(requestBody))
	w := httptest.NewRecorder()

	wrapped.ServeHTTP(w, req)

	require.True(t, capture.called, "inner handler must be called")
	assert.Equal(t, requestBody, capture.body, "inner handler should receive the full original request body")
}

// TestWithSDKLogging_GetRequestBodyNotRead verifies that for GET requests the body
// is not read/consumed by the logging wrapper.
func TestWithSDKLogging_GetRequestBodyNotRead(t *testing.T) {
	someBody := []byte(`{"not": "jsonrpc"}`)

	capture := &handlerCapture{}
	inner := makeInnerHandler(capture, http.StatusOK, makeJSONRPCSuccessResponse(1, nil))
	wrapped := WithSDKLogging(inner, "unified", nil)

	req := httptest.NewRequest("GET", "/mcp", bytes.NewBuffer(someBody))
	w := httptest.NewRecorder()

	wrapped.ServeHTTP(w, req)

	require.True(t, capture.called)
	// For GET requests the body should be passed through unmodified (readable by inner handler)
	assert.Equal(t, someBody, capture.body, "GET request body should not be consumed by logging wrapper")
}

// TestWithSDKLogging_InvalidJSONRequestBody verifies that an invalid JSON request body
// does not panic and still calls the inner handler.
func TestWithSDKLogging_InvalidJSONRequestBody(t *testing.T) {
	capture := &handlerCapture{}
	inner := makeInnerHandler(capture, http.StatusOK, makeJSONRPCSuccessResponse(1, nil))
	wrapped := WithSDKLogging(inner, "test", nil)

	req := httptest.NewRequest("POST", "/mcp", strings.NewReader("not-valid-json"))
	w := httptest.NewRecorder()

	assert.NotPanics(t, func() {
		wrapped.ServeHTTP(w, req)
	})
	assert.True(t, capture.called, "inner handler must still be called with invalid JSON body")
}

// TestWithSDKLogging_ToolNotFoundError verifies that a JSON-RPC error with code -32602
// on a tools/call request does not panic and the response still passes through.
func TestWithSDKLogging_ToolNotFoundError_InvalidParams(t *testing.T) {
	responseBody := makeJSONRPCErrorResponse(1, -32602, "unknown tool: some___tool")
	requestBody := makeJSONRPCRequest("tools/call", 1)

	capture := &handlerCapture{}
	inner := makeInnerHandler(capture, http.StatusOK, responseBody)
	wrapped := WithSDKLogging(inner, "routed", nil)

	req := httptest.NewRequest("POST", "/mcp", bytes.NewBuffer(requestBody))
	w := httptest.NewRecorder()

	assert.NotPanics(t, func() {
		wrapped.ServeHTTP(w, req)
	})
	assert.True(t, capture.called)
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, responseBody, w.Body.Bytes())
}

// TestWithSDKLogging_ToolNotFoundError_MethodNotFound verifies that a JSON-RPC error
// with code -32601 on a tools/call request does not panic.
func TestWithSDKLogging_ToolNotFoundError_MethodNotFound(t *testing.T) {
	responseBody := makeJSONRPCErrorResponse(2, -32601, "method not found")
	requestBody := makeJSONRPCRequest("tools/call", 2)

	capture := &handlerCapture{}
	inner := makeInnerHandler(capture, http.StatusOK, responseBody)
	wrapped := WithSDKLogging(inner, "unified", nil)

	req := httptest.NewRequest("POST", "/mcp", bytes.NewBuffer(requestBody))
	w := httptest.NewRecorder()

	assert.NotPanics(t, func() {
		wrapped.ServeHTTP(w, req)
	})
	assert.True(t, capture.called)
}

// TestWithSDKLogging_ProtocolStateError_SessionInitialization verifies that a JSON-RPC
// error message containing "session initialization" is handled without panic.
func TestWithSDKLogging_ProtocolStateError_SessionInitialization(t *testing.T) {
	responseBody := makeJSONRPCErrorResponse(3, -32600, "request is invalid during session initialization")
	requestBody := makeJSONRPCRequest("tools/list", 3)

	capture := &handlerCapture{}
	inner := makeInnerHandler(capture, http.StatusOK, responseBody)
	wrapped := WithSDKLogging(inner, "routed", nil)

	req := httptest.NewRequest("POST", "/mcp", bytes.NewBuffer(requestBody))
	req.Header.Set("Authorization", "test-api-key-abc123")
	req.Header.Set("Mcp-Session-Id", "mcp-sess-xyz")
	w := httptest.NewRecorder()

	assert.NotPanics(t, func() {
		wrapped.ServeHTTP(w, req)
	})
	assert.True(t, capture.called)
}

// TestWithSDKLogging_ProtocolStateError_InvalidDuring verifies that a JSON-RPC error
// message containing "invalid during" is handled without panic.
func TestWithSDKLogging_ProtocolStateError_InvalidDuring(t *testing.T) {
	responseBody := makeJSONRPCErrorResponse(4, -32600, "request is invalid during normal operation")
	requestBody := makeJSONRPCRequest("initialize", 4)

	capture := &handlerCapture{}
	inner := makeInnerHandler(capture, http.StatusOK, responseBody)
	wrapped := WithSDKLogging(inner, "unified", nil)

	req := httptest.NewRequest("POST", "/mcp", bytes.NewBuffer(requestBody))
	w := httptest.NewRecorder()

	assert.NotPanics(t, func() {
		wrapped.ServeHTTP(w, req)
	})
	assert.True(t, capture.called)
}

// TestWithSDKLogging_GeneralJSONRPCError verifies that a JSON-RPC error with a code
// unrelated to tool-not-found does not panic and response passes through.
func TestWithSDKLogging_GeneralJSONRPCError(t *testing.T) {
	responseBody := makeJSONRPCErrorResponse(5, -32700, "parse error")
	requestBody := makeJSONRPCRequest("initialize", 5)

	capture := &handlerCapture{}
	inner := makeInnerHandler(capture, http.StatusBadRequest, responseBody)
	wrapped := WithSDKLogging(inner, "test", nil)

	req := httptest.NewRequest("POST", "/mcp", bytes.NewBuffer(requestBody))
	w := httptest.NewRecorder()

	assert.NotPanics(t, func() {
		wrapped.ServeHTTP(w, req)
	})
	assert.True(t, capture.called)
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

// TestWithSDKLogging_NonJSONResponse verifies that a non-JSON response (e.g., SSE stream)
// is handled without panic and passes through.
func TestWithSDKLogging_NonJSONResponse(t *testing.T) {
	sseBody := []byte("event: message\ndata: {\"jsonrpc\":\"2.0\"}\n\n")
	requestBody := makeJSONRPCRequest("tools/list", 6)

	capture := &handlerCapture{}
	inner := makeInnerHandler(capture, http.StatusOK, sseBody)
	wrapped := WithSDKLogging(inner, "routed", nil)

	req := httptest.NewRequest("POST", "/mcp", bytes.NewBuffer(requestBody))
	w := httptest.NewRecorder()

	assert.NotPanics(t, func() {
		wrapped.ServeHTTP(w, req)
	})
	assert.True(t, capture.called)
	assert.Equal(t, sseBody, w.Body.Bytes())
}

// TestWithSDKLogging_LargeNonJSONResponse verifies that a large non-JSON response
// (>500 bytes) is handled without panic (it gets truncated in logging but passes through fully).
func TestWithSDKLogging_LargeNonJSONResponse(t *testing.T) {
	// Build a non-JSON response larger than 500 bytes
	largeBody := []byte("event: message\ndata: " + strings.Repeat("x", 600) + "\n\n")
	requestBody := makeJSONRPCRequest("tools/list", 7)

	capture := &handlerCapture{}
	inner := makeInnerHandler(capture, http.StatusOK, largeBody)
	wrapped := WithSDKLogging(inner, "unified", nil)

	req := httptest.NewRequest("POST", "/mcp", bytes.NewBuffer(requestBody))
	w := httptest.NewRecorder()

	assert.NotPanics(t, func() {
		wrapped.ServeHTTP(w, req)
	})
	assert.True(t, capture.called)
	// Full body still passes through even though logging truncates it
	assert.Equal(t, largeBody, w.Body.Bytes())
}

// TestWithSDKLogging_EmptyResponseBody verifies that an empty response body is handled
// without panic.
func TestWithSDKLogging_EmptyResponseBody(t *testing.T) {
	capture := &handlerCapture{}
	inner := makeInnerHandler(capture, http.StatusAccepted, nil)
	wrapped := WithSDKLogging(inner, "test", nil)

	req := httptest.NewRequest("POST", "/mcp", bytes.NewBuffer(makeJSONRPCRequest("notifications/initialized", nil)))
	w := httptest.NewRecorder()

	assert.NotPanics(t, func() {
		wrapped.ServeHTTP(w, req)
	})
	assert.True(t, capture.called)
	assert.Equal(t, http.StatusAccepted, w.Code)
	assert.Empty(t, w.Body.Bytes())
}

// TestWithSDKLogging_AuthorizationAndMcpSessionHeaders verifies that requests with
// Authorization and Mcp-Session-Id headers are handled without panic.
func TestWithSDKLogging_AuthorizationAndMcpSessionHeaders(t *testing.T) {
	responseBody := makeJSONRPCSuccessResponse(1, map[string]interface{}{"result": "ok"})

	capture := &handlerCapture{}
	inner := makeInnerHandler(capture, http.StatusOK, responseBody)
	wrapped := WithSDKLogging(inner, "routed", nil)

	req := httptest.NewRequest("POST", "/mcp", bytes.NewBuffer(makeJSONRPCRequest("initialize", 1)))
	req.Header.Set("Authorization", "my-secret-api-key")
	req.Header.Set("Mcp-Session-Id", "session-abc-123")
	w := httptest.NewRecorder()

	assert.NotPanics(t, func() {
		wrapped.ServeHTTP(w, req)
	})
	assert.True(t, capture.called)
	assert.Equal(t, http.StatusOK, w.Code)
}

// TestWithSDKLogging_ModeString verifies that the mode string is accepted and does not
// affect request/response pass-through behavior.
func TestWithSDKLogging_ModeString(t *testing.T) {
	modes := []string{"routed", "unified", "test", "", "custom-mode"}

	for _, mode := range modes {
		t.Run("mode="+mode, func(t *testing.T) {
			responseBody := makeJSONRPCSuccessResponse(1, nil)
			capture := &handlerCapture{}
			inner := makeInnerHandler(capture, http.StatusOK, responseBody)
			wrapped := WithSDKLogging(inner, mode, nil)

			req := httptest.NewRequest("GET", "/mcp", nil)
			w := httptest.NewRecorder()

			assert.NotPanics(t, func() {
				wrapped.ServeHTTP(w, req)
			})
			assert.True(t, capture.called)
			assert.Equal(t, http.StatusOK, w.Code)
		})
	}
}

// TestWithSDKLogging_ToolNotFoundError_NonToolsCallMethod verifies that a -32602 error
// on a non-tools/call method is treated as a general error (not tool-not-found).
func TestWithSDKLogging_ToolNotFoundError_NonToolsCallMethod(t *testing.T) {
	// Code -32602 but for a different method (not tools/call)
	responseBody := makeJSONRPCErrorResponse(8, -32602, "invalid params")
	requestBody := makeJSONRPCRequest("initialize", 8)

	capture := &handlerCapture{}
	inner := makeInnerHandler(capture, http.StatusOK, responseBody)
	wrapped := WithSDKLogging(inner, "test", nil)

	req := httptest.NewRequest("POST", "/mcp", bytes.NewBuffer(requestBody))
	w := httptest.NewRecorder()

	assert.NotPanics(t, func() {
		wrapped.ServeHTTP(w, req)
	})
	assert.True(t, capture.called)
}

// TestWithSDKLogging_PostRequestWithNilBody verifies that a POST request with nil body
// does not panic and still calls the inner handler.
func TestWithSDKLogging_PostRequestWithNilBody(t *testing.T) {
	capture := &handlerCapture{}
	inner := makeInnerHandler(capture, http.StatusOK, makeJSONRPCSuccessResponse(1, nil))
	wrapped := WithSDKLogging(inner, "test", nil)

	req := httptest.NewRequest("POST", "/mcp", nil)
	w := httptest.NewRecorder()

	assert.NotPanics(t, func() {
		wrapped.ServeHTTP(w, req)
	})
	assert.True(t, capture.called)
}

// TestWithSDKLogging_ReturnsHTTPHandler verifies that WithSDKLogging returns a valid
// http.Handler (not nil).
func TestWithSDKLogging_ReturnsHTTPHandler(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	wrapped := WithSDKLogging(inner, "test", nil)
	require.NotNil(t, wrapped, "WithSDKLogging must return a non-nil http.Handler")
}

// TestWithSDKLogging_JSONRPCSuccessWithResultNil verifies JSON-RPC success when result
// is null/nil.
func TestWithSDKLogging_JSONRPCSuccessWithResultNil(t *testing.T) {
	responseBody := makeJSONRPCSuccessResponse(9, nil)
	requestBody := makeJSONRPCRequest("notifications/cancelled", 9)

	capture := &handlerCapture{}
	inner := makeInnerHandler(capture, http.StatusOK, responseBody)
	wrapped := WithSDKLogging(inner, "test", nil)

	req := httptest.NewRequest("POST", "/mcp", bytes.NewBuffer(requestBody))
	w := httptest.NewRecorder()

	assert.NotPanics(t, func() {
		wrapped.ServeHTTP(w, req)
	})
	assert.True(t, capture.called)
	assert.Equal(t, responseBody, w.Body.Bytes())
}

// ─── enclave-scoped redaction paths ───────────────────────────────────────────
//
// WithSDKLogging must redact request/response payloads for enclave-scoped
// traffic (sanitize.ShouldRedactPayload(true)). The inner handler in production
// marks the request context as enclave-scoped via *r = *r.WithContext(...) when
// it establishes the session (see session.go:239); these tests replicate that
// mutation directly so the redaction branches in sdk_logging.go (error message
// digest via sanitize.RedactMessageForLog with redact=true, and non-JSON raw
// response) are exercised without needing a full session lifecycle.

// captureSDKLog enables the server:sdk-frontend debug logger for the duration
// of fn and returns everything it wrote to stderr. The package-level logSDK is
// swapped for a freshly constructed (enabled) logger and restored afterwards.
// Because it mutates process-wide state (os.Stderr, logSDK), callers must not
// use t.Parallel (t.Setenv enforces this).
func captureSDKLog(t *testing.T, fn func()) string {
	t.Helper()
	t.Setenv(logger.EnvDebug, "server:sdk-frontend")
	t.Setenv(logger.EnvDebugColors, "0")

	origLogger := logSDK
	logSDK = logger.New("server:sdk-frontend")
	t.Cleanup(func() { logSDK = origLogger })
	require.True(t, logSDK.Enabled(), "sdk-frontend logger must be enabled for capture")

	r, w, err := os.Pipe()
	require.NoError(t, err)
	origStderr := os.Stderr
	os.Stderr = w

	done := make(chan string)
	go func() {
		var buf bytes.Buffer
		_, _ = io.Copy(&buf, r)
		done <- buf.String()
	}()

	func() {
		defer func() {
			os.Stderr = origStderr
			_ = w.Close()
		}()
		fn()
	}()
	out := <-done
	_ = r.Close()
	return out
}

// makeEnclaveMarkingHandler returns an http.Handler that mutates the incoming
// *http.Request in place to carry the enclave-session context marker (mirroring
// how the real session-injection callback mutates *r), then writes the given
// response. This lets tests trigger WithSDKLogging's post-response redaction
// check (`sanitize.ShouldRedactPayload(mcp.IsEnclaveSession(r.Context()))`)
// without depending on session-establishment machinery.
func makeEnclaveMarkingHandler(capture *handlerCapture, statusCode int, responseBody []byte) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capture.called = true
		if r.Body != nil {
			capture.body, _ = io.ReadAll(r.Body)
		}
		*r = *r.WithContext(mcp.WithEnclaveSession(r.Context()))
		w.WriteHeader(statusCode)
		if len(responseBody) > 0 {
			w.Write(responseBody) // response write errors are irrelevant in test helpers
		}
	})
}

// TestWithSDKLogging_EnclaveSession_ErrorResponseRedacted verifies that a
// JSON-RPC error response for an enclave-scoped session is logged with a
// redacted error message (sdk_logging.go, sanitize.RedactMessageForLog with
// redact=true) instead of the raw error text, and that the response body
// itself still passes through to the client unmodified.
func TestWithSDKLogging_EnclaveSession_ErrorResponseRedacted(t *testing.T) {
	rawErrorMsg := "private repo contents: super-secret-token-xyz"
	responseBody := makeJSONRPCErrorResponse(1, -32000, rawErrorMsg)
	requestBody := makeJSONRPCRequest("tools/call", 1)

	capture := &handlerCapture{}
	inner := makeEnclaveMarkingHandler(capture, http.StatusOK, responseBody)
	wrapped := WithSDKLogging(inner, "test", nil)

	req := httptest.NewRequest("POST", "/mcp", bytes.NewBuffer(requestBody))
	w := httptest.NewRecorder()

	logOutput := captureSDKLog(t, func() {
		wrapped.ServeHTTP(w, req)
	})
	require.True(t, capture.called)
	// The raw response body must still reach the client unchanged — redaction
	// applies only to what gets logged, not to what is returned.
	assert.Equal(t, responseBody, w.Body.Bytes())

	// The logged JSON-RPC error must carry the keyed digest, never the raw text.
	assert.Contains(t, logOutput, "JSON-RPC Error: code=-32000")
	assert.Contains(t, logOutput, sanitize.KeyedDigest(rawErrorMsg))
	assert.NotContains(t, logOutput, rawErrorMsg)
	assert.NotContains(t, logOutput, "super-secret-token-xyz")
}

// TestWithSDKLogging_EnclaveSession_NonJSONResponseRedacted verifies that a
// non-JSON (e.g., SSE-style) response body for an enclave-scoped session is
// logged via sanitize.RedactedPayloadText rather than the sanitized raw text
// (sdk_logging.go:140-142), while still passing the raw body through to the
// client unchanged.
func TestWithSDKLogging_EnclaveSession_NonJSONResponseRedacted(t *testing.T) {
	sseBody := []byte("event: message\ndata: {\"jsonrpc\":\"2.0\"}\n\n")
	requestBody := makeJSONRPCRequest("tools/list", 2)

	capture := &handlerCapture{}
	inner := makeEnclaveMarkingHandler(capture, http.StatusOK, sseBody)
	wrapped := WithSDKLogging(inner, "routed", nil)

	req := httptest.NewRequest("POST", "/mcp", bytes.NewBuffer(requestBody))
	w := httptest.NewRecorder()

	logOutput := captureSDKLog(t, func() {
		wrapped.ServeHTTP(w, req)
	})
	require.True(t, capture.called)
	// Raw body must pass through to the client unchanged even though the log
	// line for it is redacted.
	assert.Equal(t, sseBody, w.Body.Bytes())

	assert.Contains(t, logOutput, "Raw response: "+sanitize.RedactedPayloadText(sseBody))
	assert.NotContains(t, logOutput, "Raw response (sanitized")
	assert.NotContains(t, logOutput, "event: message")
}

// TestWithSDKLogging_EnclaveSession_ToolNotFoundError_StillRedacted verifies
// that the "tool not found" error-classification branch (errorCode -32602 with
// method="tools/call") still computes and would log a redacted error message
// for enclave-scoped sessions, and that the response passes through unmodified.
func TestWithSDKLogging_EnclaveSession_ToolNotFoundError_StillRedacted(t *testing.T) {
	rawErrorMsg := "tool 'private-org-tool' not found: contains private-repo/secret-name"
	responseBody := makeJSONRPCErrorResponse(3, -32602, rawErrorMsg)
	requestBody := makeJSONRPCRequest("tools/call", 3)

	capture := &handlerCapture{}
	inner := makeEnclaveMarkingHandler(capture, http.StatusOK, responseBody)
	wrapped := WithSDKLogging(inner, "test", nil)

	req := httptest.NewRequest("POST", "/mcp", bytes.NewBuffer(requestBody))
	w := httptest.NewRecorder()

	logOutput := captureSDKLog(t, func() {
		wrapped.ServeHTTP(w, req)
	})
	require.True(t, capture.called)
	assert.Equal(t, responseBody, w.Body.Bytes())

	assert.Contains(t, logOutput, "TOOL NOT FOUND ERROR")
	assert.Contains(t, logOutput, sanitize.KeyedDigest(rawErrorMsg))
	assert.NotContains(t, logOutput, rawErrorMsg)
	assert.NotContains(t, logOutput, "private-repo/secret-name")
}

func TestSDKLoggingUsesAuthenticatedIdentityBeforeSessionSetup(t *testing.T) {
	us := newMinimalUnifiedServerForGuardTest(&config.Config{
		Gateway: &config.GatewayConfig{
			AgentPolicies: map[string]*config.AgentPolicy{"enclave-agent": {Enclave: true}},
		},
	})
	body := []byte("{invalid private payload")
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(body))
	req.Header.Set("Authorization", "enclave-agent")
	req.Header.Set("X-Agent-ID", "public-agent")
	handler := wrapWithMiddleware(http.NotFoundHandler(), "test", us, []string{"enclave-agent"}, "")

	output := captureSDKLog(t, func() {
		handler.ServeHTTP(httptest.NewRecorder(), req)
	})
	assert.Contains(t, output, "Raw body: "+sanitize.RedactedPayloadText(body))
	assert.NotContains(t, output, "private payload")
}

// TestWithSDKLogging_EnclaveAgentSession_InvalidRequestBodyRedacted verifies
// that when the request's session ID resolves to an enclave-scoped agent
// policy (via us.isEnclaveSession), a malformed JSON-RPC request body is
// logged through the redacted-request path (sdk_logging.go:51-54:
// sanitize.RedactErrorForLog / sanitize.RedactedPayloadText) rather than the
// sanitized-raw-body branch, and the inner handler still receives the full,
// unredacted original body.
func TestWithSDKLogging_EnclaveAgentSession_InvalidRequestBodyRedacted(t *testing.T) {
	cfg := &config.Config{
		Gateway: &config.GatewayConfig{
			AgentPolicies: map[string]*config.AgentPolicy{
				"enclave-agent": {Enclave: true},
			},
		},
	}
	us := newMinimalUnifiedServerForGuardTest(cfg)

	invalidBody := []byte("{not valid json, contains private-repo/secret-token")
	capture := &handlerCapture{}
	inner := makeInnerHandler(capture, http.StatusOK, makeJSONRPCSuccessResponse(1, "ok"))
	wrapped := WithSDKLogging(inner, "test", us)

	req := httptest.NewRequest("POST", "/mcp", bytes.NewBuffer(invalidBody))
	req.Header.Set("X-Agent-ID", "enclave-agent")
	w := httptest.NewRecorder()

	logOutput := captureSDKLog(t, func() {
		wrapped.ServeHTTP(w, req)
	})
	require.True(t, capture.called)
	// The inner handler must still receive the complete, unredacted original body.
	assert.Equal(t, invalidBody, capture.body)

	assert.Contains(t, logOutput, "Failed to parse JSON-RPC request: error ")
	assert.NotContains(t, logOutput, "invalid character")
	assert.Contains(t, logOutput, "Raw body: "+sanitize.RedactedPayloadText(invalidBody))
	assert.NotContains(t, logOutput, "Raw body (sanitized)")
	assert.NotContains(t, logOutput, "private-repo/secret-token")
}
