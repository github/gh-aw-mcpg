package acs

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/gowebpki/jcs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNormativeHKDFVector(t *testing.T) {
	secret := make([]byte, 32)
	for index := range secret {
		secret[index] = byte(index)
	}
	key, err := sessionKey(secret, "6b1f2c9e-4d7a-4e3b-8a51-9c0d2e7f1a36")
	require.NoError(t, err)
	assert.Equal(t, "80f0dc8c611279bfc2af2d5f374c5cb685888192ce1af5c3e0673d8fa748e8a4", hex.EncodeToString(key))
	uppercase, err := sessionKey(secret, "6B1F2C9E-4D7A-4E3B-8A51-9C0D2E7F1A36")
	require.NoError(t, err)
	assert.NotEqual(t, key, uppercase, "session_id info is not normalized")
	urn, err := sessionKey(secret, "urn:uuid:6b1f2c9e-4d7a-4e3b-8a51-9c0d2e7f1a36")
	require.NoError(t, err)
	assert.NotEqual(t, key, urn)
}

// Facts from the Apache-2.0 reference fixture at
// https://github.com/GenAI-Security-Project/agent-control-standard/blob/6017441c2b5e6247f5f53f51bf641dd4a8b80c22/reference-implementations/agt-go/internal/envelope/testdata/vectors.json:
// independent reference signatures detect a wrong HKDF info/salt, partial
// signing input, or a different canonical form.
func TestPinnedReferenceRequestAndResponseVectors(t *testing.T) {
	secret, err := hex.DecodeString("000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f")
	require.NoError(t, err)
	key, err := sessionKey(secret, "5c3f1b8e-9a0d-4c2e-8f4b-2d6a7e9c1b30")
	require.NoError(t, err)
	assert.Equal(t, "4e86230ba407bc623132e84189722dc2b4ab73f217ff67e0492c82fdf0d66309", hex.EncodeToString(key))
	request := []byte(`{
		"jsonrpc":"2.0","method":"steps/toolCallRequest",
		"id":"8d0b6b0e-4d6b-4f7a-9d1c-1f1c7f0e2a10",
		"params":{"acs_version":"0.1.0","request_id":"8d0b6b0e-4d6b-4f7a-9d1c-1f1c7f0e2a10",
		"timestamp":"2026-09-19T10:00:00Z",
		"metadata":{"agent_id":"agent","session_id":"5c3f1b8e-9a0d-4c2e-8f4b-2d6a7e9c1b30"},
		"payload":{"tool":{"name":"Bash"},"arguments":{"command":{"value":"echo rm -rf /"}},"raw_command":"echo rm -rf /"},
		"signature":{"algorithm":"HMAC-SHA256","value":"yJ3BXf/Hfc3jSnSMgOoNVGQ+5LKBKakvctDwE52lrM0=","key_id":"k1"}}}`)
	require.NoError(t, verifyEnvelope(request, "params", "k1", key))
	input, err := signingInput(request, "params")
	require.NoError(t, err)
	//nolint:testifylint // Canonical signing input must match byte-for-byte, not merely as JSON.
	assert.Equal(t, `{"id":"8d0b6b0e-4d6b-4f7a-9d1c-1f1c7f0e2a10","jsonrpc":"2.0","method":"steps/toolCallRequest","params":{"acs_version":"0.1.0","metadata":{"agent_id":"agent","session_id":"5c3f1b8e-9a0d-4c2e-8f4b-2d6a7e9c1b30"},"payload":{"arguments":{"command":{"value":"echo rm -rf /"}},"raw_command":"echo rm -rf /","tool":{"name":"Bash"}},"request_id":"8d0b6b0e-4d6b-4f7a-9d1c-1f1c7f0e2a10","timestamp":"2026-09-19T10:00:00Z"}}`, string(input))
	response := []byte(`{
		"jsonrpc":"2.0","id":"8d0b6b0e-4d6b-4f7a-9d1c-1f1c7f0e2a10",
		"result":{"type":"final","acs_version":"0.1.0",
		"request_id":"8d0b6b0e-4d6b-4f7a-9d1c-1f1c7f0e2a10","decision":"deny","reasoning":"blocked",
		"reason_codes":["destructive_shell_command_blocked"],
		"chain_hash":"14e6d50a913e8295606bc0d86ee9cde870040e0e0a319b13ae15836128d0d111",
		"signature":{"algorithm":"HMAC-SHA256","value":"Shh4i+RWlfCNfAoFlE7gp5QUoyCI8jz3HMKHzH/2gG0=","key_id":"k1"}}}`)
	require.NoError(t, verifyEnvelope(response, "result", "k1", key))
	input, err = signingInput(response, "result")
	require.NoError(t, err)
	//nolint:testifylint // Canonical signing input must match byte-for-byte, not merely as JSON.
	assert.Equal(t, `{"id":"8d0b6b0e-4d6b-4f7a-9d1c-1f1c7f0e2a10","jsonrpc":"2.0","result":{"acs_version":"0.1.0","chain_hash":"14e6d50a913e8295606bc0d86ee9cde870040e0e0a319b13ae15836128d0d111","decision":"deny","reason_codes":["destructive_shell_command_blocked"],"reasoning":"blocked","request_id":"8d0b6b0e-4d6b-4f7a-9d1c-1f1c7f0e2a10","type":"final"}}`, string(input))
	for _, altered := range []struct{ original, replacement string }{
		{"steps/toolCallRequest", "steps/toolCallResult"},
		{"2026-09-19T10:00:00Z", "2026-09-19T10:00:01Z"},
		{"5c3f1b8e-9a0d-4c2e-8f4b-2d6a7e9c1b30", "5c3f1b8e-9a0d-4c2e-8f4b-2d6a7e9c1b31"},
		{"echo rm -rf /", "echo allowed"},
	} {
		tampered := []byte(strings.ReplaceAll(string(request), altered.original, altered.replacement))
		assert.ErrorIs(t, verifyEnvelope(tampered, "params", "k1", key), ErrSignature)
	}
}

