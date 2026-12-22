// Package tracing provides OpenTelemetry OTLP trace export for the MCP Gateway.
// This file provides span error recording helpers and span start constructors.
package tracing

import (
	"context"
	"errors"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	oteltrace "go.opentelemetry.io/otel/trace"
)

// RecordSpanError records err on span with a stack trace and sets the span status to Error.
// Use this instead of calling RecordError + SetStatus individually for failures
// where a diagnostic stack trace is useful.
func RecordSpanError(span oteltrace.Span, err error, msg string) {
	recordSpanError(span, err, msg, true)
}

func recordSpanError(span oteltrace.Span, err error, msg string, withStackTrace bool) {
	if !span.IsRecording() {
		return
	}
	logTracing.Printf("Recording span error: msg=%s, err=%v", msg, err)
	span.RecordError(err, oteltrace.WithStackTrace(withStackTrace))
	if err != nil {
		span.SetAttributes(ErrorType(err))
	}
	span.SetStatus(codes.Error, msg)
}

// RecordSpanErrorSafe records a scrubbed error on span for security-sensitive paths.
// internalErr is the actual error (logged and returned to the caller via normal channels);
// publicMsg is the message recorded on the span and set as the status description.
// This prevents internal error details from leaking to trace backends, which may be
// operated by third parties.
func RecordSpanErrorSafe(span oteltrace.Span, internalErr error, publicMsg string) {
	if !span.IsRecording() {
		return
	}
	logTracing.Printf("Recording span error (safe): msg=%s, hasInternalError=%t", publicMsg, internalErr != nil)
	publicErr := errors.New(publicMsg)
	span.RecordError(publicErr, oteltrace.WithStackTrace(true))
	span.SetAttributes(ErrorType(publicErr))
	span.SetStatus(codes.Error, publicMsg)
}

// RecordSpanErrorOnAll records err on all provided spans with a stack trace and sets their
// status to Error. Useful when both a parent and child span must reflect the same failure.
func RecordSpanErrorOnAll(err error, msg string, spans ...oteltrace.Span) {
	logTracing.Printf("Recording span error on %d spans: msg=%s", len(spans), msg)
	for _, span := range spans {
		RecordSpanError(span, err, msg)
	}
}

// startSpan is the shared inner implementation used by all public Start*Span helpers.
// It starts a span with the given name, kind, and attributes.
func startSpan(ctx context.Context, tracer oteltrace.Tracer, spanName string, kind oteltrace.SpanKind, attrs ...attribute.KeyValue) (context.Context, oteltrace.Span) {
	return tracer.Start(ctx, spanName,
		oteltrace.WithAttributes(attrs...),
		oteltrace.WithSpanKind(kind),
	)
}

// MCPMethodAttributes describes a decoded MCP request without recording its parameters.
func MCPMethodAttributes(method string) []attribute.KeyValue {
	if method == "" {
		return nil
	}
	if method != MCPMixedBatchMethod && !knownMCPMethods[method] {
		method = "unknown"
	}
	attrs := []attribute.KeyValue{MCPMethodName.String(method)}
	if method == "tools/call" {
		attrs = append(attrs, GenAIOperationName.String("execute_tool"), GenAIAgentName.String("mcp-gateway"))
	}
	return attrs
}

var knownMCPMethods = map[string]bool{
	"completion/complete":                      true,
	"elicitation/create":                       true,
	"initialize":                               true,
	"logging/setLevel":                         true,
	"notifications/cancelled":                  true,
	"notifications/elicitation/complete":       true,
	"notifications/initialized":                true,
	"notifications/message":                    true,
	"notifications/progress":                   true,
	"notifications/prompts/list_changed":       true,
	"notifications/resources/list_changed":     true,
	"notifications/resources/updated":          true,
	"notifications/roots/list_changed":         true,
	"notifications/subscriptions/acknowledged": true,
	"notifications/tasks/status":               true,
	"notifications/tools/list_changed":         true,
	"ping":                                     true,
	"prompts/get":                              true,
	"prompts/list":                             true,
	"resources/list":                           true,
	"resources/read":                           true,
	"resources/subscribe":                      true,
	"resources/templates/list":                 true,
	"resources/unsubscribe":                    true,
	"roots/list":                               true,
	"sampling/createMessage":                   true,
	"server/discover":                          true,
	"subscriptions/listen":                     true,
	"tasks/cancel":                             true,
	"tasks/get":                                true,
	"tasks/list":                               true,
	"tasks/result":                             true,
	"tools/call":                               true,
	"tools/list":                               true,
}

func toolAttributes(serverID, toolName string) []attribute.KeyValue {
	return append(MCPMethodAttributes("tools/call"), GenAIAgentID.String(serverID), GenAIToolName.String(toolName))
}

// StartToolCallSpan starts the outer tool-call OTEL span with standard gen_ai attributes.
// It covers the full tool call lifecycle (all DIFC pipeline phases) in unified server mode.
func StartToolCallSpan(ctx context.Context, tracer oteltrace.Tracer, serverID, toolName string) (context.Context, oteltrace.Span) {
	logTracing.Printf("Starting tool call span: serverID=%s, toolName=%s", serverID, toolName)
	attrs := append(toolAttributes(serverID, toolName), GenAISystem.String("mcp"), MCPMethod.String("tools/call"))
	return startSpan(ctx, tracer, "mcp.tool_call", oteltrace.SpanKindInternal, attrs...)
}

// StartBackendExecuteSpan starts the backend execution child span for the unified server.
// It is a client-kind span that covers the actual RPC to the backend MCP server.
func StartBackendExecuteSpan(ctx context.Context, tracer oteltrace.Tracer, serverID, toolName string) (context.Context, oteltrace.Span) {
	logTracing.Printf("Starting backend execute span: serverID=%s, toolName=%s", serverID, toolName)
	return startSpan(ctx, tracer, "gateway.backend.execute", oteltrace.SpanKindClient, toolAttributes(serverID, toolName)...)
}

// StartDIFCPipelineSpan starts the DIFC pipeline OTEL span for the proxy handler.
// It covers all phases of the DIFC pipeline for a single proxied request.
func StartDIFCPipelineSpan(ctx context.Context, tracer oteltrace.Tracer, toolName, urlPath string) (context.Context, oteltrace.Span) {
	logTracing.Printf("Starting DIFC pipeline span: toolName=%s, urlPath=%s", toolName, urlPath)
	return startSpan(ctx, tracer, "proxy.difc_pipeline", oteltrace.SpanKindInternal,
		GenAIToolName.String(toolName),
		URLPathKey.String(urlPath),
	)
}

// StartProxyForwardSpan starts the backend forward child span for the proxy handler.
// It is a client-kind span that covers the HTTP request forwarded to the upstream API.
func StartProxyForwardSpan(ctx context.Context, tracer oteltrace.Tracer, toolName, urlPath, serverAddress string) (context.Context, oteltrace.Span) {
	logTracing.Printf("Starting proxy forward span: toolName=%s, urlPath=%s", toolName, urlPath)
	return startSpan(ctx, tracer, "proxy.backend.forward", oteltrace.SpanKindClient,
		URLPathKey.String(urlPath),
		ServerAddressKey.String(serverAddress),
		GenAIToolName.String(toolName),
	)
}
