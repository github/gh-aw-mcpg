package acs

import (
	"bytes"
	"context"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/github/gh-aw-mcpg/internal/config"
)

func BenchmarkInvocationRoundTrips(b *testing.B) {
	for _, inspect := range []bool{false, true} {
		for _, include := range []bool{false, true} {
			name := "metadata_only"
			if include {
				name = "sanitized_payloads"
			}
			roundTrips := 4
			if inspect {
				roundTrips = 5
				name += "/5_round_trips"
			} else {
				name += "/4_round_trips"
			}
			b.Run(name, func(b *testing.B) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					raw, err := io.ReadAll(r.Body)
					if err != nil {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					var request recordedRequest
					decoder := json.NewDecoder(bytes.NewReader(raw))
					decoder.UseNumber()
					if err := decoder.Decode(&request); err != nil {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					key, err := hkdf.Key(sha256.New, testSecret, nil, request.Params.Metadata["session_id"].(string), 32)
					if err != nil || !independentlyVerify(raw, "params", key) {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					result := map[string]any{
						"type": "final", "acs_version": ProtocolVersion,
						"request_id": request.ID, "decision": "allow",
					}
					if request.Method == helloMethod {
						result = map[string]any{
							"negotiated_version": ProtocolVersion, "selected_transport": "http",
							"signature_algorithms_supported": []string{"HMAC-SHA256"},
							"methods_evaluated":              []string{startMethod, requestMethod, resultMethod, endMethod},
							"timeout_config":                 map[string]any{"default_ms": 10000},
						}
					}
					raw = independentlySign(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": result}, "result", key)
					_, _ = w.Write(raw)
				}))
				b.Cleanup(server.Close)
				b.Setenv("ACS_CLIENT_BENCH_SECRET", base64.StdEncoding.EncodeToString(testSecret))
				client, err := NewClient(&config.GuardianConfig{
					Endpoint: server.URL, SecretEnv: "ACS_CLIENT_BENCH_SECRET", KeyID: "test-key",
					InspectResults: &inspect, IncludePayloads: include,
				})
				if err != nil {
					b.Fatal(err)
				}
				b.Cleanup(client.CloseIdleConnections)
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					invocation, err := client.NewInvocation("backend", "lookup", map[string]any{"query": "inspect this"})
					if err != nil {
						b.Fatal(err)
					}
					if _, err := invocation.Authorize(context.Background()); err != nil {
						b.Fatal(err)
					}
					if inspect {
						if _, err := invocation.Inspect(context.Background(), map[string]any{"content": "final filtered output"}); err != nil {
							b.Fatal(err)
						}
					}
					if err := invocation.Close(context.Background()); err != nil {
						b.Fatal(err)
					}
				}
				b.ReportMetric(float64(roundTrips), "round_trips/op")
			})
		}
	}
}
