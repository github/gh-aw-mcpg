package acs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInspectWithCredentialsDoesNotAlterCommitmentOrClient(t *testing.T) {
	mock := newMockGuardian(t, nil)
	cfg := testConfig(t, mock.server.URL)
	cfg.IncludePayloads = true
	client, err := NewClient(cfg)
	require.NoError(t, err)
	inv, err := client.NewInvocation("backend", "tool", nil)
	require.NoError(t, err)
	_, err = inv.Authorize(context.Background())
	require.NoError(t, err)
	secret := "dynamic-unrecognizable-credential"
	otherSecret := "another-unrecognizable-credential"
	result := map[string]any{"content": "prefix " + secret + " " + otherSecret}
	raw := mustJSON(t, result)
	_, err = inv.InspectWithCredentials(context.Background(), result, secret, otherSecret)
	require.NoError(t, err)
	require.NoError(t, inv.Close(context.Background()))
	requests := mock.snapshot()
	require.Len(t, requests, 5)
	payload := requests[3].Params.Payload
	assert.NotContains(t, string(mustJSON(t, payload)), secret)
	assert.NotContains(t, string(mustJSON(t, payload)), otherSecret)
	hash := sha256.Sum256(raw)
	assert.Equal(t, hex.EncodeToString(hash[:]), payload["mcp_gateway"].(map[string]any)["payload_digest"])
	assert.Equal(t, "prefix "+secret+" "+otherSecret, result["content"])
	assert.NotContains(t, client.credentials, secret)
	assert.NotContains(t, client.credentials, otherSecret)
}

func TestInspectionRecursiveRedaction(t *testing.T) {
	client := (&Client{}).WithCredentials("literal-secret")
	raw := []byte(`{"normal":{"message":"hello","password":"quoted \"secret\" and more","prİvate_key":"unknown-value","auth":{"nested":["short",42,true]}},"text":"{\"token\":\"s\",\"data\":[{\"password\":\"quoted \\\"secret\\\"\"},\"literal-secret\"]}","prose":"result: {\"password\":\"quoted \\\"secret\\\" and more\"}","array":[1,false,null]}`)
	value, err := client.inspectionValue(raw)
	require.NoError(t, err)
	fields := value.(map[string]any)
	normal := fields["normal"].(map[string]any)
	assert.Equal(t, "hello", normal["message"])
	assert.Equal(t, "[REDACTED]", normal["password"])
	assert.Equal(t, "[REDACTED]", normal["prİvate_key"])
	assert.Equal(t, []any{"[REDACTED]", "[REDACTED]", "[REDACTED]"}, normal["auth"].(map[string]any)["nested"])
	var nested map[string]any
	require.NoError(t, json.Unmarshal([]byte(fields["text"].(string)), &nested))
	assert.Equal(t, "[REDACTED]", nested["token"])
	assert.Equal(t, "[REDACTED]", nested["data"].([]any)[0].(map[string]any)["password"])
	assert.Equal(t, "[REDACTED]", nested["data"].([]any)[1])
	assert.Equal(t, "[REDACTED]", fields["prose"])
	assert.Equal(t, []any{json.Number("1"), false, nil}, fields["array"])
}

func TestInspectionRedactionFailsClosed(t *testing.T) {
	client := (&Client{}).WithCredentials("secret-one", "secret-two")
	var nested any = "leaf"
	for range 66 {
		nested = map[string]any{"nested": nested}
	}
	deep, err := json.Marshal(nested)
	require.NoError(t, err)
	for _, raw := range []string{
		`{"text":"{\"password\":\"private"}`,
		`{"text":"{\"password\":\"a\",\"password\":\"b\"}"}`,
		`{"secret-one":1,"secret-two":2}`,
		`{"text":"{\"secret-one\":1,\"secret-two\":2}"}`,
		string(deep),
	} {
		t.Run(raw[:min(len(raw), 30)], func(t *testing.T) {
			_, err := client.inspectionValue([]byte(raw))
			assert.ErrorIs(t, err, ErrArguments)
		})
	}
}

func TestInspectionFreeTextAndJSONLikeStrings(t *testing.T) {
	client := &Client{}
	for _, tt := range []struct {
		name string
		text string
		want string
		fail bool
	}{
		{"ordinary prose", "A result with [brackets]", "A result with [brackets]", false},
		{"quoted prose", `"hello" said the user`, `"hello" said the user`, false},
		{"leading bracket prose", "[note] ordinary text", "", true},
		{"leading brace prose", "{not JSON} ordinary text", "", true},
		{"valid array", `[1,{"password":"short"},false]`, `[1,{"password":"[REDACTED]"},false]`, false},
		{"valid object", `{"password":"short","data":1}`, `{"data":1,"password":"[REDACTED]"}`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			raw, err := json.Marshal(map[string]string{"text": tt.text})
			require.NoError(t, err)
			value, err := client.inspectionValue(raw)
			if tt.fail {
				require.ErrorIs(t, err, ErrArguments)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, value.(map[string]any)["text"])
		})
	}
}

