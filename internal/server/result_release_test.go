package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/github/gh-aw-mcpg/internal/acs"
	"github.com/github/gh-aw-mcpg/internal/config"
	"github.com/github/gh-aw-mcpg/internal/difc"
	"github.com/github/gh-aw-mcpg/internal/guard"
	"github.com/github/gh-aw-mcpg/internal/logger"
	"github.com/github/gh-aw-mcpg/internal/middleware"
	"github.com/github/gh-aw-mcpg/internal/tracing"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestGuardianReleaseAfterFilterBeforePersistence(t *testing.T) {
	for _, decision := range []string{"allow", "deny"} {
		t.Run(decision, func(t *testing.T) {
			peer := newGuardianTestPeer(t)
			peer.decisions["steps/toolCallResult"] = decision
			cfg := peer.config(t)
			cfg.IncludePayloads = true
			backend := newBackendWithToolResponse(t, "test_tool", map[string]any{
				"content": []map[string]any{{"type": "text", "text": `{"secret":"backend-sensitive-value"}`}},
			})
			defer backend.Close()
			us, err := NewUnified(context.Background(), &config.Config{
				Guardian: cfg,
				Servers: map[string]*config.ServerConfig{"test-server": {
					Type: "http", URL: backend.URL,
					ToolResponseFilters: map[string]string{"test_tool": `{generated: "post-filter-value"}`},
				}},
			})
			require.NoError(t, err)
			defer us.Close()
			payloadDir := t.TempDir()
			us.payloadDir, us.payloadSizeThreshold = payloadDir, 1
			require.NoError(t, us.registerToolsFromBackend("test-server"))
			tool := us.tools["test-server___test_tool"]
			require.NotNil(t, tool)
			logDir := t.TempDir()
			require.NoError(t, logger.InitFileLogger(logDir, "gateway.log"))
			require.NoError(t, logger.InitJSONLLogger(logDir, "rpc.jsonl"))
			defer logger.CloseAllLoggers()

			req := &sdk.CallToolRequest{Params: &sdk.CallToolParamsRaw{Name: tool.Name, Arguments: json.RawMessage(`{}`)}}
			result, data, err := tool.Handler(callCtx("release-session"), req, nil)
			if decision == "deny" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "after backend execution")
				assert.Contains(t, err.Error(), "verify")
				assert.True(t, result.IsError)
				assert.Nil(t, data)
				entries, readErr := os.ReadDir(filepath.Join(payloadDir, "release-session"))
				require.NoError(t, readErr)
				assert.Empty(t, entries)
			} else {
				require.NoError(t, err)
				meta, ok := data.(middleware.PayloadMetadata)
				require.True(t, ok)
				payload, readErr := os.ReadFile(meta.PayloadPath)
				require.NoError(t, readErr)
				assert.Contains(t, string(payload), "post-filter-value")
				assert.NotContains(t, string(payload), "backend-sensitive-value")
			}
			_, requests := peer.snapshot()
			found := false
			for _, request := range requests {
				if request["method"] == "steps/toolCallResult" {
					found = true
					b, marshalErr := json.Marshal(request["params"])
					require.NoError(t, marshalErr)
					assert.Contains(t, string(b), "post-filter-value")
					assert.NotContains(t, string(b), "backend-sensitive-value")
				}
			}
			require.True(t, found)
			for _, file := range []string{"gateway.log", "rpc.jsonl"} {
				b, readErr := os.ReadFile(filepath.Join(logDir, file))
				require.NoError(t, readErr)
				assert.NotContains(t, string(b), "backend-sensitive-value")
			}
		})
	}
}

