package logger

import (
	"encoding/json"
	"time"

	"github.com/github/gh-aw-mcpg/internal/sanitize"
	"github.com/github/gh-aw-mcpg/internal/util"
)

// GuardianEvent records local enforcement, not ACS Trace semantic conventions.
// It deliberately excludes payloads, credentials, and Guardian reasoning.
type GuardianEvent struct {
	Timestamp         string   `json:"timestamp"`
	Event             string   `json:"event"`
	Schema            string   `json:"_schema"`
	SessionID         string   `json:"session_id"`
	InvocationID      string   `json:"invocation_id"`
	GuardianSessionID string   `json:"guardian_session_id,omitempty"`
	RequestID         string   `json:"request_id,omitempty"`
	ServerID          string   `json:"server_id"`
	ToolName          string   `json:"tool_name"`
	Hook              string   `json:"hook"`
	Disposition       string   `json:"disposition,omitempty"`
	PolicyIDs         []string `json:"policy_ids,omitempty"`
	LatencyMS         int64    `json:"latency_ms"`
	Failure           string   `json:"failure,omitempty"`
	Outcome           string   `json:"outcome"`
}

// LogGuardianEvent writes metadata-only authorization events to existing sinks.
func LogGuardianEvent(entry GuardianEvent) {
	entry.Timestamp = time.Now().UTC().Format(jsonTimestampLayout)
	entry.Event = "guardian_enforcement"
	entry.Schema = "guardian-enforcement/v1"
	entry.SessionID = util.HashIdentifierForLog(entry.SessionID)
	entry.ServerID = sanitize.SanitizeString(entry.ServerID)
	entry.ToolName = sanitize.SanitizeString(entry.ToolName)
	// Policy identifiers are Guardian-controlled and can contain sensitive values.
	// Hash rather than log them, preserving correlation without trusting their text.
	policies := make([]string, len(entry.PolicyIDs))
	for i, policy := range entry.PolicyIDs {
		policies[i] = util.HashIdentifierForLog(policy)
	}
	entry.PolicyIDs = policies
	b, _ := json.Marshal(entry)
	LogInfo("guardian", "%s", b)
	withGlobalLogger(&globalJSONLMu, &globalJSONLLogger, func(logger *JSONLLogger) {
		_ = logger.logEntry(entry)
	})
}