func TestRedactionFailureStopsInspection(t *testing.T) {
	mock := newMockGuardian(t, nil)
	cfg := testConfig(t, mock.server.URL)
	cfg.IncludePayloads = true
	client, err := NewClient(cfg)
	require.NoError(t, err)
	inv, err := client.NewInvocation("backend", "tool", map[string]any{"text": `{"password":"unfinished`})
	require.NoError(t, err)
	_, err = inv.Authorize(context.Background())
	require.ErrorIs(t, err, ErrArguments)
	assert.Len(t, mock.snapshot(), 2)
	_, err = inv.Inspect(context.Background(), nil)
	require.ErrorIs(t, err, ErrState)
	require.NoError(t, inv.Close(context.Background()))
	for _, request := range mock.snapshot() {
		assert.NotContains(t, string(mustJSON(t, request.Params.Payload)), "unfinished")
		assert.NotEqual(t, requestMethod, request.Method)
	}
	inv, err = client.NewInvocation("backend", "tool", map[string]any{})
	require.NoError(t, err)
	_, err = inv.Authorize(context.Background())
	require.NoError(t, err)
	before := len(mock.snapshot())
	_, err = inv.Inspect(context.Background(), map[string]any{"text": `{"password":"unfinished`})
	require.ErrorIs(t, err, ErrArguments)
	assert.Len(t, mock.snapshot(), before)
	require.NoError(t, inv.Close(context.Background()))
}

func TestMissingRequiredNegotiatedHook(t *testing.T) {
	for _, methods := range [][]string{{resultMethod}, {requestMethod}} {
		mock := newMockGuardian(t, func(request recordedRequest, response map[string]any, key []byte) []byte {
			if request.Method == helloMethod {
				response["result"].(map[string]any)["methods_evaluated"] = methods
			}
			return independentlySign(response, "result", key)
		})
		inv, err := testClient(t, mock.server.URL).NewInvocation("backend", "tool", nil)
		require.NoError(t, err)
		_, err = inv.Authorize(context.Background())
		require.ErrorIs(t, err, ErrUnsupported)
		require.NoError(t, inv.Close(context.Background()))
		assert.Len(t, mock.snapshot(), 1)
	}
}

func TestNegotiatedOptionalLifecycleHooks(t *testing.T) {
	for _, hooks := range [][]string{
		{requestMethod, resultMethod}, {startMethod, requestMethod, resultMethod},
		{requestMethod, resultMethod, endMethod}, {startMethod, requestMethod, resultMethod, endMethod},
	} {
		t.Run(strings.Join(hooks, ","), func(t *testing.T) {
			mock := newMockGuardian(t, func(request recordedRequest, response map[string]any, key []byte) []byte {
				if request.Method == helloMethod {
					response["result"].(map[string]any)["methods_evaluated"] = hooks
				}
				return independentlySign(response, "result", key)
			})
			inv, err := testClient(t, mock.server.URL).NewInvocation("backend", "tool", nil)
			require.NoError(t, err)
			_, err = inv.Authorize(context.Background())
			require.NoError(t, err)
			_, err = inv.Inspect(context.Background(), nil)
			require.NoError(t, err)
			require.NoError(t, inv.Close(context.Background()))
			methods := []string{helloMethod}
			methods = append(methods, hooks...)
			var actual []string
			for _, request := range mock.snapshot() {
				actual = append(actual, request.Method)
			}
			assert.Equal(t, methods, actual)
		})
	}
}

func TestConfigErrorsAreSpecificAndSafe(t *testing.T) {
	cfg := testConfig(t, "http://127.0.0.1:1")
	cfg.KeyID = "sensitive-config-value"
	cfg.Endpoint = "https://sensitive-config-value@example.com"
	_, err := NewClient(cfg)
	require.ErrorIs(t, err, ErrConfig)
	assert.Contains(t, err.Error(), "guardian.endpoint")
	assert.NotContains(t, err.Error(), "sensitive-config-value")
	assert.Equal(t, "configuration_invalid", ErrorCode(err))
	cfg.Endpoint = "http://127.0.0.1:1"
	t.Setenv(cfg.SecretEnv, "bad-secret-value")
	_, err = NewClient(cfg)
	require.ErrorIs(t, err, ErrConfig)
	assert.Contains(t, err.Error(), "guardian.secretEnv")
	assert.NotContains(t, err.Error(), "bad-secret-value")
}

func TestInspectionCopyShapes(t *testing.T) {
	client := &Client{}
	for _, tt := range []struct {
		name    string
		raw     string
		want    map[string]any
		wantErr bool
	}{
		{"null becomes empty object", `null`, map[string]any{}, false},
		{"object is preserved", `{"a":"b"}`, map[string]any{"a": "b"}, false},
		{"array is rejected", `[1,2]`, nil, true},
		{"scalar is rejected", `"text"`, nil, true},
		{"invalid JSON is rejected", `{"a":`, nil, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := client.inspectionCopy([]byte(tt.raw))
			if tt.wantErr {
				require.ErrorIs(t, err, ErrArguments)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestInspectionRedactsSecretLikeTextAndKeys(t *testing.T) {
	client := &Client{}
	githubToken := "ghp_" + strings.Repeat("a", 36)
	value, err := client.inspectionValue(mustJSON(t, map[string]any{
		"note":      "token=" + strings.Repeat("x", 12),
		"clean":     "plain text",
		githubToken: "value",
	}))
	require.NoError(t, err)
	fields := value.(map[string]any)
	assert.Equal(t, "[REDACTED]", fields["note"])
	assert.Equal(t, "plain text", fields["clean"])
	assert.Equal(t, "value", fields["[REDACTED]"])
	assert.NotContains(t, fields, githubToken)

	colliding := mustJSON(t, map[string]any{
		"ghp_" + strings.Repeat("a", 36): 1,
		"ghp_" + strings.Repeat("b", 36): 2,
	})
	_, err = client.inspectionValue(colliding)
	require.ErrorIs(t, err, ErrArguments)
}
