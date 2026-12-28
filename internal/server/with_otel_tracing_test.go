package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/github/gh-aw-mcpg/internal/config"
	"github.com/github/gh-aw-mcpg/internal/tracing"
	"github.com/github/gh-aw-mcpg/internal/util"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// TestWithOTELTracing_PassesRequestToInnerHandler verifies that WithOTELTracing
// delegates to the wrapped inner handler so that the actual request handling
// logic runs correctly.
func TestWithOTELTracing_PassesRequestToInnerHandler(t *testing.T) {
	t.Parallel()

	called := false
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	})

	handler := WithOTELTracing(inner, "test-tag")

	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	assert.True(t, called, "inner handler should have been called by WithOTELTracing")
}

// TestWithOTELTracing_ForwardsResponseStatus verifies that the HTTP status code
// written by the inner handler reaches the client unchanged.
func TestWithOTELTracing_ForwardsResponseStatus(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		wantStatus int
	}{
		{"200 OK", http.StatusOK},
		{"202 Accepted", http.StatusAccepted},
		{"400 Bad Request", http.StatusBadRequest},
		{"401 Unauthorized", http.StatusUnauthorized},
		{"404 Not Found", http.StatusNotFound},
		{"500 Internal Server Error", http.StatusInternalServerError},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.wantStatus)
			})
			handler := WithOTELTracing(inner, "routed")

			req := httptest.NewRequest(http.MethodGet, "/mcp/server", nil)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)

			assert.Equal(t, tt.wantStatus, w.Code)
		})
	}
}

// TestWithOTELTracing_PreservesResponseBody verifies that the response body written
// by the inner handler is forwarded to the client intact.
func TestWithOTELTracing_PreservesResponseBody(t *testing.T) {
	t.Parallel()

	const body = `{"jsonrpc":"2.0","id":1,"result":{"status":"ok"}}`
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(body))
	})

	handler := WithOTELTracing(inner, "unified")

	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	assert.Equal(t, body, w.Body.String(), "response body should be forwarded unchanged") //nolint:testifylint // forwarding requires exact bytes
	assert.Equal(t, "application/json", w.Header().Get("Content-Type"))
}

// TestWithOTELTracing_WorksWithoutSessionID verifies that WithOTELTracing does not
// panic when the inner handler does not inject a session ID into the request context.
// The enrichment closure reads SessionIDFromContext (which returns "default" when
// the session ID is absent) and calls span.SetAttributes on the no-op span returned
// by oteltrace.SpanFromContext — neither call should panic.
func TestWithOTELTracing_WorksWithoutSessionID(t *testing.T) {
	t.Parallel()

	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Intentionally do NOT inject a session ID — context remains empty.
		w.WriteHeader(http.StatusOK)
	})

	handler := WithOTELTracing(inner, "unified")

	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	w := httptest.NewRecorder()

	require.NotPanics(t, func() {
		handler.ServeHTTP(w, req)
	}, "WithOTELTracing should not panic when session ID is absent from context")

	assert.Equal(t, http.StatusOK, w.Code)
}

// TestWithOTELTracing_WorksWithSessionInContext verifies that WithOTELTracing does
// not panic when the inner handler injects a session ID via in-place pointer mutation
// of the request struct — the same technique used by setupSessionCallback so that
// r.Context() reflects the updated context after ServeHTTP returns.
func TestWithOTELTracing_WorksWithSessionInContext(t *testing.T) {
	t.Parallel()

	const testSessionID = "test-session-abc123"

	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Replicate what setupSessionCallback does: mutate *r so the enrichment
		// closure can read the session ID from r.Context() after ServeHTTP.
		*r = *injectSessionContext(r, testSessionID, "test-backend", false)
		w.WriteHeader(http.StatusOK)
	})

	handler := WithOTELTracing(inner, "routed")

	req := httptest.NewRequest(http.MethodPost, "/mcp/test-backend", nil)
	w := httptest.NewRecorder()

	require.NotPanics(t, func() {
		handler.ServeHTTP(w, req)
	}, "WithOTELTracing should not panic when session ID is present in context")

	assert.Equal(t, http.StatusOK, w.Code)
}

