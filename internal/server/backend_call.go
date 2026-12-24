package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/github/gh-aw-mcpg/internal/difc"
	"github.com/github/gh-aw-mcpg/internal/envutil"
	"github.com/github/gh-aw-mcpg/internal/githubhttp"
	"github.com/github/gh-aw-mcpg/internal/guard"
	"github.com/github/gh-aw-mcpg/internal/launcher"
	"github.com/github/gh-aw-mcpg/internal/logger"
	"github.com/github/gh-aw-mcpg/internal/mcp"
	"github.com/github/gh-aw-mcpg/internal/sanitize"
	"github.com/github/gh-aw-mcpg/internal/syncutil"
	"github.com/github/gh-aw-mcpg/internal/tracing"
	"github.com/github/gh-aw-mcpg/internal/util"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/attribute"
	oteltrace "go.opentelemetry.io/otel/trace"
)

// executeBackendRequest sends a JSON-RPC request to a backend server and unmarshals the
// result into T. It centralizes: GetOrLaunchForSession → SendRequestWithServerID →
// error check → unmarshal.
func executeBackendRequest[T any](ctx context.Context, l *launcher.Launcher, serverID, sessionID, method string, params map[string]interface{}) (T, error) {
	logUnified.Printf("executeBackendRequest: serverID=%s, method=%s", serverID, method)
	var zero T
	conn, err := launcher.GetOrLaunchForSession(l, serverID, sessionID)
	if err != nil {
		logUnified.Printf("executeBackendRequest: failed to connect to backend %s: %s", serverID, sanitize.RedactErrorForLogIf(err, mcp.BackendResponseLoggingSuppressed(ctx)))
		return zero, fmt.Errorf("failed to connect to backend %s: %w", serverID, err)
	}

	response, err := conn.SendRequestWithServerID(ctx, method, params, serverID)
	if err != nil {
		return zero, err
	}

	if response.Error != nil {
		logUnified.Printf("executeBackendRequest: backend error: serverID=%s, method=%s, code=%d", serverID, method, response.Error.Code)
		return zero, fmt.Errorf("backend error server=%s method=%s: code=%d, message=%s", serverID, method, response.Error.Code, response.Error.Message)
	}

	var result T
	if err := json.Unmarshal(response.Result, &result); err != nil {
		return zero, fmt.Errorf("failed to parse %s result: %w", method, err)
	}

	return result, nil
}

// executeBackendToolCall executes a backend MCP tool call and returns the raw result.
// This helper consolidates the common pattern of:
// 1. Get or launch backend connection
// 2. Send tools/call request
// 3. Check for backend error
// 4. Unmarshal and return result
//
// Callers are responsible for adapting the result to their specific return types
// and wrapping errors as needed.
func executeBackendToolCall(ctx context.Context, l *launcher.Launcher, serverID, sessionID, toolName string, args interface{}) (interface{}, error) {
	logUnified.Printf("executeBackendToolCall: serverID=%s, toolName=%s", serverID, toolName)
	return executeBackendRequest[interface{}](ctx, l, serverID, sessionID, "tools/call", map[string]interface{}{
		"name":      toolName,
		"arguments": args,
	})
}

var executeBackendToolCallFunc = executeBackendToolCall

// guardBackendCaller implements guard.BackendCaller for guards to query backend metadata
type guardBackendCaller struct {
	server   *UnifiedServer
	serverID string
	ctx      context.Context
}

func (g *guardBackendCaller) CallTool(ctx context.Context, toolName string, args interface{}) (interface{}, error) {
	// Intercept synthetic tools that require direct REST API calls
	if toolName == "get_collaborator_permission" {
		return g.callCollaboratorPermission(ctx, args)
	}

	// Make a read-only call to the backend for metadata
	// This bypasses DIFC checks since it's internal to the guard
	logUnified.Printf("[DIFC] Guard calling backend %s tool %s for metadata", g.serverID, toolName)

	sessionID := SessionIDFromContext(g.ctx)

	return executeBackendToolCallFunc(g.ctx, g.server.launcher, g.serverID, sessionID, toolName, args)
}

