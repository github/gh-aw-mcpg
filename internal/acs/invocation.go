package acs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/github/gh-aw-mcpg/internal/logger"
	"github.com/github/gh-aw-mcpg/internal/sanitize"
	"github.com/gowebpki/jcs"
)

var logInvocation = logger.ForFile()

type invocationState uint8

const (
	stateCreated invocationState = iota
	stateAuthorizing
	stateAuthorized
	stateInspecting
	stateInspected
	stateFailed
	stateClosed
)

// Invocation is a single tool authorization/result-inspection lifecycle.
// Calls on one invocation are serialized; decisions cannot be reused.
type Invocation struct {
	client    *Client
	serverID  string
	toolName  string
	args      json.RawMessage
	sessionID string
	id        string
	key       []byte

	mu             sync.Mutex
	state          invocationState
	started        bool
	chainHash      string
	defaultTimeout time.Duration
	methodTimeouts map[string]time.Duration
	methods        map[string]bool
}

// ID returns the UUID of the tool authorization request.
func (i *Invocation) ID() string { return i.id }

// SessionID returns the independent, cryptographically random session UUID.
func (i *Invocation) SessionID() string { return i.sessionID }

// Arguments returns a fresh copy of the frozen original arguments. Mutating it
// cannot change either the authorization commitment or later execution copies.
func (i *Invocation) Arguments() any { return json.RawMessage(bytes.Clone(i.args)) }

// Authorize negotiates a signed session, starts it, and requests a verdict
// before backend execution. Every failure leaves the invocation unusable.
func (i *Invocation) Authorize(ctx context.Context) (Decision, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.state != stateCreated {
		logInvocation.Printf("Authorize rejected: id=%s, invalid state=%d", i.id, i.state)
		return Decision{}, ErrState
	}
	logInvocation.Printf("Authorizing tool call: id=%s, server=%s, tool=%s", i.id, i.serverID, i.toolName)
	i.state = stateAuthorizing
	if err := i.hello(ctx); err != nil {
		logInvocation.Printf("Session negotiation failed: id=%s, code=%s", i.id, ErrorCode(err))
		i.state = stateFailed
		return Decision{}, err
	}
	i.started = true
	if i.methods[startMethod] {
		startID, err := newUUID()
		if err != nil {
			i.state = stateFailed
			return Decision{}, ErrState
		}
		decision, err := i.decide(ctx, startMethod, startID, map[string]any{
			"policy_mode": "strict", "platform_context": map[string]any{"gateway": agentID},
		})
		if err != nil {
			i.state = stateFailed
			return decision, err
		}
	}
	arguments := map[string]any{}
	if i.client.includePayloads {
		inspected, err := i.client.inspectionCopy(i.args)
		if err != nil {
			i.state = stateFailed
			return Decision{}, err
		}
		for name, value := range inspected {
			arguments[name] = map[string]any{"value": value}
		}
	}
	decision, err := i.decide(ctx, requestMethod, i.id, map[string]any{
		"tool": i.tool(), "arguments": arguments, "operation": operation,
		"mcp_gateway": i.commitment(i.args),
	})
	if err != nil {
		logInvocation.Printf("Authorization request failed: id=%s, code=%s", i.id, ErrorCode(err))
		i.state = stateFailed
		return decision, err
	}
	logInvocation.Printf("Authorization decision: id=%s, disposition=%s", i.id, decision.Disposition)
	i.state = stateAuthorized
	return decision, nil
}

// Inspect gates the final already-DIFC-filtered SDK result before it is exposed
// to the agent. Disabled inspection does not emit a result hook.
func (i *Invocation) Inspect(ctx context.Context, result any) (Decision, error) {
	return i.InspectWithCredentials(ctx, result)
}

// InspectWithCredentials additionally redacts newly discovered credentials from
// the inspection copy without changing the client or the result commitment.
func (i *Invocation) InspectWithCredentials(ctx context.Context, result any, values ...string) (Decision, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.state != stateAuthorized {
		logInvocation.Printf("Inspect rejected: id=%s, invalid state=%d", i.id, i.state)
		return Decision{}, ErrState
	}
	i.state = stateInspecting
	if !i.client.inspectResults {
		logInvocation.Printf("Result inspection disabled, skipping: id=%s", i.id)
		i.state = stateInspected
		return Decision{Disposition: "allow"}, nil
	}
	raw, err := json.Marshal(result)
	if err != nil {
		i.state = stateFailed
		return Decision{}, ErrArguments
	}
	commitment := i.commitment(raw)
	var output any = map[string]any{"mcp_gateway": commitment}
	if i.client.includePayloads {
		output, err = i.client.WithCredentials(values...).inspectionValue(raw)
		if err != nil {
			i.state = stateFailed
			return Decision{}, err
		}
	}
	exitStatus := "success"
	// SDK CallToolResult uses the JSON spelling isError.
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) == nil {
		var failed bool
		if json.Unmarshal(fields["isError"], &failed) == nil && failed {
			exitStatus = "failure"
		}
	}
	id, err := newUUID()
	if err != nil {
		i.state = stateFailed
		return Decision{}, ErrState
	}
	decision, err := i.decide(ctx, resultMethod, id, map[string]any{
		"tool": i.tool(), "operation": operation, "request_id_ref": i.id,
		"exit_status": exitStatus, "outputs": []any{map[string]any{"value": output}},
		"mcp_gateway": commitment,
	})
	if err != nil {
		logInvocation.Printf("Result inspection failed: id=%s, code=%s", i.id, ErrorCode(err))
		i.state = stateFailed
		return decision, err
	}
	logInvocation.Printf("Result inspection decision: id=%s, disposition=%s, exitStatus=%s", i.id, decision.Disposition, exitStatus)
	i.state = stateInspected
	return decision, nil
}

