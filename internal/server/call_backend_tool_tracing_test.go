package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/github/gh-aw-mcpg/internal/tracing"
	"github.com/github/gh-aw-mcpg/internal/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestGatewayMCPSpanAttributes(t *testing.T) {
	t.Setenv("GH_AW_CONVERSATION_ID", "")
	t.Setenv("GITHUB_RUN_ID", "")
	const sessionID = "sess-abc"

	backend := newBackendWithToolResponse(t, "list_issues", defaultToolResponse)
	defer backend.Close()

	us := makeUnifiedWithGuard(t, "tracing-conversation-id-guard", &difcTestGuard{}, backend, "filter")
	defer us.Close()

	// Inject a recording tracer into the unified server so mcp.tool_call spans are captured.
	exporter := tracetest.NewInMemoryExporter()
	sp := sdktrace.NewSimpleSpanProcessor(exporter)
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(sp),
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
	)
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		otel.SetTracerProvider(previous)
		_ = tp.Shutdown(context.Background())
	})
	us.CachedTracer = tracing.CachedTracer{Tracer: tp.Tracer("test")}

	post := func(body string, inner http.HandlerFunc) *httptest.ResponseRecorder {
		handler := wrapWithMiddleware(inner, "routed:test-server", us, []string{sessionID}, "")
		req := httptest.NewRequestWithContext(callCtx(sessionID), http.MethodPost, "/mcp/test-server", strings.NewReader(body))
		req.Header.Set("Authorization", sessionID)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}

	w := post(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_issues"}}`, func(w http.ResponseWriter, r *http.Request) {
		result, _, err := us.callBackendTool(r.Context(), "test-server", "list_issues", map[string]interface{}{})
		require.NoError(t, err)
		require.NotNil(t, result)
		w.WriteHeader(http.StatusOK)
	})
	require.Equal(t, http.StatusOK, w.Code)
	var names []string
	for _, span := range exporter.GetSpans() {
		switch span.Name {
		case "gateway.request", "mcp.tool_call", "gateway.backend.execute":
			names = append(names, span.Name)
			assert.Contains(t, span.Attributes, tracing.GenAIConversationID.String(util.HashIdentifierForLog(sessionID)), span.Name)
			assert.Contains(t, span.Attributes, tracing.GenAIOperationName.String("execute_tool"), span.Name)
			assert.Contains(t, span.Attributes, tracing.GenAIAgentName.String("mcp-gateway"), span.Name)
			assert.Contains(t, span.Attributes, tracing.MCPMethodName.String("tools/call"), span.Name)
		}
	}
	assert.ElementsMatch(t, []string{"gateway.request", "mcp.tool_call", "gateway.backend.execute"}, names)

	exporter.Reset()
	w = post(`{"jsonrpc":"2.0","id":2,"method":"server/discover"}`, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
	})
	require.Equal(t, http.StatusBadRequest, w.Code)
	spans := exporter.GetSpans()
	require.Len(t, spans, 1)
	assert.Equal(t, "gateway.request", spans[0].Name)
	assert.Contains(t, spans[0].Attributes, tracing.HTTPResponseStatusCodeKey.Int(http.StatusBadRequest))
	assert.Contains(t, spans[0].Attributes, tracing.MCPMethodName.String("server/discover"))
	for _, attr := range spans[0].Attributes {
		assert.NotEqual(t, tracing.GenAIOperationName, attr.Key)
		assert.NotEqual(t, tracing.GenAIAgentName, attr.Key)
	}
}