// callCollaboratorPermission makes a direct REST API call to GitHub to get a user's
// effective permission level for a repository. This is more accurate than author_association
// because it includes inherited org permissions.
func (g *guardBackendCaller) callCollaboratorPermission(ctx context.Context, args interface{}) (interface{}, error) {
	argsMap, ok := args.(map[string]interface{})
	if !ok {
		logUnified.Printf("get_collaborator_permission: unexpected args type %T, expected map[string]interface{}", args)
		return nil, fmt.Errorf("get_collaborator_permission: unexpected args type: %T", args)
	}

	// The guard-internal metadata call carries the same private selectors as the
	// agent-visible call it is labeling, so every log site below resolves the
	// enclave redaction decision from the originating request context.
	sensitive := sanitize.ShouldRedactPayload(mcp.IsEnclaveSession(g.ctx))
	owner, repo, username, err := githubhttp.ParseCollaboratorPermissionArgs(argsMap, sensitive)
	logOwner, logRepo, logUser := githubhttp.CollaboratorSelectorsForLog(sensitive, owner, repo, username)
	if err != nil {
		logUnified.Printf("get_collaborator_permission: missing required args (owner=%q repo=%q username=%q)", logOwner, logRepo, logUser)
		return nil, err
	}

	token := envutil.LookupGitHubToken()
	if token == "" {
		logUnified.Printf("get_collaborator_permission: no GitHub token available for %s/%s user %s, skipping", logOwner, logRepo, logUser)
		return nil, fmt.Errorf("get_collaborator_permission: no GitHub token available")
	}

	apiURL := envutil.DeriveGitHubAPIURL(envutil.DefaultGitHubAPIBaseURL)
	result, err := githubhttp.FetchCollaboratorPermission(
		ctx,
		owner,
		repo,
		username,
		func(ctx context.Context, apiPath string) (*http.Response, error) {
			logUnified.Printf("get_collaborator_permission: GET %s (for %s/%s user %s)",
				util.HashPathForLogIf(sensitive, apiPath), logOwner, logRepo, logUser)
			resp, err := githubhttp.DoGitHubGET(ctx, apiURL, apiPath, githubhttp.TokenAuthHeader(token))
			if err != nil {
				logUnified.Printf("get_collaborator_permission: REST call failed for %s/%s user %s: %s",
					logOwner, logRepo, logUser, sanitize.RedactErrorForLogIf(err, sensitive))
				return nil, fmt.Errorf("REST call failed: %w", err)
			}
			return resp, nil
		},
		logUnified.Printf,
		sensitive,
	)
	if err != nil {
		logUnified.Printf("get_collaborator_permission: request failed for %s/%s user %s: %s",
			logOwner, logRepo, logUser, sanitize.RedactErrorForLogIf(err, sensitive))
		return nil, fmt.Errorf("get_collaborator_permission: %w", err)
	}
	return result, nil
}

// getCircuitBreaker returns the circuit breaker for serverID, creating one with
// defaults if none exists (e.g., when called from tests that bypass NewUnified).
func (us *UnifiedServer) getCircuitBreaker(serverID string) *circuitBreaker {
	us.circuitBreakersMu.Lock()
	if us.circuitBreakers == nil {
		us.circuitBreakers = make(map[string]*circuitBreaker)
	}
	cache := us.circuitBreakers
	us.circuitBreakersMu.Unlock()

	cb, _ := syncutil.MapGetOrCreate(&us.circuitBreakersMu, cache, serverID, func() (*circuitBreaker, error) {
		logUnified.Printf("Creating new circuit breaker for serverID=%s (threshold=%d, cooldown=%v)", serverID, DefaultRateLimitThreshold, DefaultRateLimitCooldown)
		return newCircuitBreaker(serverID, DefaultRateLimitThreshold, DefaultRateLimitCooldown), nil
	})
	return cb
}