func TestJCSDelegatesRFC8785NumbersAndUTF16Ordering(t *testing.T) {
	for _, tt := range []struct{ name, input, expected string }{
		{"numbers", `{"n":[333333333.33333329,1E30,4.50,2e-3,0.000000000000000000000000001,-0,1e20,1e-6]}`,
			`{"n":[333333333.3333333,1e+30,4.5,0.002,1e-27,0,100000000000000000000,0.000001]}`},
		{"UTF16", "{\"דּ\":7,\"😀\":6,\"€\":5,\"ö\":4,\"\u0080\":3,\"1\":2,\"\\r\":1}",
			"{\"\\r\":1,\"1\":2,\"\u0080\":3,\"ö\":4,\"€\":5,\"😀\":6,\"דּ\":7}"},
		{"escaping", `{"s":"<>&\u2028\u2029\/\u000f"}`, "{\"s\":\"<>&\u2028\u2029/\\u000f\"}"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			result, err := jcs.Transform([]byte(tt.input))
			require.NoError(t, err)
			assert.Equal(t, tt.expected, string(result))
		})
	}
	for _, invalid := range []string{
		`{"n":1e400}`, `{"x":"\ud800"}`, `{"x":"\udc00"}`,
		`{"x":1,"\u0078":1}`, `{} true`,
	} {
		_, err := strictObject([]byte(invalid))
		assert.ErrorIs(t, err, ErrProtocol)
	}
}

func TestSignatureMustCoverUnknownFields(t *testing.T) {
	key := make([]byte, 32)
	raw := independentlySign(map[string]any{
		"jsonrpc": "2.0", "id": "id",
		"result":     map[string]any{"decision": "allow", "unknown": map[string]any{"n": 1}},
		"future_top": "signed",
	}, "result", key)
	require.NoError(t, verifyEnvelope(raw, "result", "test-key", key))
	var envelope map[string]any
	require.NoError(t, json.Unmarshal(raw, &envelope))
	envelope["future_top"] = "modified"
	require.ErrorIs(t, verifyEnvelope(mustJSON(t, envelope), "result", "test-key", key), ErrSignature)
	envelope["future_top"] = "signed"
	envelope["result"].(map[string]any)["unknown"].(map[string]any)["n"] = 2
	require.ErrorIs(t, verifyEnvelope(mustJSON(t, envelope), "result", "test-key", key), ErrSignature)
	require.ErrorIs(t, verifyEnvelope(raw, "result", "another-key", key), ErrSignature)
	assert.ErrorIs(t, verifyEnvelope(raw, "result", "test-key", []byte("another-session-key")), ErrSignature)
}

func TestMACBase64IsStandardAndPadded(t *testing.T) {
	key := make([]byte, 32)
	raw, err := signEnvelope(map[string]any{
		"jsonrpc": "2.0", "id": "id", "result": map[string]any{"decision": "allow"},
	}, "result", "test-key", key)
	require.NoError(t, err)
	fields, err := strictObject(raw)
	require.NoError(t, err)
	body, err := strictObject(fields["result"])
	require.NoError(t, err)
	sig, err := strictObject(body["signature"])
	require.NoError(t, err)
	value, ok := stringField(sig, "value")
	require.True(t, ok)
	assert.Len(t, value, 44)
	assert.True(t, strings.HasSuffix(value, "="))
	decoded, err := base64.StdEncoding.Strict().DecodeString(value)
	require.NoError(t, err)
	assert.Len(t, decoded, 32)
}