// TestWithOTELTracing_SessionIDReadAfterInnerHandler verifies the post-handler
// enrichment: the session ID injected by the inner handler (via pointer mutation)
// is accessible from r.Context() after ServeHTTP — confirming the enrichment
// closure can observe it to set span attributes.
func TestWithOTELTracing_SessionIDReadAfterInnerHandler(t *testing.T) {
	t.Parallel()

	const expectedSessionID = "session-xyz-789"
	var observedSessionID string

	// Wrap the inner handler so we can inspect the session ID that the enrichment
	// closure sees (by reading it from the same request context after ServeHTTP).
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*r = *injectSessionContext(r, expectedSessionID, "backend-a", false)
		w.WriteHeader(http.StatusOK)
	})

	// Proxy that captures the session ID from the request context after the inner
	// handler has run (mimicking what the enrichment closure in WithOTELTracing does).
	observingProxy := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inner.ServeHTTP(w, r)
		observedSessionID = SessionIDFromContext(r.Context())
	})

	handler := WithOTELTracing(observingProxy, "routed")

	req := httptest.NewRequest(http.MethodPost, "/mcp/backend-a", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	assert.Equal(t, expectedSessionID, observedSessionID,
		"session ID injected by inner handler should be visible from r.Context() after ServeHTTP")
}

// TestWithOTELTracing_DifferentTagsAreIndependent verifies that two handlers
// created with different tag values are independent and both route their own
// requests correctly.
func TestWithOTELTracing_DifferentTagsAreIndependent(t *testing.T) {
	t.Parallel()

	makeTaggedHandler := func(tag string) (http.Handler, *string) {
		observed := new(string)
		inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			*observed = tag
			w.WriteHeader(http.StatusOK)
		})
		return WithOTELTracing(inner, tag), observed
	}

	h1, s1 := makeTaggedHandler("unified")
	h2, s2 := makeTaggedHandler("routed")

	h1.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/mcp", nil))
	h2.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/mcp/server", nil))

	assert.Equal(t, "unified", *s1, "h1 inner handler should observe 'unified' tag")
	assert.Equal(t, "routed", *s2, "h2 inner handler should observe 'routed' tag")
}

// TestWithOTELTracing_PreservesResponseHeaders verifies that response headers set
// by the inner handler are forwarded to the client.
func TestWithOTELTracing_PreservesResponseHeaders(t *testing.T) {
	t.Parallel()

	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Custom-Header", "custom-value")
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
	})

	handler := WithOTELTracing(inner, "unified")

	req := httptest.NewRequest(http.MethodGet, "/mcp", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	assert.Equal(t, "custom-value", w.Header().Get("X-Custom-Header"))
	assert.Equal(t, "text/event-stream", w.Header().Get("Content-Type"))
}

// TestWithOTELTracing_EmptyTag verifies that an empty tag string is handled
// without panic — it results in a blank "gateway.tag" span attribute value.
func TestWithOTELTracing_EmptyTag(t *testing.T) {
	t.Parallel()

	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	handler := WithOTELTracing(inner, "")

	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	w := httptest.NewRecorder()

	require.NotPanics(t, func() {
		handler.ServeHTTP(w, req)
	}, "empty tag should not cause a panic")

	assert.Equal(t, http.StatusOK, w.Code)
}

func recordGatewaySpans(t *testing.T) *tracetest.InMemoryExporter {
	t.Helper()
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSyncer(exporter),
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
	)
	previousProvider := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		otel.SetTracerProvider(previousProvider)
		_ = tp.Shutdown(context.Background())
	})
	return exporter
}