// isToolAllowed reports whether toolName is permitted by the server's configured
// allowed-tools list. When no list is configured (empty), all tools are allowed.
// Uses the pre-computed allowedToolSets map for O(1) lookup.
func (us *UnifiedServer) isToolAllowed(serverID, toolName string) bool {
	allowed := allowedByServerSet(us.allowedToolSets, serverID, toolName)
	if !allowed {
		logUnified.Printf("isToolAllowed: tool blocked by allowlist: serverID=%s, toolName=%s", serverID, toolName)
	}
	return allowed
}

// withToolTimeout applies the per-server tool timeout, falling back to the gateway
// timeout. With neither configured, it returns the original context and a no-op cancel.
func (us *UnifiedServer) withToolTimeout(ctx context.Context, serverID, operation string) (context.Context, context.CancelFunc) {
	toolTimeout := 0
	if us.cfg != nil {
		if serverCfg, ok := us.cfg.Servers[serverID]; ok && serverCfg != nil && serverCfg.ToolTimeout > 0 {
			toolTimeout = serverCfg.ToolTimeout
			logUnified.Printf("%s: using per-server tool_timeout=%d for serverID=%s", operation, toolTimeout, serverID)
		} else if us.cfg.Gateway != nil && us.cfg.Gateway.ToolTimeout > 0 {
			toolTimeout = us.cfg.Gateway.ToolTimeout
		}
	}
	if toolTimeout > 0 {
		logUnified.Printf("%s: applying timeout: serverID=%s, timeoutSeconds=%d", operation, serverID, toolTimeout)
		return context.WithTimeout(ctx, time.Duration(toolTimeout)*time.Second)
	}
	return ctx, func() {}
}

const securityAlertResponseWithheldMessage = "The security alert update was sent, but its response was withheld by data access policy. Verify the alert state before retrying."

// backendResponseError withholds read-response failures without exposing the cause,
// returning a non-error result and leaving httpStatusCode unchanged. For non-read
// responses, it sets HTTP 500 and returns an error result wrapping err with message.
func backendResponseError(pre *guard.PipelinePreResult, httpStatusCode *int, err error, message string) (*sdk.CallToolResult, any, error) {
	if pre.ResponseIsRead {
		return mcp.NewTextCallToolResult(securityAlertResponseWithheldMessage, false), nil, nil
	}
	*httpStatusCode = 500
	return mcp.NewErrorCallToolResult(fmt.Errorf("%s: %w", message, err))
}

