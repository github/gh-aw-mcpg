package tracing

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/github/gh-aw-mcpg/internal/httputil"
)

// mockFlusher implements http.ResponseWriter and http.Flusher so we can verify
// that Unwrap gives callers transparent access to the underlying writer's optional
// interfaces.
type mockFlusher struct {
	httptest.ResponseRecorder
	flushed bool
}

func (m *mockFlusher) Flush() { m.flushed = true }

func TestStatusResponseWriter_WriteHeader(t *testing.T) {
	rec := httptest.NewRecorder()
	srw := &statusResponseWriter{BaseResponseWriter: httputil.BaseResponseWriter{ResponseWriter: rec}}

	srw.WriteHeader(http.StatusCreated)

	assert.Equal(t, http.StatusCreated, srw.StatusCode)
	assert.Equal(t, http.StatusCreated, rec.Code)
}

func TestStatusResponseWriter_Write_SetsImplicit200(t *testing.T) {
	rec := httptest.NewRecorder()
	srw := &statusResponseWriter{BaseResponseWriter: httputil.BaseResponseWriter{ResponseWriter: rec}}

	// StatusCode starts at zero – Write should set it to 200 implicitly.
	n, err := srw.Write([]byte("hello"))
	require.NoError(t, err)
	assert.Equal(t, 5, n)
	assert.Equal(t, http.StatusOK, srw.StatusCode)
}

func TestStatusResponseWriter_Write_PreservesExplicitStatus(t *testing.T) {
	rec := httptest.NewRecorder()
	srw := &statusResponseWriter{BaseResponseWriter: httputil.BaseResponseWriter{ResponseWriter: rec}}

	srw.WriteHeader(http.StatusAccepted)

	_, err := srw.Write([]byte("body"))
	require.NoError(t, err)
	// StatusCode was already set via WriteHeader; Write must not overwrite it.
	assert.Equal(t, http.StatusAccepted, srw.StatusCode)
	assert.Equal(t, http.StatusAccepted, rec.Code)
}

func TestStatusResponseWriter_Unwrap_ReturnsUnderlying(t *testing.T) {
	rec := httptest.NewRecorder()
	srw := &statusResponseWriter{BaseResponseWriter: httputil.BaseResponseWriter{ResponseWriter: rec}}

	underlying := srw.Unwrap()
	assert.Same(t, rec, underlying, "Unwrap should return the wrapped ResponseWriter")
}

// TestWrapHTTPHandler_PatternMethodMismatch_OmitsRouteAttribute verifies that
// WrapHTTPHandler omits http.route when r.Pattern contains a method prefix that
// doesn't match r.Method.
func TestWrapHTTPHandler_PatternMethodMismatch_OmitsRouteAttribute(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(sdktrace.NewSimpleSpanProcessor(exporter)),
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
	)
	previousProvider := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		otel.SetTracerProvider(previousProvider)
		require.NoError(t, tp.Shutdown(context.Background()))
	})

	// Build a request whose Pattern method differs from its actual Method.
	// In normal mux routing this cannot happen, but direct manipulation lets us
	// verify that WrapHTTPHandler handles it gracefully.
	req := httptest.NewRequest("GET", "/some/path", nil)
	req.Pattern = "POST /some/path" // method in pattern != request method

	rr := httptest.NewRecorder()
	var capturedRoute string
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Record the Pattern so the test can confirm we reached the inner handler.
		capturedRoute = r.Pattern
		w.WriteHeader(http.StatusOK)
	})

	// No panics, no mismatched route attribute.
	require.NotPanics(t, func() {
		WrapHTTPHandler(inner, "test.route.mismatch").ServeHTTP(rr, req)
	})
	assert.Equal(t, http.StatusOK, rr.Code)
	assert.Equal(t, "POST /some/path", capturedRoute, "inner handler should receive the original request unchanged")

	spans := exporter.GetSpans()
	require.Len(t, spans, 1, "expected exactly one span")

	var foundMethod, foundPath, foundRoute bool
	for _, attr := range spans[0].Attributes {
		switch attr.Key {
		case HTTPRequestMethodKey:
			foundMethod = true
			assert.Equal(t, http.MethodGet, attr.Value.AsString())
		case URLPathKey:
			foundPath = true
			assert.Equal(t, "/some/path", attr.Value.AsString())
		case HTTPRouteKey:
			foundRoute = true
		}

	}
	assert.True(t, foundMethod, "http.request.method attribute must be present on the span")
	assert.True(t, foundPath, "url.path attribute must be present on the span")
	assert.False(t, foundRoute, "http.route attribute must be omitted when the pattern method mismatches the request method")
}

