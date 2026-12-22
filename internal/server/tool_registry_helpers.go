package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/github/gh-aw-mcpg/internal/config"
	"github.com/github/gh-aw-mcpg/internal/launcher"
	"github.com/github/gh-aw-mcpg/internal/logger"
	"github.com/github/gh-aw-mcpg/internal/mcp"
	"github.com/github/gh-aw-mcpg/internal/util"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/propagation"
	oteltrace "go.opentelemetry.io/otel/trace"
)

var logToolRegistryHelpers = logger.ForFile()

// launchResult stores the result of a backend server launch.
type launchResult struct {
	serverID string
	err      error
	duration time.Duration
}

// registerToolWithoutValidation registers a tool with the SDK server using the Server.AddTool
// method (not the sdk.AddTool function) to bypass JSON Schema validation. This allows including
// InputSchema from backends that use different JSON Schema versions (e.g., draft-07) without
// validation errors, which is critical for clients to understand tool parameters.
//
// # Three-argument handler convention
//
// Throughout this package, tool handlers use a three-argument form:
//
//	func(ctx context.Context, req *sdk.CallToolRequest, state interface{}) (*sdk.CallToolResult, interface{}, error)
//
// This differs from the SDK's native two-argument form. The extra parameters serve
// two internal purposes:
//   - state interface{}: reserved for the jq middleware pipeline (currently always nil at
//     the call site; middleware may propagate state between pre- and post-processing steps).
//   - second return value interface{}: carries intermediate data for the DIFC write-sink
//     logger so it can record the raw backend result alongside the final tool result.
//
// The wrapper in this function adapts the three-argument form back to the SDK's two-argument
// form when registering with the SDK server.
//
// NOTE: The Server.AddTool method (used here) does not validate tool arguments against the
// input schema at call time, whereas the package-level sdk.AddTool function does. The method
// does require that InputSchema is non-nil and has type "object" (enforced since v1.5.0), but
// it does not validate the argument values — that responsibility belongs to the caller.
// This distinction relies on internal SDK behaviour and must be re-verified on every SDK upgrade.
// Verified correct for go-sdk v1.9.1 by TestArgumentValidationBypassCanary.
// Track https://github.com/modelcontextprotocol/go-sdk/issues for a supported validation bypass.
func registerToolWithoutValidation(server *sdk.Server, tool *sdk.Tool, handler func(context.Context, *sdk.CallToolRequest, interface{}) (*sdk.CallToolResult, interface{}, error)) {
	logToolRegistryHelpers.Printf("Registering tool without validation: %s", tool.Name)
	server.AddTool(tool, func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		if req.Extra != nil && req.Extra.Header.Get("Traceparent") != "" {
			// Restore buildMCPHandler's local parent without replacing SDK session values or cancellation.
			parent := propagation.TraceContext{}.Extract(context.Background(), propagation.HeaderCarrier(req.Extra.Header))
			ctx = oteltrace.ContextWithSpanContext(ctx, oteltrace.SpanContextFromContext(parent).WithRemote(false))
		}
		result, _, err := handler(ctx, req, nil)
		return result, err
	})
}

// unifiedHandlerFor resolves and wraps backend handlers for filtered routed tool views.
func unifiedHandlerFor(us *UnifiedServer, backendID, handlerLabel string) func(ToolInfo) func(context.Context, *sdk.CallToolRequest, interface{}) (*sdk.CallToolResult, interface{}, error) {
	return func(toolInfo ToolInfo) func(context.Context, *sdk.CallToolRequest, interface{}) (*sdk.CallToolResult, interface{}, error) {
		handler := us.GetToolHandler(backendID, toolInfo.Name)
		if handler == nil {
			logRouted.Printf("WARNING: No handler found for %s", util.PrefixToolName(backendID, toolInfo.Name))
			return nil
		}
		return func(ctx context.Context, req *sdk.CallToolRequest, _ interface{}) (*sdk.CallToolResult, interface{}, error) {
			logRouted.Printf("[ROUTED] Calling %s handler for: %s", handlerLabel, toolInfo.Name)
			return handler(ctx, req, nil)
		}
	}
}

// backendToolIdentity pairs a routed tool's name with its backend ID.
func backendToolIdentity(backendID string) func(ToolInfo) (string, string) {
	return func(toolInfo ToolInfo) (string, string) {
		return backendID, toolInfo.Name
	}
}

// toolInfoHandler selects the handler stored in a tool's metadata.
func toolInfoHandler(toolInfo ToolInfo) func(context.Context, *sdk.CallToolRequest, interface{}) (*sdk.CallToolResult, interface{}, error) {
	return toolInfo.Handler
}

// registerFilteredTools registers tools allowed for an agent and returns their count.
func registerFilteredTools(
	server *sdk.Server,
	tools []ToolInfo,
	agentID string,
	toolIdentity func(ToolInfo) (backendID, toolName string),
	canUseTool func(agentID, backendID, toolName string) bool,
	handlerFor func(ToolInfo) func(context.Context, *sdk.CallToolRequest, interface{}) (*sdk.CallToolResult, interface{}, error),
) int {
	registered := 0
	for _, toolInfo := range tools {
		backendID, toolName := toolIdentity(toolInfo)
		if !canUseTool(agentID, backendID, toolName) {
			continue
		}

		handler := handlerFor(toolInfo)
		if handler == nil {
			continue
		}

		registerToolWithoutValidation(server, &sdk.Tool{
			Name:        toolInfo.Name,
			Description: toolInfo.Description,
			InputSchema: toolInfo.InputSchema,
			Annotations: toolInfo.Annotations,
		}, handler)
		registered++
	}
	return registered
}

