package auth

import "github.com/github/gh-aw-mcpg/internal/sanitize"

// ParseAuthHeader parses the Authorization header and extracts the API key and agent ID.
// Per MCP spec 7.1, the Authorization header should contain the API key directly
// without any Bearer prefix or other scheme.
//
// This function is retained for legacy parsing tests, not production authentication.
// It parses the value but does not validate credentials; production session
// handling uses ExtractSessionID, which has different whitespace semantics.
//
// For backward compatibility, this function also supports:
//   - "Bearer <token>" format (uses token as both API key and agent ID)
//   - "Agent <agent-id>" format (extracts agent ID)
//
// Returns:
//   - apiKey: The extracted API key
//   - agentID: The extracted agent/session identifier
//   - error: ErrMissingAuthHeader if header is empty, nil otherwise
func ParseAuthHeader(authHeader string) (apiKey string, agentID string, error error) {
	logAuth.Printf("Parsing auth header: sanitized=%s, length=%d", sanitize.RedactSecret(authHeader), len(authHeader))

	if authHeader == "" {
		logAuth.Print("Auth header missing, returning error")
		return "", "", ErrMissingAuthHeader
	}

	if scheme, value, matched := stripAuthScheme(authHeader); matched {
		logAuth.Printf("Detected %s format", scheme)
		return value, value, nil
	}

	// Per MCP spec 7.1: Authorization header contains API key directly
	// Use the entire header value as both API key and agent/session ID
	logAuth.Print("Using plain agent ID format (MCP spec 7.1)")
	return authHeader, authHeader, nil
}

func ValidateAgentID(provided, expected string) bool {
	logAuth.Printf("Validating agent ID: expected_configured=%t", expected != "")
	if expected == "" {
		logAuth.Print("No agent ID configured, authentication disabled")
		return true
	}
	matches := provided == expected
	logAuth.Printf("Agent ID validation result: matches=%t", matches)
	return matches
}