func TestGuardianWithheldToolSpan(t *testing.T) {
	for _, registered := range []bool{false, true} {
		t.Run(fmt.Sprintf("registered=%t", registered), func(t *testing.T) {
			peer := newGuardianTestPeer(t)
			peer.decisions["steps/toolCallResult"] = "deny"
			backend := newBackendWithToolResponse(t, "test_tool", defaultToolResponse)
			defer backend.Close()
			us, err := NewUnified(context.Background(), &config.Config{
				Guardian: peer.config(t), Servers: map[string]*config.ServerConfig{"test-server": {Type: "http", URL: backend.URL}},
			})
			require.NoError(t, err)
			defer us.Close()
			exporter := tracetest.NewInMemoryExporter()
			tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter), sdktrace.WithSampler(sdktrace.AlwaysSample()))
			defer tp.Shutdown(context.Background())
			us.CachedTracer = tracing.CachedTracer{Tracer: tp.Tracer("test")}
			if registered {
				us.payloadDir = t.TempDir()
				require.NoError(t, us.registerToolsFromBackend("test-server"))
				tool := us.tools["test-server___test_tool"]
				require.NotNil(t, tool)
				req := &sdk.CallToolRequest{Params: &sdk.CallToolParamsRaw{Name: tool.Name, Arguments: json.RawMessage(`{}`)}}
				_, _, err = tool.Handler(callCtx("traced-release"), req, nil)
			} else {
				_, _, err = us.callBackendTool(callCtx("traced-release"), "test-server", "test_tool", nil)
			}
			require.Error(t, err)
			var toolSpan *tracetest.SpanStub
			spans := exporter.GetSpans()
			for i := range spans {
				if spans[i].Name == "mcp.tool_call" {
					toolSpan = &spans[i]
				}
			}
			require.NotNil(t, toolSpan)
			assert.Equal(t, codes.Error, toolSpan.Status.Code)
			assert.Equal(t, "Guardian result withheld", toolSpan.Status.Description)
			var status int64
			for _, attr := range toolSpan.Attributes {
				if attr.Key == tracing.MCPResponseStatus {
					status = attr.Value.AsInt64()
				}
			}
			assert.EqualValues(t, http.StatusForbidden, status)
		})
	}
}

func TestGuardianWithheldBackendErrorsAreNotLogged(t *testing.T) {
	for _, kind := range []string{"jsonrpc", "rate-limit"} {
		t.Run(kind, func(t *testing.T) {
			peer := newGuardianTestPeer(t)
			peer.decisions["steps/toolCallResult"] = "deny"
			backend := newGuardCallToolBackend(t, "test-server", func(w http.ResponseWriter, method string, id any, _ any) {
				response := map[string]any{"jsonrpc": "2.0", "id": id}
				if method == "tools/list" {
					response["result"] = map[string]any{"tools": []map[string]any{{"name": "test_tool", "inputSchema": map[string]any{"type": "object"}}}}
				} else if kind == "jsonrpc" {
					response["error"] = map[string]any{"code": -32603, "message": "backend-error-private-sentinel"}
				} else {
					response["result"] = map[string]any{"isError": true, "content": []map[string]any{{"type": "text", "text": "API rate limit exceeded backend-error-private-sentinel"}}}
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(response)
			})
			defer backend.Close()
			us, err := NewUnified(context.Background(), &config.Config{
				Guardian: peer.config(t), Servers: map[string]*config.ServerConfig{"test-server": {Type: "http", URL: backend.URL}},
			})
			require.NoError(t, err)
			defer us.Close()
			us.payloadDir = t.TempDir()
			require.NoError(t, us.registerToolsFromBackend("test-server"))
			tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.AlwaysSample()))
			defer tp.Shutdown(context.Background())
			us.CachedTracer = tracing.CachedTracer{Tracer: tp.Tracer("test")}
			tool := us.tools["test-server___test_tool"]
			require.NotNil(t, tool)
			logDir := t.TempDir()
			require.NoError(t, logger.InitFileLogger(logDir, "gateway.log"))
			require.NoError(t, logger.InitJSONLLogger(logDir, "rpc.jsonl"))
			defer logger.CloseAllLoggers()
			req := &sdk.CallToolRequest{Params: &sdk.CallToolParamsRaw{Name: tool.Name, Arguments: json.RawMessage(`{}`)}}
			result, data, err := tool.Handler(callCtx("error-release-session"), req, nil)
			require.Error(t, err)
			require.NotNil(t, result)
			assert.True(t, result.IsError)
			assert.Nil(t, data)
			assert.NotContains(t, err.Error(), "backend-error-private-sentinel")
			if kind == "jsonrpc" {
				assert.Contains(t, err.Error(), "outcome is unknown")
			} else {
				assert.Contains(t, err.Error(), "after backend execution")
			}
			for _, file := range []string{"gateway.log", "rpc.jsonl"} {
				b, readErr := os.ReadFile(filepath.Join(logDir, file))
				require.NoError(t, readErr)
				assert.NotContains(t, string(b), "backend-error-private-sentinel")
			}
		})
	}
}

