package server

import (
	"net/http"
	"os"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	oteltrace "go.opentelemetry.io/otel/trace"

	"github.com/github/gh-aw-mcpg/internal/logger"
	"github.com/github/gh-aw-mcpg/internal/tracing"
	"github.com/github/gh-aw-mcpg/internal/util"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// mcpHandlerConfig holds the non-factory options for buildMCPHandler.
// Using a struct instead of positional parameters makes call sites
// self-documenting and eliminates the risk of swapping the logTag, apiKey,
// and hmacSecret string arguments.
type mcpHandlerConfig struct {
	handlerLog      *logger.Logger
	sessionTimeout  time.Duration
	streamKeepAlive time.Duration
	logTag          string
	unifiedServer   *UnifiedServer
	apiKeys         []string
	hmacSecret      string
	backendID       string
}

type defaultHandlerConfigOptions struct {
	handlerLog *logger.Logger
	logTag     string
	apiKeys    []string
	hmacSecret string
}

func buildDefaultHandlerConfig(unifiedServer *UnifiedServer, sessionTimeout time.Duration, opts defaultHandlerConfigOptions) mcpHandlerConfig {
	return mcpHandlerConfig{
		handlerLog:      opts.handlerLog,
		sessionTimeout:  sessionTimeout,
		streamKeepAlive: sdk.DefaultStreamKeepAlive,
		logTag:          opts.logTag,
		unifiedServer:   unifiedServer,
		apiKeys:         opts.apiKeys,
		hmacSecret:      opts.hmacSecret,
	}
}

func conversationID(sessionID string) string {
	if id := strings.TrimSpace(os.Getenv("GH_AW_CONVERSATION_ID")); id != "" {
		return id
	}
	if runID := strings.TrimSpace(os.Getenv("GITHUB_RUN_ID")); runID != "" {
		return runID
	}
	return util.HashIdentifierForLog(sessionID)
}

// WithOTELTracing wraps an http.Handler with an OpenTelemetry span for each request.
// The span covers the full HTTP handler lifecycle and includes conversation ID, HTTP path,
// and method as span attributes. The span context is propagated into the request context
// so that nested spans (e.g. tool call spans) are automatically parented to it.
//
// Incoming W3C traceparent/tracestate headers are extracted so that an
// agent-originated trace is continued; if no such headers are present a fresh
// root span (and new trace ID) is created automatically.
func WithOTELTracing(next http.Handler, tag string) http.Handler {
	return withOTELTracing(next, tag, false)
}

func withOTELTracing(next http.Handler, tag string, authEnabled bool) http.Handler {
	logServerHelpers.Printf("WithOTELTracing: wrapping handler with tag=%s", tag)
	enriched := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sessionID := resolveRequestIdentity(r, authEnabled)
		next.ServeHTTP(w, r)
		span := oteltrace.SpanFromContext(r.Context())
		span.SetAttributes(tracing.GenAIConversationID.String(conversationID(sessionID)))
	})
	return tracing.WrapHTTPHandler(enriched, "gateway.request", tracing.GatewayTag.String(tag))
}