func TestWithOTELTracing_ResponseClassification(t *testing.T) {
	t.Setenv("GH_AW_CONVERSATION_ID", "")
	t.Setenv("GITHUB_RUN_ID", "12345")
	exporter := recordGatewaySpans(t)
	us, err := NewUnified(context.Background(), &config.Config{})
	require.NoError(t, err)
	defer us.Close()
	handler := CreateHTTPServerForMCP("", us, nil, "").Handler
	handler.ServeHTTP(httptest.NewRecorder(), mcpDiscoverRequest(t, "/mcp", "test-token"))
	spans := exporter.GetSpans()
	require.NotEmpty(t, spans)
	span := spans[len(spans)-1]
	assert.Equal(t, codes.Unset, span.Status.Code)
	assert.Contains(t, span.Attributes, attribute.Bool("mcp.discovery.fallback", true))
	assert.Contains(t, span.Attributes, tracing.GenAIConversationID.String("12345"))
	assert.Contains(t, span.Attributes, tracing.HTTPResponseStatusCodeKey.Int(400))
	assert.Empty(t, span.Events)

	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			return
		}
		w.WriteHeader(http.StatusBadRequest)
	})
	exporter.Reset()
	wrapped := WithOTELTracing(WithSDKLogging(inner, "test", us), "test")
	wrapped.ServeHTTP(httptest.NewRecorder(), mcpDiscoverRequest(t, "/mcp", "test-token"))
	wrapped.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/mcp", nil))
	spans = exporter.GetSpans()
	require.Len(t, spans, 2)
	assert.Equal(t, codes.Error, spans[0].Status.Code)
	assert.Contains(t, spans[0].Attributes, tracing.ErrorTypeKey.String("400"))
	assert.Contains(t, spans[1].Attributes, attribute.Bool("mcp.stream.sse", true))
	assert.Equal(t, codes.Unset, spans[1].Status.Code)
}

func TestBuildMCPHandler_InjectsTraceparentAndBaggage(t *testing.T) {
	exporter := recordGatewaySpans(t)
	defer otel.SetTextMapPropagator(otel.GetTextMapPropagator())
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))

	var headers http.Header
	cfg := buildDefaultHandlerConfig(&UnifiedServer{}, time.Minute, defaultHandlerConfigOptions{handlerLog: logTransport})
	handler := buildMCPHandler(func(r *http.Request) *sdk.Server {
		headers = r.Header.Clone()
		return nil // Stop at the SDK boundary without opening a session.
	}, cfg)

	req := mcpInitializeRequest(t, "/mcp", "")
	const traceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	req.Header.Set("Traceparent", "00-"+traceID+"-00f067aa0ba902b7-01")
	bag, err := baggage.Parse("region=west")
	require.NoError(t, err)
	req = req.WithContext(baggage.ContextWithBaggage(req.Context(), bag))
	handler.ServeHTTP(httptest.NewRecorder(), req)

	spans := exporter.GetSpans()
	require.Len(t, spans, 1)
	assert.Equal(t, "00-"+traceID+"-"+spans[0].SpanContext.SpanID().String()+"-01", headers.Get("Traceparent"))
	assert.Equal(t, "region=west", headers.Get("Baggage"))
	assert.Empty(t, req.Header.Get("Baggage"))
}

func TestWithOTELTracing_ToolCallsInSSESession(t *testing.T) {
	exporter := recordGatewaySpans(t)
	defer otel.SetTextMapPropagator(otel.GetTextMapPropagator())
	otel.SetTextMapPropagator(propagation.TraceContext{})
	backend := newBackendWithToolResponse(t, "list_issues", defaultToolResponse)
	defer backend.Close()
	us := makeUnifiedWithGuard(t, "tracing-sse-guard", &difcTestGuard{}, backend, "filter")
	defer us.Close()
	for _, tc := range []struct {
		name    string
		handler http.Handler
		path    string
		tool    string
	}{
		{"routed", CreateHTTPServerForRoutedMode("", us, nil, "").Handler, "/mcp/test-server", "list_issues"},
		{"unified", CreateHTTPServerForMCP("", us, nil, "").Handler, "/mcp", "test-server___list_issues"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testToolCallsInSSESession(t, exporter, tc.handler, tc.path, tc.tool)
		})
	}
}