func TestSigningRejectsMalformedEnvelopes(t *testing.T) {
	key := make([]byte, 32)
	tests := []struct {
		name      string
		envelope  map[string]any
		container string
		wantErr   error
	}{
		{
			name:      "missing container is not an object",
			envelope:  map[string]any{"jsonrpc": "2.0", "id": "id"},
			container: "result",
			wantErr:   ErrProtocol,
		},
		{
			name:      "container that is not an object",
			envelope:  map[string]any{"jsonrpc": "2.0", "id": "id", "result": "allow"},
			container: "result",
			wantErr:   ErrProtocol,
		},
		{
			name:      "container with non-object body",
			envelope:  map[string]any{"jsonrpc": "2.0", "id": "id", "result": []any{1}},
			container: "result",
			wantErr:   ErrProtocol,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw := mustJSON(t, tt.envelope)
			_, err := signingInput(raw, tt.container)
			require.ErrorIs(t, err, tt.wantErr)
			_, err = signEnvelope(tt.envelope, tt.container, "test-key", key)
			assert.ErrorIs(t, err, tt.wantErr)
		})
	}
}

func TestStringsFieldRejectsMissingAndMalformedValues(t *testing.T) {
	for _, tt := range []struct {
		name   string
		object map[string]json.RawMessage
		ok     bool
		want   []string
	}{
		{name: "missing key", object: map[string]json.RawMessage{}, ok: false},
		{name: "null array", object: map[string]json.RawMessage{"v": []byte("null")}, ok: false},
		{name: "non-array", object: map[string]json.RawMessage{"v": []byte(`"a"`)}, ok: false},
		{name: "non-string element", object: map[string]json.RawMessage{"v": []byte(`["a",1]`)}, ok: false},
		{name: "null element", object: map[string]json.RawMessage{"v": []byte(`["a",null]`)}, ok: false},
		{name: "empty array", object: map[string]json.RawMessage{"v": []byte(`[]`)}, ok: true, want: []string{}},
		{name: "strings", object: map[string]json.RawMessage{"v": []byte(`["a","b"]`)}, ok: true, want: []string{"a", "b"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := stringsField(tt.object, "v")
			assert.Equal(t, tt.ok, ok)
			if tt.ok {
				assert.Equal(t, tt.want, got)
			}
		})
	}
}

func TestValidHashRequiresLowercaseSHA256Hex(t *testing.T) {
	valid := strings.Repeat("ab0", 21) + "a"
	require.Len(t, valid, 64)
	assert.True(t, validHash(valid))
	for _, invalid := range []string{
		"",
		strings.Repeat("a", 63),
		strings.Repeat("a", 65),
		strings.ToUpper(valid),
		valid[:63] + "g",
		valid[:63] + "-",
	} {
		assert.False(t, validHash(invalid), "hash %q", invalid)
	}
}

func TestIntegerValueRejectsNonIntegers(t *testing.T) {
	for _, tt := range []struct {
		name string
		raw  string
		ok   bool
		want int64
	}{
		{name: "integer", raw: "42", ok: true, want: 42},
		{name: "negative", raw: "-7", ok: true, want: -7},
		{name: "invalid json", raw: "{", ok: false},
		{name: "null", raw: "null", ok: false},
		{name: "fraction", raw: "1.5", ok: false},
		{name: "string", raw: `"42"`, ok: false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := integerValue([]byte(tt.raw))
			assert.Equal(t, tt.ok, ok)
			if tt.ok {
				assert.Equal(t, tt.want, got)
			}
		})
	}
}

func TestTransportErrorClassifiesTimeouts(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	live := context.Background()

	require.ErrorIs(t, transportError(canceled, errors.New("socket reset")), ErrTimeout)
	require.ErrorIs(t, transportError(live, context.DeadlineExceeded), ErrTimeout)
	require.ErrorIs(t, transportError(live, context.Canceled), ErrTimeout)
	require.ErrorIs(t, transportError(live, &net.OpError{Op: "read", Err: timeoutErr{}}), ErrTimeout)
	require.ErrorIs(t, transportError(live, errors.New("connection refused")), ErrTransport)
}

type timeoutErr struct{}

func (timeoutErr) Error() string { return "i/o timeout" }
func (timeoutErr) Timeout() bool { return true }

func TestIntegerSchemaUsesCanonicalNumericValue(t *testing.T) {
	for _, raw := range []string{"10000", "10000.0", "1e4"} {
		timeout, err := boundedTimeout([]byte(raw))
		require.NoError(t, err)
		assert.EqualValues(t, 10000000000, timeout)
	}
	for _, raw := range []string{"null", "0", "1.5", "1e100", `"10000"`} {
		_, err := boundedTimeout([]byte(raw))
		assert.ErrorIs(t, err, ErrProtocol)
	}
}