// wrapWithMiddleware applies the standard middleware stack to an SDK handler.
// The middleware is applied in the following order (outermost-first):
// 1. OTEL tracing (WithOTELTracing) - OpenTelemetry span for the request
// 2. Auth (applyAuthIfConfigured) - Spec 7.1: API key authentication if configured
// 3. HMAC (applyHMACIfConfigured) - ASI-07: signature verification + replay protection
// 4. Shutdown check (rejectIfShutdown) - Spec 5.1.3: Reject requests during shutdown
// 5. SDK logging (WithSDKLogging) - Detailed JSON-RPC translation debugging
//
// Auth runs before HMAC so that unauthenticated requests are rejected cheaply
// without paying the body-read cost of HMAC validation.
//
// This ensures consistent middleware ordering across both routed and unified server modes.
func wrapWithMiddleware(handler http.Handler, logTag string, unifiedServer *UnifiedServer, apiKeys []string, hmacSecret string) http.HandlerFunc {
	logServerHelpers.Printf("Wrapping handler with middleware: logTag=%s, authEnabled=%v, hmacEnabled=%v", logTag, len(apiKeys) > 0, hmacSecret != "")
	authEnabled := len(apiKeys) > 0 || unifiedServer.delegationEnabled()

	// Wrap SDK handler with detailed logging for JSON-RPC translation debugging
	loggedHandler := withSDKLogging(handler, logTag, unifiedServer, authEnabled)

	delegationMethodHandler := unifiedServer.rejectDelegatedNonToolMethods(loggedHandler)

	// Apply shutdown check middleware (spec 5.1.3)
	// This must come before auth to ensure shutdown takes precedence
	shutdownHandler := rejectIfShutdown(unifiedServer, delegationMethodHandler, "server:"+logTag)

	// Apply HMAC signature verification if secret is configured (ASI-07).
	// HMAC wraps the shutdown handler so only post-auth requests pay the body-read cost.
	hmacHandler := applyHMACIfConfigured(hmacSecret, shutdownHandler.ServeHTTP)

	// Apply auth middleware if API key is configured (spec 7.1).
	// Auth is the outermost application-level check so unauthenticated requests are
	// rejected before HMAC validation (and its body-read overhead) runs.
	var delegatedAuthenticator func(string) bool
	if unifiedServer.delegationEnabled() {
		delegatedAuthenticator = unifiedServer.isDelegatedExecutorAuth
	}
	authedHandler := applyAuthIfConfiguredWithDelegation(apiKeys, delegatedAuthenticator, hmacHandler)

	// Wrap with OTEL tracing span (outermost, so it covers auth + HMAC + shutdown + logging)
	tracingHandler := withOTELTracing(authedHandler, logTag, authEnabled)

	logServerHelpers.Printf("Middleware wrapping complete: logTag=%s", logTag)
	return tracingHandler.ServeHTTP
}

// buildMCPHandler constructs the standard streamable HTTP handler stack used by both
// unified (transport.go) and routed (routed.go) server modes.
//
// The stack (innermost to outermost) is:
//  1. sdk.NewStreamableHTTPHandler - stateful MCP session management
//  2. WrapWithSessionAutoInit - transparent auto-init for clients that skip the
//     MCP initialize handshake (e.g. Gemini CLI v0.37.x)
//  3. wrapWithMiddleware - standard middleware chain (OTEL -> auth -> HMAC ->
//     shutdown check -> SDK logging)
func buildMCPHandler(serverFactory func(*http.Request) *sdk.Server, cfg mcpHandlerConfig) http.Handler {
	logServerHelpers.Printf("buildMCPHandler: logTag=%s, backendID=%s, sessionTimeout=%s", cfg.logTag, cfg.backendID, cfg.sessionTimeout)
	h := sdk.NewStreamableHTTPHandler(serverFactory, &sdk.StreamableHTTPOptions{
		Stateless:       false,
		Logger:          logger.NewSlogLoggerWithHandler(cfg.handlerLog),
		SessionTimeout:  cfg.sessionTimeout,
		StreamKeepAlive: cfg.streamKeepAlive,
	})
	handler := WrapWithSessionAutoInit(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Stateful SDK handlers inherit the initialize context, but RequestExtra
		// carries each POST's headers. Pass the local gateway span, not its caller.
		if r.Method == http.MethodPost && (oteltrace.SpanContextFromContext(r.Context()).IsValid() || r.Header.Get("Traceparent") != "") {
			r = r.Clone(r.Context())
			r.Header.Del("Traceparent")
			r.Header.Del("Tracestate")
			otel.GetTextMapPropagator().Inject(r.Context(), propagation.HeaderCarrier(r.Header))
		}
		h.ServeHTTP(w, r)
	}))
	if cfg.backendID != "" {
		logServerHelpers.Printf("buildMCPHandler: requiring backend registration for backendID=%s", cfg.backendID)
		handler = requireBackendRegistration(cfg.unifiedServer, cfg.backendID, handler)
	}
	return wrapWithMiddleware(handler, cfg.logTag, cfg.unifiedServer, cfg.apiKeys, cfg.hmacSecret)
}