// Close attempts a bounded, audit-only sessionEnd when negotiated.
// The caller must use an independent cleanup context if execution was cancelled.
// A closure failure cannot change an authorization or release a denied result.
func (i *Invocation) Close(ctx context.Context) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.state == stateClosed {
		return nil
	}
	previousState := i.state
	i.state = stateClosed
	if !i.started || !i.methods[endMethod] {
		logInvocation.Printf("Closing invocation without sessionEnd: id=%s, started=%t", i.id, i.started)
		return nil
	}
	logInvocation.Printf("Closing invocation: id=%s, previousState=%d", i.id, previousState)
	id, err := newUUID()
	if err != nil {
		return ErrState
	}
	reason := "completed"
	if previousState == stateFailed {
		reason = "error"
	}
	payload := map[string]any{"reason": reason}
	if i.chainHash != "" {
		payload["final_chain_hash"] = i.chainHash
	}
	_, err = i.decide(ctx, endMethod, id, payload)
	return err
}

func (i *Invocation) tool() map[string]any {
	return map[string]any{
		"name":     i.client.scrubString(i.toolName),
		"provider": i.client.scrubString(i.serverID),
	}
}

func (i *Invocation) commitment(raw []byte) map[string]any {
	hash := sha256.New()
	_, _ = hash.Write([]byte("mcp-gateway/acs/operation/v1"))
	for _, part := range [][]byte{[]byte(i.serverID), []byte(i.toolName), []byte(operation), i.args} {
		var length [8]byte
		binary.BigEndian.PutUint64(length[:], uint64(len(part)))
		_, _ = hash.Write(length[:])
		_, _ = hash.Write(part)
	}
	payloadHash := sha256.Sum256(raw)
	return map[string]any{
		"operation_digest":   hex.EncodeToString(hash.Sum(nil)),
		"payload_digest":     hex.EncodeToString(payloadHash[:]),
		"payload_size_bytes": len(raw),
		"payloads_included":  i.client.includePayloads,
	}
}

func (c *Client) scrubString(value string) string {
	for _, credential := range c.credentials {
		value = strings.ReplaceAll(value, credential, "[REDACTED]")
	}
	return value
}

func (c *Client) inspectionCopy(raw []byte) (map[string]any, error) {
	value, err := c.inspectionValue(raw)
	if err != nil {
		return nil, err
	}
	fields, ok := value.(map[string]any)
	if value == nil {
		return map[string]any{}, nil
	}
	if !ok {
		return nil, ErrArguments
	}
	return fields, nil
}

func (c *Client) inspectionValue(raw []byte) (any, error) {
	if _, err := jcs.Transform(raw); err != nil {
		return nil, ErrArguments
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return nil, ErrArguments
	}
	return c.scrubValue(value, false, 0)
}

func sensitiveField(name string) bool {
	switch strings.ToLower(name) {
	case "token", "password", "passwd", "pwd", "apikey", "api_key", "api-key",
		"secret", "client_secret", "api_secret", "authorization", "auth", "key",
		"private_key", "public_key", "credentials", "credential", "access_token",
		"refresh_token", "bearer_token":
		return true
	}
	return false
}

func (c *Client) scrubValue(value any, sensitive bool, depth int) (any, error) {
	if depth > 64 {
		return nil, ErrArguments
	}
	switch typed := value.(type) {
	case string:
		if sensitive {
			return "[REDACTED]", nil
		}
		trimmed := strings.TrimSpace(typed)
		if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") ||
			(strings.HasPrefix(trimmed, `"`) && json.Valid([]byte(trimmed))) {
			if _, err := jcs.Transform([]byte(trimmed)); err != nil {
				return nil, ErrArguments
			}
			var nested any
			decoder := json.NewDecoder(strings.NewReader(trimmed))
			decoder.UseNumber()
			if err := decoder.Decode(&nested); err != nil {
				return nil, ErrArguments
			}
			nested, err := c.scrubValue(nested, false, depth+1)
			if err != nil {
				return nil, err
			}
			raw, err := json.Marshal(nested)
			if err != nil {
				return nil, ErrArguments
			}
			return string(raw), nil
		}
		// Embedded or escaped JSON in prose cannot be reliably sanitized by the
		// log sanitizer's regexes, particularly when values contain quotes.
		if strings.ContainsAny(typed, "{[") && strings.Contains(typed, `"`) {
			return "[REDACTED]", nil
		}
		return c.scrubText(typed), nil
	case json.Number:
		if sensitive || c.scrubString(sanitize.SanitizeString(string(typed))) != string(typed) {
			return "[REDACTED]", nil
		}
	case bool:
		if sensitive {
			return "[REDACTED]", nil
		}
	case []any:
		for index, item := range typed {
			scrubbed, err := c.scrubValue(item, sensitive, depth+1)
			if err != nil {
				return nil, err
			}
			typed[index] = scrubbed
		}
	case map[string]any:
		scrubbed := make(map[string]any, len(typed))
		for name, item := range typed {
			key := c.scrubText(name)
			if _, exists := scrubbed[key]; exists {
				return nil, ErrArguments
			}
			child, err := c.scrubValue(item, sensitive || sensitiveField(name), depth+1)
			if err != nil {
				return nil, err
			}
			scrubbed[key] = child
		}
		return scrubbed, nil
	}
	return value, nil
}

func (c *Client) scrubText(value string) string {
	value = c.scrubString(value)
	if sanitize.SanitizeString(value) != value {
		return "[REDACTED]"
	}
	return value
}