func TestWrapHTTPHandlerWithoutPath_OmitsPathAndRouteAttributes(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(sdktrace.NewSimpleSpanProcessor(exporter)),
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
	)
	previousProvider := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		otel.SetTracerProvider(previousProvider)
		require.NoError(t, tp.Shutdown(context.Background()))
	})

	req := httptest.NewRequest(http.MethodGet, "/repos/private/hidden/issues", nil)
	req.Pattern = "GET /repos/{owner}/{repo}/issues"
	recorder := httptest.NewRecorder()
	WrapHTTPHandlerWithoutPath(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), "test.redacted").ServeHTTP(recorder, req)

	spans := exporter.GetSpans()
	require.Len(t, spans, 1)
	for _, attr := range spans[0].Attributes {
		assert.NotEqual(t, URLPathKey, attr.Key)
		assert.NotEqual(t, HTTPRouteKey, attr.Key)
	}
}

func TestWrapHTTPHandler_DiscoveryFallbackMarking(t *testing.T) {
	tests := []struct {
		name            string
		status          int
		markFallback    bool
		wantFallbackSet bool
		wantErrorStatus bool
	}{
		{
			name:            "marked 400 sets discovery fallback and no error status",
			status:          http.StatusBadRequest,
			markFallback:    true,
			wantFallbackSet: true,
			wantErrorStatus: false,
		},
		{
			name:            "unmarked 400 is recorded as an error",
			status:          http.StatusBadRequest,
			markFallback:    false,
			wantFallbackSet: false,
			wantErrorStatus: true,
		},
		{
			name:            "marked non-400 is still recorded as an error",
			status:          http.StatusInternalServerError,
			markFallback:    true,
			wantFallbackSet: false,
			wantErrorStatus: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			exporter := tracetest.NewInMemoryExporter()
			tp := sdktrace.NewTracerProvider(
				sdktrace.WithSpanProcessor(sdktrace.NewSimpleSpanProcessor(exporter)),
				sdktrace.WithSampler(sdktrace.AlwaysSample()),
			)
			previousProvider := otel.GetTracerProvider()
			otel.SetTracerProvider(tp)
			t.Cleanup(func() {
				otel.SetTracerProvider(previousProvider)
				require.NoError(t, tp.Shutdown(context.Background()))
			})

			inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tt.markFallback {
					MarkDiscoveryFallback(w)
				}
				w.WriteHeader(tt.status)
			})

			rr := httptest.NewRecorder()
			WrapHTTPHandler(inner, "test.discovery").ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/mcp", nil))
			require.Equal(t, tt.status, rr.Code)

			spans := exporter.GetSpans()
			require.Len(t, spans, 1, "expected exactly one span")
			span := spans[0]

			assert.Equal(t, tt.wantFallbackSet, hasBoolAttr(span.Attributes, "mcp.discovery.fallback"),
				"mcp.discovery.fallback attribute presence mismatch")
			if tt.wantErrorStatus {
				assert.Equal(t, codes.Error, span.Status.Code)
			} else {
				assert.NotEqual(t, codes.Error, span.Status.Code)
			}
		})
	}
}

func hasBoolAttr(attrs []attribute.KeyValue, key string) bool {
	for _, attr := range attrs {
		if string(attr.Key) == key && attr.Value.AsBool() {
			return true
		}
	}
	return false
}

func TestStatusResponseWriter_Unwrap_ExposesOptionalInterfaces(t *testing.T) {
	mf := &mockFlusher{ResponseRecorder: *httptest.NewRecorder()}
	srw := &statusResponseWriter{BaseResponseWriter: httputil.BaseResponseWriter{ResponseWriter: mf}}

	// http.ResponseController uses Unwrap to discover optional interfaces like Flusher.
	rc := http.NewResponseController(srw)
	err := rc.Flush()
	require.NoError(t, err, "Flush via ResponseController should succeed when underlying writer is a Flusher")
	assert.True(t, mf.flushed, "underlying Flusher should have been called through Unwrap")
}
