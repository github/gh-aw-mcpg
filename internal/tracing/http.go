// Package tracing provides OpenTelemetry OTLP trace export for the MCP Gateway.
// This file provides HTTP handler wrapping helpers.
package tracing

import (
	"errors"
	"fmt"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	oteltrace "go.opentelemetry.io/otel/trace"

	"github.com/github/gh-aw-mcpg/internal/httputil"
	"github.com/github/gh-aw-mcpg/internal/logger"
)

var logHTTP = logger.ForFile()

// statusResponseWriter wraps http.ResponseWriter to capture the HTTP response
// status code. It embeds httputil.BaseResponseWriter which provides WriteHeader,
// Write (with implicit-200 capture), and Unwrap for transparent interface
// delegation (e.g. http.Flusher, http.Hijacker).
type statusResponseWriter struct {
	httputil.BaseResponseWriter
	discoveryFallback bool
}

// MarkDiscoveryFallback identifies an expected MCP version rejection confirmed by the SDK middleware.
func MarkDiscoveryFallback(w http.ResponseWriter) {
	if srw, ok := w.(*statusResponseWriter); ok {
		srw.discoveryFallback = true
	}
}

// WrapHTTPHandler wraps an http.Handler with an OpenTelemetry server span.
// A span named spanName is created for every request, with
// http.request.method and http.route set automatically. Extra attrs are merged in.
//
// Incoming W3C traceparent/tracestate headers are extracted so that an
// agent-originated trace is continued; if no such headers are present a fresh
// root span (and new trace ID) is created automatically.
//
// This is a low-level helper used by both the MCP gateway middleware and the
// GitHub API proxy. Callers that need session-level attributes (e.g. session.id)
// should add them as extra attrs or extend the context themselves.
func WrapHTTPHandler(next http.Handler, spanName string, extraAttrs ...attribute.KeyValue) http.Handler {
	return wrapHTTPHandler(next, spanName, true, extraAttrs...)
}

// WrapHTTPHandlerWithoutPath instruments a handler without recording request paths.
func WrapHTTPHandlerWithoutPath(next http.Handler, spanName string, extraAttrs ...attribute.KeyValue) http.Handler {
	return wrapHTTPHandler(next, spanName, false, extraAttrs...)
}

func wrapHTTPHandler(next http.Handler, spanName string, includePath bool, extraAttrs ...attribute.KeyValue) http.Handler {
	logHTTP.Printf("Registering HTTP handler with OTel span: span=%s, extraAttrs=%d", spanName, len(extraAttrs))
	t := Tracer()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Extract incoming W3C trace context (traceparent / tracestate).
		// If the headers are absent the returned ctx is unchanged and OTEL
		// will generate a fresh trace ID when the span is started.
		ctx := otel.GetTextMapPropagator().Extract(r.Context(), propagation.HeaderCarrier(r.Header))

		hasRemoteParent := oteltrace.SpanContextFromContext(ctx).IsRemote()
		if includePath {
			logHTTP.Printf("Handling request: span=%s, method=%s, path=%s, remoteParent=%v", spanName, r.Method, r.URL.Path, hasRemoteParent)
		} else {
			logHTTP.Printf("Handling request: span=%s, method=%s, remoteParent=%v", spanName, r.Method, hasRemoteParent)
		}

		route := r.Pattern
		if method, path, ok := strings.Cut(route, " "); ok {
			if strings.EqualFold(method, r.Method) {
				route = path
			} else {
				logHTTP.Printf("Route pattern method mismatch: span=%s, patternMethod=%s, requestMethod=%s", spanName, method, r.Method)
				route = ""
			}
		}

		attrs := append([]attribute.KeyValue{HTTPRequestMethodKey.String(r.Method)}, extraAttrs...)
		if includePath {
			attrs = append(attrs, URLPathKey.String(r.URL.Path))
		}
		if includePath && route != "" {
			attrs = append(attrs, HTTPRouteKey.String(route))
		}

		ctx, span := t.Start(ctx, spanName,
			oteltrace.WithAttributes(attrs...),
			oteltrace.WithSpanKind(oteltrace.SpanKindServer),
		)
		defer span.End()

		logHTTP.Printf("Span started: span=%s, traceID=%s", spanName, span.SpanContext().TraceID())

		srw := &statusResponseWriter{BaseResponseWriter: httputil.BaseResponseWriter{ResponseWriter: w, StatusCode: http.StatusOK}}
		defer func() {
			span.SetAttributes(HTTPResponseStatusCodeKey.Int(srw.StatusCode))
			if mediaType, _, _ := mime.ParseMediaType(srw.Header().Get("Content-Type")); mediaType == "text/event-stream" {
				span.SetAttributes(attribute.Bool("mcp.stream.sse", true))
			}
			if srw.StatusCode == http.StatusBadRequest && srw.discoveryFallback {
				span.SetAttributes(attribute.Bool("mcp.discovery.fallback", true))
			} else if srw.StatusCode >= 400 {
				msg := http.StatusText(srw.StatusCode)
				if msg == "" {
					msg = fmt.Sprintf("HTTP %d", srw.StatusCode)
				}
				logHTTP.Printf("HTTP error observed: span=%s, statusCode=%d, msg=%s", spanName, srw.StatusCode, msg)
				// A status-only error has no failure-site stack to capture.
				span.RecordError(errors.New(msg))
				span.SetAttributes(ErrorTypeKey.String(strconv.Itoa(srw.StatusCode)))
				span.SetStatus(codes.Error, msg)
			}
		}()
		next.ServeHTTP(srw, r.WithContext(ctx))
	})
}