func getToolResponseFilter(cfg *config.Config, serverID, toolName string) string {
	if cfg == nil {
		return ""
	}
	serverCfg, ok := cfg.Servers[serverID]
	if !ok || serverCfg == nil {
		return ""
	}
	return strings.TrimSpace(serverCfg.ToolResponseFilters[toolName])
}

func fetchBackendList[T any](
	ctx context.Context,
	conn *mcp.Connection,
	serverID string,
	method string,
	listResult *T,
	handleRequestError func(error) error,
	handleResponseError func(code int, message string) error,
	handleParseError func(error) error,
) error {
	logToolRegistryHelpers.Printf("Fetching backend list: serverID=%s, method=%s", serverID, method)
	result, err := conn.SendRequestWithServerID(ctx, method, nil, serverID)
	if err != nil {
		return handleRequestError(err)
	}
	if result.Error != nil {
		logToolRegistryHelpers.Printf("Backend list error response: serverID=%s, method=%s, code=%d", serverID, method, result.Error.Code)
		return handleResponseError(result.Error.Code, result.Error.Message)
	}
	if err := json.Unmarshal(result.Result, listResult); err != nil {
		return handleParseError(err)
	}
	return nil
}

// registrationErrors tracks backend servers that failed tool registration and
// logs a summary when finish is called. Both the sequential and parallel
// registration strategies use this type so failure-tracking semantics are
// defined in one place.
type registrationErrors struct {
	failed      []string
	total       int
	unavailable int
}

func (e *registrationErrors) record(serverID string, err error) error {
	e.failed = append(e.failed, serverID)
	if errors.Is(err, launcher.ErrDeferredUnavailable) {
		// Unlike optional backends, deferred backends may require the gateway to start first.
		logger.StartupWarn("Deferred backend %q unavailable at startup; routed requests will retry discovery", serverID)
		return nil
	}
	if errors.Is(err, launcher.ErrOptionalUnavailable) {
		e.unavailable++
		logger.StartupWarn("Optional backend %q unavailable at startup", serverID)
		return nil
	}
	logger.LogErrorToServer(serverID, "backend", "Failed to register tools from %s: %v", serverID, err)
	if errors.Is(err, errBackendConnect) {
		return fmt.Errorf("failed to start backend %q", serverID)
	}
	var validationErr *agentPolicyToolValidationError
	if errors.As(err, &validationErr) {
		return err
	}
	return nil
}

func (e *registrationErrors) finish() error {
	if e.total > 0 && e.unavailable == e.total {
		return fmt.Errorf("no backend connected: %v", e.failed)
	}
	if len(e.failed) > 0 {
		logger.LogWarn("backend", "Tool registration incomplete: %d of %d backends failed: %v — agents will not see tools from these servers",
			len(e.failed), e.total, e.failed)
	} else {
		logToolRegistryHelpers.Printf("Tool registration complete: all %d backend(s) registered successfully", e.total)
	}
	return nil
}

// buildAllowedToolSets builds a per-server map[string]bool set for O(1) lookup.
// Servers with no Tools list are not added to the map, which signals that all
// tools are permitted. If the Tools list contains a "*" entry anywhere, the
// server is treated the same as having no list (all tools allowed).
func buildAllowedToolSets(cfg *config.Config) map[string]map[string]bool {
	return buildAllowedSets(cfg, "tool", func(serverCfg *config.ServerConfig) []string {
		return serverCfg.Tools
	})
}

// buildAllowedPromptSets builds a per-server prompt allowlist for O(1) lookup.
// Servers with no Prompts list, or with a "*" entry, permit every prompt.
func buildAllowedPromptSets(cfg *config.Config) map[string]map[string]bool {
	return buildAllowedSets(cfg, "prompt", func(serverCfg *config.ServerConfig) []string {
		return serverCfg.Prompts
	})
}

func buildAllowedSets(cfg *config.Config, kind string, namesFor func(*config.ServerConfig) []string) map[string]map[string]bool {
	sets := make(map[string]map[string]bool)
	if cfg == nil {
		return sets
	}
	for serverID, serverCfg := range cfg.Servers {
		names := namesFor(serverCfg)
		if len(names) == 0 {
			continue
		}
		if slices.Contains(names, "*") {
			logger.LogInfo("backend", "[allowed-%ss] Wildcard \"*\" configured for %s: allowing all %ss", kind, serverID, kind)
			continue
		}
		set := make(map[string]bool, len(names))
		for _, name := range names {
			set[name] = true
		}
		sets[serverID] = set
		logToolRegistryHelpers.Printf("Built allowed %s set for server %s: %d %s(s) permitted", kind, serverID, len(set), kind)
	}
	logToolRegistryHelpers.Printf("Built allowed %s sets: %d server(s) with %s restrictions", kind, len(sets), kind)
	return sets
}

// allowedByServerSet permits every name when the server's set is missing or nil.
func allowedByServerSet(sets map[string]map[string]bool, serverID, name string) bool {
	set := sets[serverID]
	if set == nil {
		return true
	}
	return set[name]
}
