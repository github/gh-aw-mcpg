package acs

import (
	"bytes"
	"context"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/github/gh-aw-mcpg/internal/auth"
	"github.com/github/gh-aw-mcpg/internal/httputil"
	"github.com/github/gh-aw-mcpg/internal/logger"
	"github.com/gowebpki/jcs"
)

var logWire = logger.ForFile()

func sessionKey(secret []byte, sessionID string) ([]byte, error) {
	return hkdf.Key(sha256.New, secret, nil, sessionID, sha256.Size)
}

type signature struct {
	Algorithm string `json:"algorithm"`
	KeyID     string `json:"key_id"`
	Value     string `json:"value"`
}

// Validate before using encoding/json: it otherwise accepts duplicate members,
// replaces malformed Unicode, and case-folds struct field names.
func strictObject(raw []byte) (map[string]json.RawMessage, error) {
	if _, err := jcs.Transform(raw); err != nil {
		return nil, ErrProtocol
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return nil, ErrProtocol
	}
	return object, nil
}

func signingInput(raw []byte, container string) ([]byte, error) {
	envelope, err := strictObject(raw)
	if err != nil {
		return nil, err
	}
	body, err := strictObject(envelope[container])
	if err != nil {
		return nil, err
	}
	delete(body, "signature")
	envelope[container], err = json.Marshal(body)
	if err != nil {
		return nil, ErrProtocol
	}
	unsigned, err := json.Marshal(envelope)
	if err != nil {
		return nil, ErrProtocol
	}
	input, err := jcs.Transform(unsigned)
	if err != nil {
		return nil, ErrProtocol
	}
	return input, nil
}