func TestGuardianReleaseControlsReadLabels(t *testing.T) {
	for _, decision := range []string{"allow", "deny"} {
		t.Run(decision, func(t *testing.T) {
			peer := newGuardianTestPeer(t)
			peer.decisions["steps/toolCallResult"] = decision
			backend := newBackendWithToolResponse(t, "list_files", defaultToolResponse)
			defer backend.Close()
			resource := difc.NewLabeledResource("resource")
			resource.Secrecy.Label.Add(difc.Tag("private:org/repo"))
			g := &difcTestGuard{
				name: "release-labels", labelResourceResult: resource, labelResourceOp: difc.OperationRead,
				labelAgentResult: &guard.LabelAgentResult{
					Agent: guard.AgentLabelsPayload{}, DIFCMode: "propagate",
					NormalizedPolicy: map[string]any{"scope_kind": "all", "min-integrity": "none"},
				},
			}

			us := makeUnifiedWithGuard(t, "release-labels-"+decision, g, backend, "propagate")
			defer us.Close()
			client, err := acs.NewClient(peer.config(t))
			require.NoError(t, err)
			us.guardian = client
			us.payloadDir = t.TempDir()
			require.NoError(t, us.registerToolsFromBackend("test-server"))
			tool := us.tools["test-server___list_files"]
			require.NotNil(t, tool)
			req := &sdk.CallToolRequest{Params: &sdk.CallToolParamsRaw{Name: tool.Name, Arguments: json.RawMessage(`{}`)}}
			_, _, err = tool.Handler(callCtx("release-label-session"), req, nil)
			labels, ok := us.AgentRegistry.Get("release-label-session")
			require.True(t, ok)
			if decision == "deny" {
				require.Error(t, err)
				assert.NotContains(t, labels.GetSecrecyTags(), difc.Tag("private:org/repo"))
			} else {
				require.NoError(t, err)
				assert.Contains(t, labels.GetSecrecyTags(), difc.Tag("private:org/repo"))
			}
		})
	}
}

func TestGuardianWithheldDIFCResponseMetadataNotLogged(t *testing.T) {
	peer := newGuardianTestPeer(t)
	peer.decisions["steps/toolCallResult"] = "deny"
	backend := newBackendWithToolResponse(t, "list_files", defaultToolResponse)
	defer backend.Close()
	item := difc.NewLabeledResource("backend-derived-description-sentinel")
	item.Secrecy.Label.Add(difc.Tag("private:backend-derived-tag-sentinel"))
	g := &difcTestGuard{
		name: "release-log-labels",
		labelResponseResult: &difc.CollectionLabeledData{Items: []difc.LabeledItem{{
			Labels: item,
			Data:   map[string]any{"user": map[string]any{"login": "backend-derived-login-sentinel"}},
		}}},
	}
	us := makeUnifiedWithGuard(t, "release-log-labels", g, backend, "filter")
	defer us.Close()
	client, err := acs.NewClient(peer.config(t))
	require.NoError(t, err)
	us.guardian = client
	output := captureServerLog(t, func() {
		_, _, err = us.callBackendTool(callCtx("release-log-session"), "test-server", "list_files", nil)
	})
	require.Error(t, err)
	require.Contains(t, output, "DIFC-FILTERED")
	assert.NotContains(t, output, "backend-derived-description-sentinel")
	assert.NotContains(t, output, "backend-derived-tag-sentinel")
	assert.NotContains(t, output, "backend-derived-login-sentinel")
}