// callBackendTool calls a tool on a backend server with DIFC enforcement
func (us *UnifiedServer) callBackendTool(ctx context.Context, serverID, toolName string, args interface{}) (outputResult *sdk.CallToolResult, outputData interface{}, outputErr error) {
	// Note: Session validation happens at the tool registration level via closures
	// The closure captures the request and validates before calling this method
	logUnified.Printf("callBackendTool: serverID=%s, toolName=%s", serverID, toolName)

	// Apply the configured tool timeout as a context deadline so backend calls
	// (including HTTP backends) are bounded by toolTimeout rather than hanging
	// indefinitely.  This is the primary enforcement point for the gateway's
	// tool execution budget.
	// Per-server tool_timeout takes precedence over the global gateway.tool_timeout.
	ctx, cancel := us.withToolTimeout(ctx, serverID, "callBackendTool")
	defer cancel()

	// Start an OTEL span for the full tool call lifecycle (spans all phases 0–6)
	// Attribute names follow the OpenTelemetry gen_ai semantic conventions
	ctx, toolSpan := tracing.StartToolCallSpan(ctx, us.GetTracer(), serverID, toolName)
	// httpStatusCode tracks the conceptual HTTP status of the proxied response (spec §4.1.3.6).
	// It starts at 200 and is updated to 500 (error), 403 (access denied), or 429 (budget
	// exhaustion) before each exit.
	httpStatusCode := 200
	sessionID := us.getSessionID(ctx)
	release, managedRelease := ctx.Value(resultReleaseKey{}).(*resultRelease)
	if !managedRelease {
		release = &resultRelease{}
		defer func() {
			outputResult, outputData, outputErr = release.check(ctx, outputResult, outputData, outputErr)
			release.finish(ctx, outputResult, outputErr)
		}()
	}
	release.finishSpan = func(withheld bool) {
		if withheld {
			httpStatusCode = 403
			tracing.RecordSpanErrorSafe(toolSpan, nil, "Guardian result withheld")
		}
		toolSpan.SetAttributes(tracing.MCPResponseStatus.Int(httpStatusCode))
		toolSpan.End()
	}
	guardianCall, err := us.newGuardianCall(sessionID, serverID, toolName)
	if err != nil {
		httpStatusCode = 403
		return mcp.NewErrorCallToolResult(err)
	}
	release.guardian = guardianCall
	ctx, err = us.authorizeDelegatedToolCall(ctx, serverID, toolName, args)
	if err != nil {
		httpStatusCode = 403
		tracing.RecordSpanError(toolSpan, err, "delegation denied")
		return mcp.NewErrorCallToolResult(err)
	}
	// Resolve the redaction decision after delegation authorization, which is where a
	// delegated executor acquires the enclave marker, so every log site below (including
	// the request arguments) honors it.
	redactEnclave := sanitize.ShouldRedactPayload(mcp.IsEnclaveSession(ctx))
	if redactEnclave {
		argsJSON, _ := json.Marshal(args)
		logUnified.Printf("callBackendTool: args=%s", sanitize.RedactedPayloadText(argsJSON))
	} else {
		logUnified.Printf("callBackendTool: args=%+v", args)
	}

	// Keep tool calls independently queryable by the request's conversation ID.
	conversationIDAttribute := tracing.GenAIConversationID.String(conversationID(sessionID))
	if toolSpan.IsRecording() {
		toolSpan.SetAttributes(conversationIDAttribute)
	}

	// **Per-agent policy enforcement**: reject calls to servers/tools the
	// authenticated agent is not permitted to use. This is defense-in-depth
	// alongside the per-agent tool-visibility filtering applied at session
	// establishment (createAgentFilteredServer / createAgentFilteredUnifiedServer).
	if us.agentPoliciesEnforced() && !delegatedToolAuthorized(ctx, serverID, toolName) {
		agentIdentity := guard.GetAgentIDFromContext(ctx)
		if !us.agentCanUseTool(agentIdentity, serverID, toolName) {
			logger.LogWarn("client", "tools/call denied by per-agent policy: agent=%s tool=%q server=%s",
				util.HashIdentifierForLog(agentIdentity), toolName, serverID)
			httpStatusCode = 403
			deniedErr := fmt.Errorf("tool %q on server %q is not permitted for this agent", toolName, serverID)
			tracing.RecordSpanError(toolSpan, deniedErr, "agent policy denied")
			return mcp.NewErrorCallToolResult(deniedErr)
		}

	}

	// Stateful guards keep label_agent policy context in their module memory.
	// Multi-agent gateways therefore use an isolated instance per agent/server.
	g, err := us.guardForSession(ctx, sessionID, serverID)
	if err != nil {
		httpStatusCode = 500
		return mcp.NewErrorCallToolResult(fmt.Errorf("failed to create isolated guard session: %w", err))
	}

	// **Allowed-tools enforcement**: reject calls for tools not in the configured list.
	// This is a server-side guard so agents cannot bypass client-side --allowed-tools
	// filters by sending raw tools/call requests directly to the gateway.
	if !us.isToolAllowed(serverID, toolName) {
		logger.LogWarn("client", "tools/call denied: tool=%q not in allowed-tools for server=%s",
			toolName, serverID)
		httpStatusCode = 403
		deniedErr := fmt.Errorf("tool %q is not in the allowed-tools list for this server", toolName)
		tracing.RecordSpanError(toolSpan, deniedErr, "tool not allowed")
		return mcp.NewErrorCallToolResult(deniedErr)
	}

	// Initialize policy-driven guard session state (label_agent) before first guarded call.
	pipelineIn, err := us.buildPipelineInput(ctx, sessionID, serverID, toolName, args, g)
	if err != nil {
		httpStatusCode = 500
		return mcp.NewErrorCallToolResult(fmt.Errorf("guard session initialization failed: %w", err))
	}
	if err := us.enforceToolCallLimit(sessionID, serverID, toolName); err != nil {
		httpStatusCode = 429
		tracing.RecordSpanError(toolSpan, err, "tool call limit reached")
		return mcp.NewErrorCallToolResult(err)
	}

	requestEvaluator := pipelineIn.Evaluator
	enforcementMode := pipelineIn.EnforcementMode

	// **Phases 0–2: Get agent labels, label resource, coarse access check**
	agentID := pipelineIn.AgentID
	ctx, pre, err := guard.RunPipelinePrePhases(ctx, pipelineIn)
	if err != nil {
		if denied, detailedErr := guard.HandlePrePhaseError(err); denied != nil {
			// The denied resource description and reason name the private resource the
			// decision was made about, so enclave traffic logs only correlatable tokens.
			deniedDesc := denied.Resource.Description
			deniedReason := sanitize.SanitizeString(denied.EvalResult.Reason)
			if redactEnclave {
				deniedDesc = "item:" + sanitize.KeyedDigest(deniedDesc)
				deniedReason = sanitize.RedactPrivateSelectors(deniedReason)
			}
			logger.LogWarn("difc", "Access DENIED for agent %s to %s: %s",
				util.HashIdentifierForLog(agentID), deniedDesc, deniedReason)
			logCoarseDIFCDenial(ctx, serverID, toolName, denied)
			if toolSpan.IsRecording() {
				toolSpan.AddEvent("difc.access_denied", oteltrace.WithAttributes(
					attribute.String("reason", deniedReason),
				))
			}
			if redactEnclave {
				tracing.RecordSpanErrorSafe(toolSpan, detailedErr, "access denied: "+deniedReason)
			} else {
				tracing.RecordSpanError(toolSpan, detailedErr, "access denied: "+deniedReason)
			}
			httpStatusCode = 403
			return mcp.NewErrorCallToolResult(detailedErr)
		}
		logger.LogWarn("difc", "Guard labeling failed: %s", sanitize.RedactErrorForLogIf(err, redactEnclave))
		httpStatusCode = 500
		return mcp.NewErrorCallToolResult(fmt.Errorf("guard labeling failed: %w", err))
	}
	if toolSpan.IsRecording() {
		toolSpan.AddEvent("difc.pre_phases_complete")
	}
	// Add agent tags snapshot to context for enriched MCP backend logging (Phase 3).
	ctx = context.WithValue(ctx, mcp.AgentTagsSnapshotContextKey, &mcp.AgentTagsSnapshot{
		Secrecy:   difc.TagsToStrings(pre.AgentLabels.GetSecrecyTags()),
		Integrity: difc.TagsToStrings(pre.AgentLabels.GetIntegrityTags()),
	})

	if guardianCall != nil {
		args, err = guardianCall.authorize(ctx, args)
		if err != nil {
			httpStatusCode = 403
			tracing.RecordSpanErrorSafe(toolSpan, err, "Guardian authorization blocked")
			return mcp.NewErrorCallToolResult(err)
		}
		if guardianCall.client.InspectResults() {
			ctx = mcp.WithSuppressedBackendResponseLogging(ctx)
		}
	}

	// **Phase 3: Execute the backend call**
	execCtx, execSpan := tracing.StartBackendExecuteSpan(ctx, us.GetTracer(), serverID, toolName)
	defer execSpan.End()
	execSpan.SetAttributes(conversationIDAttribute)
	if guardianCall != nil && guardianCall.client.InspectResults() {
		execCtx, release.credentials = mcp.WithCredentialCollector(execCtx)
	}

	// Check the circuit breaker before calling the backend.
	cb := us.getCircuitBreaker(serverID)
	if err := cb.Allow(); err != nil {
		tracing.RecordSpanError(execSpan, err, "circuit breaker open")
		httpStatusCode = 429
		return mcp.NewErrorCallToolResult(err)
	}

	if guardianCall != nil {
		guardianCall.attempted = true
	}
	backendResult, err := executeBackendToolCall(execCtx, us.launcher, serverID, sessionID, toolName, args)
	if err != nil {
		// Transport errors (connection failure, JSON parse error, etc.) are not rate-limit
		// events and must not affect the consecutive rate-limit counter. Leave the circuit
		// breaker state unchanged so genuine rate-limit history is preserved.
		// Use RecordSpanErrorSafe to avoid leaking internal transport/parse error
		// details to trace backends; the full error is returned to the caller and
		// logged separately.
		tracing.RecordSpanErrorSafe(execSpan, err, "tool execution failed")
		// Explicitly release any in-flight HALF-OPEN probe slot so the breaker
		// doesn't stay wedged until probeStrandedTimeout elapses. This does not
		// touch the consecutive rate-limit counter or state.
		cb.RecordProbeReleased()
		httpStatusCode = 500
		return mcp.NewErrorCallToolResult(err)
	}
	if guardianCall != nil {
		guardianCall.executed = true
	}

	// Inspect the tool result for rate-limit indicators from the GitHub MCP server.
	if rateLimited, resetAt := isRateLimitToolResult(backendResult); rateLimited {
		cb.RecordRateLimit(resetAt)
		execSpan.SetAttributes(tracing.RateLimitHit.Bool(true))
		toolSpan.SetAttributes(tracing.RateLimitHit.Bool(true))
		if toolSpan.IsRecording() {
			eventAttrs := []attribute.KeyValue{}
			if !resetAt.IsZero() {
				eventAttrs = append(eventAttrs, attribute.String("reset_at", resetAt.UTC().Format(time.RFC3339)))
			}
			toolSpan.AddEvent("rate_limit.detected", oteltrace.WithAttributes(eventAttrs...))
		}
		tracing.RecordSpanErrorOnAll(errRateLimitExceeded, rateLimitExceededStatus, execSpan, toolSpan)
		httpStatusCode = 429
		// Preserve the original backend error text so the agent sees the actual upstream
		// rate-limit details. ErrCircuitOpen is only returned when cb.Allow() rejects
		// the call before contacting the backend.
		errText := extractRateLimitErrorText(backendResult)
		return mcp.NewErrorTextCallToolResult(errText), backendResult, nil
	}
	cb.RecordSuccess()

	// **Phase 4: Guard labels the response data (for fine-grained filtering)**
	labeledData, err := guard.RunPipelinePhase4(ctx, pipelineIn, pre, backendResult)
	if err != nil {
		logger.LogWarn("difc", "Response labeling failed: %s", sanitize.RedactErrorForLogIf(err, redactEnclave || mcp.BackendResponseLoggingSuppressed(ctx)))
		return backendResponseError(pre, &httpStatusCode, err, "response labeling failed")
	}

	// **Phase 5: Reference Monitor performs fine-grained filtering (if applicable)**
	var finalResult interface{}
	var difcFiltered *difc.FilteredCollectionLabeledData // tracks items removed in filter/propagate mode
	filterResult, err := guard.RunPipelinePhase5(requestEvaluator, pre, labeledData, enforcementMode)
	if err != nil {
		return backendResponseError(pre, &httpStatusCode, err, "failed to convert labeled data")
	}
	if filterResult.Filtered != nil {
		difcFiltered = filterResult.Filtered
		logUnified.Printf("[DIFC] Filtered collection: %d/%d items accessible",
			difcFiltered.GetAccessibleCount(), difcFiltered.TotalCount)

		if pre.ResponseIsRead && difcFiltered.GetFilteredCount() > 0 {
			return mcp.NewTextCallToolResult(securityAlertResponseWithheldMessage, false), nil, nil
		}

		// **Strict mode: block entire response if ANY item is filtered**
		if filterResult.Blocked {
			if pre.ResponseIsRead {
				return mcp.NewTextCallToolResult(securityAlertResponseWithheldMessage, false), nil, nil
			}
			logger.LogWarn("difc", "STRICT MODE: Blocking entire response - %d/%d items violate DIFC policy",
				difcFiltered.GetFilteredCount(), difcFiltered.TotalCount)
			blockErr := fmt.Errorf("DIFC policy violation: %d of %d items in response are not accessible to this agent",
				difcFiltered.GetFilteredCount(), difcFiltered.TotalCount)
			httpStatusCode = 403
			return mcp.NewErrorCallToolResult(blockErr)
		}

		if difcFiltered.GetFilteredCount() > 0 {
			logUnified.Printf("[DIFC] Filtered out %d items due to DIFC policy", difcFiltered.GetFilteredCount())
			logFilteredItems(ctx, serverID, toolName, difcFiltered)

			// **Single-item entirely filtered**: return a structured MCP error so the agent
			// cannot misinterpret "filtered" as "resource not found" (e.g. issue_read).
			// Only apply this to singular-read tools (get_*, *_read).  Collection tools
			// (list_*, search_*) may legitimately return exactly one item that gets filtered
			// and should still receive the notice-only behavior so agents see an empty list
			// rather than an unexpected error.
			if IsSingularReadTool(toolName) && difcFiltered.GetAccessibleCount() == 0 && difcFiltered.GetFilteredCount() == 1 {
				filteredErr := buildDIFCSingleItemFilteredError(ctx, difcFiltered.Filtered[0])
				logger.LogWarn("difc", "Single item filtered — returning MCP error: %s", sanitize.RedactErrorForLogIf(filteredErr, redactEnclave || mcp.BackendResponseLoggingSuppressed(ctx)))
				httpStatusCode = 403
				return mcp.NewErrorCallToolResult(filteredErr)
			}
		}
	}

	if labeledData != nil {
		finalResult = filterResult.FinalResult
		if pre.ResponseIsRead && difcFiltered != nil &&
			difcFiltered.TotalCount == 1 && difcFiltered.GetAccessibleCount() == 1 &&
			difcFiltered.GetFilteredCount() == 0 {
			finalResult = backendResult
		}
	} else {
		// No fine-grained labeling - fall back to the coarse result.
		if !pre.EvalResult.IsAllowed() {
			denied, detailedErr := guard.CoarseDenialError(pre)
			logCoarseDIFCDenial(ctx, serverID, toolName, denied)
			httpStatusCode = 403
			return mcp.NewErrorCallToolResult(detailedErr)
		}
		finalResult = backendResult
	}

	// **Phase 6: Label accumulation (propagate mode)**
	phase6Data := guard.Phase6LabeledData(difcFiltered, labeledData)
	release.labels = func() { guard.RunPipelinePhase6(pre, phase6Data, enforcementMode) }

	// Convert finalResult to SDK CallToolResult format
	callResult, err := mcp.ConvertToCallToolResult(finalResult)
	if err != nil {
		release.labels = nil
		return backendResponseError(pre, &httpStatusCode, err, "failed to convert result")
	}

	// If items were filtered by DIFC policy in filter/propagate mode, append a notice so
	// the agent knows items exist but were withheld.  Without this, an agent receiving an
	// empty (or partial) list has no way to distinguish "no items" from "items filtered",
	// which can cause targeted-dispatch workflows to silently fall back to scheduled mode.
	if difcFiltered != nil {
		if notice := buildDIFCFilteredNotice(difcFiltered); notice != "" {
			callResult.Content = append(callResult.Content, &sdk.TextContent{Text: notice})
		}
	}

	return callResult, finalResult, nil
}