func testToolCallsInSSESession(t *testing.T, exporter *tracetest.InMemoryExporter, handler http.Handler, path, tool string) {
	t.Helper()
	init := httptest.NewRecorder()
	handler.ServeHTTP(init, mcpInitializeRequest(t, path, "test-agent"))
	require.Equal(t, http.StatusOK, init.Code, init.Body.String())
	session := init.Header().Get("Mcp-Session-Id")
	require.NotEmpty(t, session)

	srv := httptest.NewServer(handler)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	get, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+path, nil)
	require.NoError(t, err)
	get.Header.Set("Accept", "text/event-stream")
	get.Header.Set("Authorization", "test-agent")
	get.Header.Set("Mcp-Session-Id", session)
	stream, err := srv.Client().Do(get)
	require.NoError(t, err)
	defer stream.Body.Close()
	require.Equal(t, http.StatusOK, stream.StatusCode)

	for _, id := range []int{2, 3} {
		exporter.Reset()
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":%q,"arguments":{}}}`, id, tool)
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "test-agent")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Mcp-Session-Id", session)
		if id == 3 {
			req.Header.Set("Traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())

		spans := make(map[string]tracetest.SpanStub)
		for _, span := range exporter.GetSpans() {
			spans[span.Name] = span
		}
		require.Contains(t, spans, "gateway.request")
		require.Contains(t, spans, "mcp.tool_call", w.Body.String())
		require.Contains(t, spans, "gateway.backend.execute")
		request, tool := spans["gateway.request"], spans["mcp.tool_call"]
		if id == 3 {
			assert.Equal(t, "00f067aa0ba902b7", request.Parent.SpanID().String())
		}
		assert.Equal(t, request.SpanContext.TraceID(), tool.Parent.TraceID())
		assert.Equal(t, request.SpanContext.SpanID(), tool.Parent.SpanID())
		assert.False(t, tool.Parent.IsRemote())
		assert.Equal(t, tool.SpanContext.SpanID(), spans["gateway.backend.execute"].Parent.SpanID())
	}
}

func TestWithOTELTracing_AuthenticatedIdentityThroughSDKHandler(t *testing.T) {
	t.Setenv("GH_AW_CONVERSATION_ID", "")
	t.Setenv("GITHUB_RUN_ID", "")
	const (
		authenticatedID = "authenticated-agent"
		spoofedID       = "spoofed-agent"
	)

	exporter := recordGatewaySpans(t)
	us, err := NewUnified(context.Background(), &config.Config{})
	require.NoError(t, err)
	defer us.Close()

	handler := CreateHTTPServerForMCP("", us, []string{authenticatedID}, "").Handler
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}`
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", authenticatedID)
	req.Header.Set("X-Agent-ID", spoofedID)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	var gatewaySpan *tracetest.SpanStub
	for _, span := range exporter.GetSpans() {
		if span.Name == "gateway.request" {
			spanCopy := span
			gatewaySpan = &spanCopy
			break
		}
	}
	require.NotNil(t, gatewaySpan, "real SDK handler must create a gateway.request span")

	var conversationID string
	for _, attr := range gatewaySpan.Attributes {
		if attr.Key == tracing.GenAIConversationID {
			conversationID = attr.Value.AsString()
			break
		}
	}
	assert.Equal(t, util.HashIdentifierForLog(authenticatedID), conversationID)
	assert.NotEqual(t, util.HashIdentifierForLog(spoofedID), conversationID)
}

// TestWithOTELTracing_InnerHandlerError verifies that when the inner handler
// returns an error status (5xx), it is still forwarded to the client and no panic
// occurs during span recording.
func TestWithOTELTracing_InnerHandlerError(t *testing.T) {
	t.Parallel()

	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"internal server error"}`))
	})

	handler := WithOTELTracing(inner, "unified")

	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	w := httptest.NewRecorder()

	require.NotPanics(t, func() {
		handler.ServeHTTP(w, req)
	})

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, w.Body.String(), "internal server error")
}
