// Package tracing provides OpenTelemetry OTLP trace export for the MCP Gateway.
// This file holds canary tests for go.opentelemetry.io/otel* upgrades. The gateway
// implements sdktrace.SpanExporter itself (fanout.go) and relies on the SDK tracer
// provider flushing buffered spans on Shutdown and recording panics. These semantics
// must be verified whenever the otel module family is bumped in go.mod.
package tracing

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/github/gh-aw-mcpg/internal/config"
)

// TestSpanExporterInterfaceCanary is a canary test for otel SDK upgrades.
//
// fanoutExporter (fanout.go) hand-implements sdktrace.SpanExporter so that spans can
// be fanned out to multiple OTLP backends. If the SDK adds, removes, or reshapes a
// method on that interface, the gateway's fan-out exporter would either stop
// compiling or silently lose behaviour behind a new default method.
//
// Upgrade gate: this canary and TestTracerProviderShutdownFlushesCanary must both
// pass before accepting a go.opentelemetry.io/otel* upgrade, alongside the semconv
// lockstep check in TestSchemaURL_MatchesPinnedSemconvVersion (semconv_test.go).
func TestSpanExporterInterfaceCanary(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	exporterType := reflect.TypeOf((*sdktrace.SpanExporter)(nil)).Elem()
	require.Equal(reflect.Interface, exporterType.Kind())

	// Method set must stay exactly ExportSpans + Shutdown (alphabetical order).
	wantSignatures := map[string]string{
		"ExportSpans": "func(context.Context, []trace.ReadOnlySpan) error",
		"Shutdown":    "func(context.Context) error",
	}
	assert.Len(wantSignatures, exporterType.NumMethod(),
		"sdktrace.SpanExporter method set changed; review fanoutExporter in fanout.go")

	for i := range exporterType.NumMethod() {
		method := exporterType.Method(i)
		want, ok := wantSignatures[method.Name]
		assert.True(ok, "unexpected SpanExporter method %q; review fanoutExporter in fanout.go", method.Name)
		if ok {
			assert.Equal(want, method.Type.String(),
				"SpanExporter.%s signature changed; review fanoutExporter in fanout.go", method.Name)
		}
	}

	// The gateway's own exporter must still satisfy the interface.
	var _ sdktrace.SpanExporter = (*fanoutExporter)(nil)
}

// TestTracerProviderShutdownFlushesCanary is a canary test for otel SDK upgrades.
//
// Provider.Shutdown (provider.go) calls only sdktrace.TracerProvider.Shutdown and
// relies on it flushing spans still buffered in the batch span processor; the
// gateway never calls ForceFlush separately. It also relies on Shutdown being safe
// to call more than once (the CLI defers a shutdown that may race an explicit one).
//
// If the SDK stops flushing on Shutdown, buffered gateway spans would be dropped at
// exit without any error surfacing.
func TestTracerProviderShutdownFlushesCanary(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	// Record span names eagerly: the batch span processor reuses (and clears) the
	// slice it hands to the exporter, and tracetest.InMemoryExporter discards its
	// recorded spans on Shutdown, so neither can be inspected after Shutdown.
	exporter := &nameRecordingExporter{}
	tp := sdktrace.NewTracerProvider(
		// A long batch timeout ensures the span is only exported because of Shutdown.
		sdktrace.WithBatcher(exporter, sdktrace.WithBatchTimeout(time.Hour)),
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
	)

	_, span := tp.Tracer(instrumentationName).Start(context.Background(), "canary-span")
	span.End()
	assert.Empty(exporter.names(), "span should still be buffered before Shutdown")

	require.NoError(tp.Shutdown(context.Background()),
		"TracerProvider.Shutdown should succeed")
	assert.Equal([]string{"canary-span"}, exporter.names(),
		"TracerProvider.Shutdown must flush buffered spans; review Provider.Shutdown in provider.go")

	// Shutdown must remain idempotent for the gateway's deferred shutdown path.
	assert.NoError(tp.Shutdown(context.Background()),
		"repeated TracerProvider.Shutdown must not error")
}

// TestTracerProviderPanicRecordingCanary verifies that the gateway retains the
// SDK's default exception recording when span.End is deferred during a panic.
func TestTracerProviderPanicRecordingCanary(t *testing.T) {
	t.Setenv("GH_AW_OTLP_ENDPOINTS", "")
	previousProvider := otel.GetTracerProvider()
	previousPropagator := otel.GetTextMapPropagator()
	previousHandler := otel.GetErrorHandler()
	t.Cleanup(func() {
		otel.SetTracerProvider(previousProvider)
		otel.SetTextMapPropagator(previousPropagator)
		otel.SetErrorHandler(previousHandler)
	})

	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(collector.Close)

	sampleRate := 1.0
	provider, err := InitProvider(context.Background(), &config.TracingConfig{
		Endpoint:   collector.URL,
		SampleRate: &sampleRate,
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		assert.NoError(t, provider.Shutdown(ctx))
	})
	recorder := tracetest.NewSpanRecorder()
	provider.sdk.RegisterSpanProcessor(recorder)

	panicErr := errors.New("canary panic")
	require.PanicsWithValue(t, panicErr, func() {
		_, span := provider.Tracer().Start(context.Background(), "panic-canary")
		defer span.End()
		panic(panicErr)
	}, "the SDK must record, not swallow, the panic")

	spans := recorder.Ended()
	require.Len(t, spans, 1, "the panicking span must still end")
	events := spans[0].Events()
	require.Len(t, events, 1, "review InitProvider if SDK panic recording changes")
	assert.Equal(t, "exception", events[0].Name)
	attrs := make(map[string]string)
	for _, attr := range events[0].Attributes {
		attrs[string(attr.Key)] = attr.Value.AsString()
	}
	assert.Equal(t, "*errors.errorString", attrs["exception.type"])
	assert.Equal(t, panicErr.Error(), attrs["exception.message"])
}

// nameRecordingExporter is a SpanExporter that records exported span names.
type nameRecordingExporter struct {
	mu        sync.Mutex
	spanNames []string
}

func (e *nameRecordingExporter) ExportSpans(_ context.Context, spans []sdktrace.ReadOnlySpan) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, span := range spans {
		e.spanNames = append(e.spanNames, span.Name())
	}
	return nil
}

func (e *nameRecordingExporter) Shutdown(context.Context) error { return nil }

// names returns a copy of the recorded span names.
func (e *nameRecordingExporter) names() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.spanNames...)
}