func signEnvelope(envelope map[string]any, container, keyID string, key []byte) ([]byte, error) {
	raw, err := json.Marshal(envelope)
	if err != nil {
		return nil, ErrProtocol
	}
	input, err := signingInput(raw, container)
	if err != nil {
		return nil, err
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(input)
	body, ok := envelope[container].(map[string]any)
	if !ok {
		return nil, ErrProtocol
	}
	body["signature"] = signature{
		Algorithm: "HMAC-SHA256", KeyID: keyID,
		Value: base64.StdEncoding.EncodeToString(mac.Sum(nil)),
	}
	raw, err = json.Marshal(envelope)
	if err != nil {
		return nil, ErrProtocol
	}
	return raw, nil
}

func verifyEnvelope(raw []byte, container, keyID string, key []byte) error {
	envelope, err := strictObject(raw)
	if err != nil {
		return err
	}
	body, err := strictObject(envelope[container])
	if err != nil {
		return err
	}
	fields, err := strictObject(body["signature"])
	if err != nil {
		return ErrSignature
	}
	algorithm, ok := stringField(fields, "algorithm")
	id, validID := stringField(fields, "key_id")
	value, validValue := stringField(fields, "value")
	if !ok || algorithm != "HMAC-SHA256" || !validID || id != keyID || !validValue {
		return ErrSignature
	}
	got, err := base64.StdEncoding.Strict().DecodeString(value)
	if err != nil || len(got) != sha256.Size || base64.StdEncoding.EncodeToString(got) != value {
		return ErrSignature
	}
	input, err := signingInput(raw, container)
	if err != nil {
		return err
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(input)
	if !hmac.Equal(got, mac.Sum(nil)) {
		return ErrSignature
	}
	return nil
}

func stringField(object map[string]json.RawMessage, name string) (string, bool) {
	raw, exists := object[name]
	if !exists || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return "", false
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", false
	}
	return value, true
}

func stringsField(object map[string]json.RawMessage, name string) ([]string, bool) {
	raw, exists := object[name]
	if !exists {
		return nil, false
	}
	var values []json.RawMessage
	if err := json.Unmarshal(raw, &values); err != nil || values == nil {
		return nil, false
	}
	strings := make([]string, 0, len(values))
	for _, value := range values {
		text, ok := stringField(map[string]json.RawMessage{"value": value}, "value")
		if !ok {
			return nil, false
		}
		strings = append(strings, text)
	}
	return strings, true
}

func (i *Invocation) exchange(ctx context.Context, method, id string, payload map[string]any) (map[string]json.RawMessage, error) {
	timeout := i.client.timeout
	if i.defaultTimeout > 0 {
		timeout = min(timeout, i.defaultTimeout)
		if perMethod, ok := i.methodTimeouts[method]; ok {
			timeout = min(i.client.timeout, perMethod)
		}
	}
	logWire.Printf("ACS exchange: method=%s, id=%s, timeout=%s", method, id, timeout)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	nonce := make([]byte, 32)
	if _, err := rand.Read(nonce); err != nil {
		return nil, ErrState
	}
	metadata := map[string]any{"agent_id": agentID, "session_id": i.sessionID}
	if i.chainHash != "" {
		metadata["session_state"] = map[string]any{"chain_hash": i.chainHash}
	}
	envelope := map[string]any{
		"jsonrpc": "2.0", "method": method, "id": id,
		"params": map[string]any{
			"acs_version": ProtocolVersion, "request_id": id,
			"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
			"nonce":     base64.StdEncoding.EncodeToString(nonce),
			"metadata":  metadata, "payload": payload,
		},
	}
	raw, err := signEnvelope(envelope, "params", i.client.keyID, i.key)
	if err != nil {
		logWire.Printf("ACS request signing failed: method=%s", method)
		return nil, err
	}
	if len(raw) > maxEnvelopeBytes {
		logWire.Printf("ACS request envelope too large: method=%s, size=%d, max=%d", method, len(raw), maxEnvelopeBytes)
		return nil, ErrSize
	}
	u, err := url.Parse(i.client.endpoint)
	if err != nil || !safeEndpoint(u) || u.Scheme != i.client.scheme {
		return nil, ErrConfig
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, i.client.endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, ErrConfig
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	if i.client.token != "" {
		request.Header.Set("Authorization", auth.BearerPrefix+i.client.token)
	}
	response, err := i.client.http.Do(request)
	if err != nil {
		return nil, transportError(ctx, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		logWire.Printf("ACS exchange rejected: method=%s, status=%d", method, response.StatusCode)
		return nil, ErrTransport
	}
	if response.ContentLength > maxEnvelopeBytes {
		return nil, ErrSize
	}
	raw, err = httputil.ReadLimitedBody(response.Body, maxEnvelopeBytes)
	if errors.Is(err, httputil.ErrBodyTooLarge) {
		return nil, ErrSize
	}
	if err != nil {
		return nil, transportError(ctx, err)
	}
	// A response completing after the budget never authorizes a tool.
	if ctx.Err() != nil {
		return nil, ErrTimeout
	}
	body, err := strictObject(raw)
	if err != nil {
		return nil, err
	}
	rpcVersion, ok := stringField(body, "jsonrpc")
	responseID, idOK := stringField(body, "id")
	if !ok || rpcVersion != "2.0" || !idOK || responseID != id {
		return nil, ErrProtocol
	}
	_, resultPresent := body["result"]
	_, errorPresent := body["error"]
	if resultPresent == errorPresent {
		logWire.Printf("ACS response must contain exactly one of result or error: method=%s, result=%t, error=%t", method, resultPresent, errorPresent)
		return nil, ErrProtocol
	}
	container := "result"
	if errorPresent {
		container = "error"
	}
	if err := verifyEnvelope(raw, container, i.client.keyID, i.key); err != nil {
		return nil, err
	}
	result, err := strictObject(body[container])
	if err != nil {
		return nil, err
	}
	if errorPresent {
		if _, ok := integerValue(result["code"]); !ok {
			return nil, ErrProtocol
		}
		if _, ok := stringField(result, "message"); !ok {
			return nil, ErrProtocol
		}
		logWire.Printf("ACS remote returned error response: method=%s", method)
		return nil, ErrRemote
	}
	if ctx.Err() != nil {
		return nil, ErrTimeout
	}
	return result, nil
}

func transportError(ctx context.Context, err error) error {
	if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return ErrTimeout
	}
	var timeout interface{ Timeout() bool }
	if errors.As(err, &timeout) && timeout.Timeout() {
		return ErrTimeout
	}
	return ErrTransport
}

func (i *Invocation) hello(ctx context.Context) error {
	id, err := newUUID()
	if err != nil {
		return ErrState
	}
	methods := []string{startMethod, requestMethod, endMethod}
	if i.client.inspectResults {
		methods = []string{startMethod, requestMethod, resultMethod, endMethod}
	}
	auth := "HMAC-SHA256"
	if i.client.token != "" {
		auth = "bearer+HMAC-SHA256"
	}
	result, err := i.exchange(ctx, helloMethod, id, map[string]any{
		"acs_versions_supported": []string{ProtocolVersion},
		"methods_implemented":    methods, "transports_supported": []string{i.client.scheme},
		"provenance_producer": "none", "profiles_supported": []string{},
		"wrapped_protocols": []any{}, "max_payload_size_bytes": maxEnvelopeBytes,
		"supported_dispositions": []string{"allow", "deny"},
		"modify_capable":         false, "approver_capable": false,
		"on_decision_failure":            "deny",
		"signature_algorithms_supported": []string{"HMAC-SHA256"},
		"authentication_mechanism":       auth,
	})
	if err != nil {
		return err
	}
	version, versionOK := stringField(result, "negotiated_version")
	transport, transportOK := stringField(result, "selected_transport")
	evaluated, methodsOK := stringsField(result, "methods_evaluated")
	algorithms, algorithmsOK := stringsField(result, "signature_algorithms_supported")
	if !versionOK || !transportOK || !methodsOK || !algorithmsOK {
		return ErrProtocol
	}
	if version != ProtocolVersion || transport != i.client.scheme ||
		!slices.Contains(algorithms, "HMAC-SHA256") {
		return ErrUnsupported
	}
	required := []string{requestMethod}
	if i.client.inspectResults {
		required = append(required, resultMethod)
	}
	for _, method := range required {
		if !slices.Contains(evaluated, method) {
			return ErrUnsupported
		}
	}
	if _, hasDecision := result["decision"]; hasDecision {
		return ErrProtocol
	}
	if raw, exists := result["policy_requires_provenance"]; exists {
		var required *bool
		if err := json.Unmarshal(raw, &required); err != nil || required == nil {
			return ErrProtocol
		}
		if *required {
			return ErrUnsupported
		}
	}
	if _, exists := result["profiles_accepted"]; exists {
		profiles, ok := stringsField(result, "profiles_accepted")
		if !ok {
			return ErrProtocol
		}
		if len(profiles) != 0 {
			return ErrUnsupported
		}
	}
	if raw, exists := result["on_decision_failure"]; exists {
		posture, ok := stringField(map[string]json.RawMessage{"posture": raw}, "posture")
		if !ok || (posture != "deny" && posture != "proceed") {
			return ErrProtocol
		}
		// "proceed" can never relax this client's deployment-owned deny posture.
	}
	if raw, exists := result["skew_window_ms"]; exists {
		value, ok := integerValue(raw)
		if !ok || value < 0 {
			return ErrProtocol
		}
	}
	timeouts, err := strictObject(result["timeout_config"])
	if err != nil {
		return ErrProtocol
	}
	timeout, err := boundedTimeout(timeouts["default_ms"])
	if err != nil {
		return err
	}
	perMethod := make(map[string]time.Duration)
	if raw, exists := timeouts["per_method_ms"]; exists {
		values, err := strictObject(raw)
		if err != nil {
			return err
		}
		for name, raw := range values {
			value, err := boundedTimeout(raw)
			if err != nil {
				return err
			}
			perMethod[name] = value
		}
	}
	i.defaultTimeout, i.methodTimeouts = timeout, perMethod
	logWire.Printf("ACS hello negotiated: version=%s, methods=%q, defaultTimeout=%s, perMethodTimeouts=%d", version, evaluated, timeout, len(perMethod))
	i.methods = make(map[string]bool, len(evaluated))
	for _, method := range evaluated {
		i.methods[method] = true
	}
	return nil
}

func boundedTimeout(raw []byte) (time.Duration, error) {
	value, ok := integerValue(raw)
	if !ok || value < 1 || value > maxTimeoutMS {
		return 0, ErrProtocol
	}
	return time.Duration(value) * time.Millisecond, nil
}

func integerValue(raw []byte) (int64, bool) {
	// JSON Schema's integer accepts 10000.0 and 1e4, not just integer lexical
	// tokens. JCS normalizes those without introducing a second number format.
	canonical, err := jcs.Transform(raw)
	if err != nil {
		return 0, false
	}
	var value *int64
	if err := json.Unmarshal(canonical, &value); err != nil || value == nil {
		return 0, false
	}
	return *value, true
}

func (i *Invocation) decide(ctx context.Context, method, id string, payload map[string]any) (Decision, error) {
	result, err := i.exchange(ctx, method, id, payload)
	if err != nil {
		return Decision{}, err
	}
	kind, typeOK := stringField(result, "type")
	version, versionOK := stringField(result, "acs_version")
	requestID, requestOK := stringField(result, "request_id")
	disposition, decisionOK := stringField(result, "decision")
	if !typeOK || kind != "final" || !versionOK || version != ProtocolVersion ||
		!requestOK || requestID != id || !decisionOK {
		return Decision{}, ErrProtocol
	}
	decision := Decision{Disposition: disposition}
	switch disposition {
	case "allow", "deny", "ask", "defer", "modify":
	default:
		return Decision{}, ErrProtocol
	}
	if _, exists := result["negotiated_version"]; exists {
		return decision, ErrProtocol
	}
	if disposition != "allow" {
		if _, ok := stringField(result, "reasoning"); !ok {
			return decision, ErrProtocol
		}
	}
	if _, exists := result["chain_hash"]; exists {
		hash, ok := stringField(result, "chain_hash")
		if !ok || !validHash(hash) {
			return decision, ErrProtocol
		}
		decision.ChainHash = hash
	}
	if raw, exists := result["policy_references"]; exists {
		var refs []map[string]json.RawMessage
		if err := json.Unmarshal(raw, &refs); err != nil || refs == nil {
			return decision, ErrProtocol
		}
		for _, ref := range refs {
			if ref == nil {
				return decision, ErrProtocol
			}
			if _, exists := ref["policy_id"]; exists {
				id, ok := stringField(ref, "policy_id")
				if !ok || id == "" {
					return decision, ErrProtocol
				}
				decision.PolicyIDs = append(decision.PolicyIDs, i.client.scrubString(id))
			}
		}
	}
	if decision.ChainHash != "" {
		i.chainHash = decision.ChainHash
	}
	logWire.Printf("ACS decision: method=%s, id=%s, disposition=%s, policyRefs=%d", method, id, disposition, len(decision.PolicyIDs))
	switch disposition {
	case "allow":
		return decision, nil
	case "deny":
		return decision, ErrDenied
	default:
		return decision, ErrUnsupported
	}
}

func validHash(value string) bool {
	if len(value) != sha256.Size*2 {
		return false
	}
	for _, c := range value {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
