package mcp

import (
	"context"
	"encoding/json"

	"github.com/github/gh-aw-mcpg/internal/logger"
	"github.com/github/gh-aw-mcpg/internal/sanitize"
)

var logConnLogging = logger.ForFile()

type suppressBackendResponseLoggingKey struct{}

// WithSuppressedBackendResponseLogging prevents unapproved backend response data
// and errors from being written to RPC logs.
func WithSuppressedBackendResponseLogging(ctx context.Context) context.Context {
	return context.WithValue(ctx, suppressBackendResponseLoggingKey{}, true)
}

// BackendResponseLoggingSuppressed reports whether unapproved response data must
// be omitted from diagnostic logs.
func BackendResponseLoggingSuppressed(ctx context.Context) bool {
	suppressed, _ := ctx.Value(suppressBackendResponseLoggingKey{}).(bool)
	return suppressed
}

// logReconnectStart emits the structured log warning that is common to all reconnect paths.
func (c *Connection) logReconnectStart() {
	logConnLogging.Printf("Session expired, starting reconnect: serverID=%s", c.serverID)
	logger.LogWarn("backend", "MCP session expired for %s, attempting to reconnect...", c.serverID)
}

// logReconnectResult emits the structured log entry that signals whether the reconnect
// succeeded or failed. It is the common success/failure telemetry shared by all reconnect paths.
func (c *Connection) logReconnectResult(err error) {
	if err != nil {
		logConnLogging.Printf("Reconnect failed: serverID=%s, error=%s", c.serverID, sanitize.RedactErrorForLog(err))
		logger.LogError("backend", "Session reconnect failed for %s: %s", c.serverID, sanitize.RedactErrorForLog(err))
	} else {
		logConnLogging.Printf("Reconnect succeeded: serverID=%s", c.serverID)
		logger.LogInfo("backend", "Session successfully reconnected for %s", c.serverID)
	}
}

func snapshotTags(snapshot *AgentTagsSnapshot) ([]string, []string) {
	if snapshot == nil {
		logConnLogging.Print("snapshotTags: no agent tag snapshot attached")
		return nil, nil
	}
	logConnLogging.Printf("snapshotTags: secrecyCount=%d, integrityCount=%d", len(snapshot.Secrecy), len(snapshot.Integrity))
	return snapshot.Secrecy, snapshot.Integrity
}

// logOutboundRPCRequest logs an outbound RPC request, optionally attaching agent DIFC tag snapshots.
// enclaveSession carries the request's enclave provenance so the payload is reduced to metadata.
func logOutboundRPCRequest(serverID string, method string, payload []byte, snapshot *AgentTagsSnapshot, enclaveSession bool) {
	logConnLogging.Printf("Outbound RPC request: serverID=%s, method=%s, payloadBytes=%d, enclave=%v", serverID, method, len(payload), enclaveSession)
	agentSecrecy, agentIntegrity := snapshotTags(snapshot)
	logger.LogRPCRequestForSession(logger.RPCDirectionOutbound, serverID, method, payload, agentSecrecy, agentIntegrity, enclaveSession)
}

// logInboundRPCResponse logs an inbound RPC response, optionally attaching agent DIFC tag snapshots.
// enclaveSession carries the request's enclave provenance so the payload is reduced to metadata.
func logInboundRPCResponse(serverID string, payload []byte, err error, snapshot *AgentTagsSnapshot, enclaveSession bool) {
	logConnLogging.Printf("Inbound RPC response: serverID=%s, payloadBytes=%d, hasError=%v, enclave=%v", serverID, len(payload), err != nil, enclaveSession)
	agentSecrecy, agentIntegrity := snapshotTags(snapshot)
	logger.LogRPCResponseForSession(logger.RPCDirectionInbound, serverID, payload, err, agentSecrecy, agentIntegrity, enclaveSession)
}

// logInboundRPCResponseFromResult attempts to marshal a response payload for logging,
// silently ignores marshal failures, logs the inbound response, and returns the
// original result and error unchanged.
func logInboundRPCResponseFromResult(serverID string, result *Response, err error, snapshot *AgentTagsSnapshot, enclaveSession bool) (*Response, error) {
	var responsePayload []byte
	if result != nil {
		responsePayload, _ = json.Marshal(result)
	}
	logInboundRPCResponse(serverID, responsePayload, err, snapshot, enclaveSession)
	return result, err
}
