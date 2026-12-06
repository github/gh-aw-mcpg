package logger

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/github/gh-aw-mcpg/internal/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLogGuardianEvent_MetadataOnly(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, InitJSONLLogger(dir, "rpc-messages.jsonl"))
	t.Cleanup(func() { _ = CloseAllLoggers() })

	entry := GuardianEvent{
		SessionID:         "private-agent-authentication",
		InvocationID:      "invocation",
		GuardianSessionID: "guardian-session",
		RequestID:         "request",
		ServerID:          "github",
		ToolName:          "issue_read",
		Hook:              "steps/toolCallRequest",
		Disposition:       "deny",
		PolicyIDs:         []string{"private-policy-authentication"},
		LatencyMS:         5,
		Outcome:           "blocked",
	}
	LogGuardianEvent(entry)
	CloseAllLoggers()
	data, err := os.ReadFile(filepath.Join(dir, "rpc-messages.jsonl"))
	require.NoError(t, err)
	var logged GuardianEvent
	require.NoError(t, json.Unmarshal(data, &logged))
	assert.Equal(t, "guardian_enforcement", logged.Event)
	assert.Equal(t, "guardian-enforcement/v1", logged.Schema)
	assert.NotEmpty(t, logged.Timestamp)
	assert.Equal(t, util.HashIdentifierForLog(entry.SessionID), logged.SessionID)
	assert.Equal(t, []string{util.HashIdentifierForLog(entry.PolicyIDs[0])}, logged.PolicyIDs)
	assert.Equal(t, entry.InvocationID, logged.InvocationID)
	assert.Equal(t, entry.RequestID, logged.RequestID)
	assert.Equal(t, entry.GuardianSessionID, logged.GuardianSessionID)
	assert.Equal(t, entry.ServerID, logged.ServerID)
	assert.Equal(t, entry.ToolName, logged.ToolName)
	assert.Equal(t, entry.Outcome, logged.Outcome)
	assert.Equal(t, entry.Disposition, logged.Disposition)
	assert.Equal(t, entry.LatencyMS, logged.LatencyMS)
	assert.NotContains(t, string(data), entry.SessionID)
	assert.NotContains(t, string(data), entry.PolicyIDs[0])
}
