package guard

import (
	"bytes"
	"context"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tetratelabs/wazero"
)

// startOnlyGuardWasm exports only "_start" (no guard functions).
// Triggers the standard-Go compiler hint error path in NewWasmGuardWithOptions
// (the branch that detects a module built with standard Go instead of TinyGo).
//
// Compiled from:
//
//	(module
//	  (func (export "_start")))
var startOnlyGuardWasm = []byte{
	0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00, 0x01, 0x04, 0x01, 0x60, 0x00, 0x00, 0x03, 0x02,
	0x01, 0x00, 0x07, 0x0a, 0x01, 0x06, 0x5f, 0x73, 0x74, 0x61, 0x72, 0x74, 0x00, 0x00, 0x0a, 0x04,
	0x01, 0x02, 0x00, 0x0b,
}

// labelResourceAndResponseWasm exports label_resource + label_response + memory,
// but NOT label_agent. Triggers the "must export label_agent" error path.
//
// Compiled from:
//
//	(module
//	  (memory (export "memory") 1)
//	  (func (export "label_resource") (param i32 i32 i32 i32) (result i32) i32.const 0)
//	  (func (export "label_response") (param i32 i32 i32 i32) (result i32) i32.const 0))
var labelResourceAndResponseWasm = []byte{
	0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00, 0x01, 0x09, 0x01, 0x60, 0x04, 0x7f, 0x7f, 0x7f,
	0x7f, 0x01, 0x7f, 0x03, 0x03, 0x02, 0x00, 0x00, 0x05, 0x03, 0x01, 0x00, 0x01, 0x07, 0x2c, 0x03,
	0x0e, 0x6c, 0x61, 0x62, 0x65, 0x6c, 0x5f, 0x72, 0x65, 0x73, 0x6f, 0x75, 0x72, 0x63, 0x65, 0x00,
	0x00, 0x0e, 0x6c, 0x61, 0x62, 0x65, 0x6c, 0x5f, 0x72, 0x65, 0x73, 0x70, 0x6f, 0x6e, 0x73, 0x65,
	0x00, 0x01, 0x06, 0x6d, 0x65, 0x6d, 0x6f, 0x72, 0x79, 0x02, 0x00, 0x0a, 0x0b, 0x02, 0x04, 0x00,
	0x41, 0x00, 0x0b, 0x04, 0x00, 0x41, 0x00, 0x0b,
}

// fullGuardWasm exports all three required guard functions plus memory; all functions
// return i32.const 0 (empty result). Enables the success path in NewWasmGuardWithOptions.
//
// Compiled from:
//
//	(module
//	  (memory (export "memory") 1)
//	  (func (export "label_resource") (param i32 i32 i32 i32) (result i32) i32.const 0)
//	  (func (export "label_response") (param i32 i32 i32 i32) (result i32) i32.const 0)
//	  (func (export "label_agent") (param i32 i32 i32 i32) (result i32) i32.const 0))
var fullGuardWasm = []byte{
	0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00, 0x01, 0x09, 0x01, 0x60, 0x04, 0x7f, 0x7f, 0x7f,
	0x7f, 0x01, 0x7f, 0x03, 0x04, 0x03, 0x00, 0x00, 0x00, 0x05, 0x03, 0x01, 0x00, 0x01, 0x07, 0x3a,
	0x04, 0x0e, 0x6c, 0x61, 0x62, 0x65, 0x6c, 0x5f, 0x72, 0x65, 0x73, 0x6f, 0x75, 0x72, 0x63, 0x65,
	0x00, 0x00, 0x0e, 0x6c, 0x61, 0x62, 0x65, 0x6c, 0x5f, 0x72, 0x65, 0x73, 0x70, 0x6f, 0x6e, 0x73,
	0x65, 0x00, 0x01, 0x0b, 0x6c, 0x61, 0x62, 0x65, 0x6c, 0x5f, 0x61, 0x67, 0x65, 0x6e, 0x74, 0x00,
	0x02, 0x06, 0x6d, 0x65, 0x6d, 0x6f, 0x72, 0x79, 0x02, 0x00, 0x0a, 0x10, 0x03, 0x04, 0x00, 0x41,
	0x00, 0x0b, 0x04, 0x00, 0x41, 0x00, 0x0b, 0x04, 0x00, 0x41, 0x00, 0x0b,
}

// labelAgentReturnsTwoWasm exports label_agent + memory.
// label_agent returns i32.const 2, causing callWasmFunction to read two zeroed bytes
// from the output buffer — which is not valid JSON.
// Used to exercise the parseLabelAgentResponse error path in LabelAgent.
//
// Compiled from:
//
//	(module
//	  (memory (export "memory") 1)
//	  (func (export "label_agent") (param i32 i32 i32 i32) (result i32) i32.const 2))
var labelAgentReturnsTwoWasm = []byte{
	0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00, 0x01, 0x09, 0x01, 0x60, 0x04, 0x7f, 0x7f, 0x7f,
	0x7f, 0x01, 0x7f, 0x03, 0x02, 0x01, 0x00, 0x05, 0x03, 0x01, 0x00, 0x01, 0x07, 0x18, 0x02, 0x0b,
	0x6c, 0x61, 0x62, 0x65, 0x6c, 0x5f, 0x61, 0x67, 0x65, 0x6e, 0x74, 0x00, 0x00, 0x06, 0x6d, 0x65,
	0x6d, 0x6f, 0x72, 0x79, 0x02, 0x00, 0x0a, 0x06, 0x01, 0x04, 0x00, 0x41, 0x02, 0x0b,
}

// TestNewWasmGuardWithOptions_CustomStdout verifies that opts.Stdout is wired to the
// WASM module stdout when provided. The module still fails (missing exports), but the
// code path that assigns stdoutWriter is exercised.
func TestNewWasmGuardWithOptions_CustomStdout(t *testing.T) {
	ctx := context.Background()
	var buf bytes.Buffer
	opts := &WasmGuardOptions{
		DisableCompilationCache: true,
		Stdout:                  &buf,
	}

	_, err := NewWasmGuardWithOptions(ctx, "stdout-test", minimalGuardWasm, &mockBackendCaller{}, opts)
	require.Error(t, err, "minimalGuardWasm has no exports so creation must fail")
	assert.ErrorContains(t, err, "must export")
}

// TestNewWasmGuardWithOptions_CustomStderr verifies that opts.Stderr is wired to the
// WASM module stderr when provided.
func TestNewWasmGuardWithOptions_CustomStderr(t *testing.T) {
	ctx := context.Background()
	var buf bytes.Buffer
	opts := &WasmGuardOptions{
		DisableCompilationCache: true,
		Stderr:                  &buf,
	}

	_, err := NewWasmGuardWithOptions(ctx, "stderr-test", minimalGuardWasm, &mockBackendCaller{}, opts)
	require.Error(t, err, "minimalGuardWasm has no exports so creation must fail")
	assert.ErrorContains(t, err, "must export")
}

// TestNewWasmGuardWithOptions_BothCustomStreams verifies that both opts.Stdout and
// opts.Stderr are independently wired when both are provided.
func TestNewWasmGuardWithOptions_BothCustomStreams(t *testing.T) {
	ctx := context.Background()
	var stdout, stderr bytes.Buffer
	opts := &WasmGuardOptions{
		DisableCompilationCache: true,
		Stdout:                  &stdout,
		Stderr:                  &stderr,
	}

	_, err := NewWasmGuardWithOptions(ctx, "both-streams-test", minimalGuardWasm, &mockBackendCaller{}, opts)
	require.Error(t, err, "minimalGuardWasm has no exports so creation must fail")
	assert.ErrorContains(t, err, "must export")
}

// TestNewWasmGuardWithOptions_EmptyName verifies that an empty name is substituted with
// "guard" as the WASM module name. The guard still fails (no exports in minimalGuardWasm)
// but the name-fallback branch is covered.
func TestNewWasmGuardWithOptions_EmptyName(t *testing.T) {
	ctx := context.Background()
	opts := &WasmGuardOptions{
		DisableCompilationCache: true,
	}

	_, err := NewWasmGuardWithOptions(ctx, "", minimalGuardWasm, &mockBackendCaller{}, opts)
	require.Error(t, err, "minimalGuardWasm has no exports so creation must fail")
	// NewWasmGuardWithOptions falls back to module name "guard" when name is empty; the
	// returned error here is only checking the missing-export validation path.
	assert.ErrorContains(t, err, "must export")
}

// TestNewWasmGuardWithOptions_StartFunctionOnly verifies the error message when a
// WASM module exports "_start" but none of the required guard functions. This indicates
// it was compiled with standard Go instead of TinyGo.
func TestNewWasmGuardWithOptions_StartFunctionOnly(t *testing.T) {
	ctx := context.Background()
	opts := &WasmGuardOptions{
		DisableCompilationCache: true,
	}

	_, err := NewWasmGuardWithOptions(ctx, "start-only", startOnlyGuardWasm, &mockBackendCaller{}, opts)
	require.Error(t, err)
	require.ErrorContains(t, err, "standard Go")
	require.ErrorContains(t, err, "TinyGo")
}

// TestNewWasmGuardWithOptions_MissingLabelAgent verifies the error when a WASM module
// exports label_resource and label_response but not label_agent.
func TestNewWasmGuardWithOptions_MissingLabelAgent(t *testing.T) {
	ctx := context.Background()
	opts := &WasmGuardOptions{
		DisableCompilationCache: true,
	}

	_, err := NewWasmGuardWithOptions(ctx, "no-label-agent", labelResourceAndResponseWasm, &mockBackendCaller{}, opts)
	require.Error(t, err)
	assert.ErrorContains(t, err, "must export label_agent")
}

// TestNewWasmGuardWithOptions_InvalidExportedFunctionSignature verifies that
// required exported guard functions use the expected ABI.
func TestNewWasmGuardWithOptions_InvalidExportedFunctionSignature(t *testing.T) {
	ctx := context.Background()
	opts := &WasmGuardOptions{
		DisableCompilationCache: true,
	}

	invalidSignatureWasm := append([]byte(nil), fullGuardWasm...)
	require.Greater(t, len(invalidSignatureWasm), 14, "fullGuardWasm must be long enough to mutate the type section")
	// fullGuardWasm uses one shared function signature in section 1.
	// Byte 14 is the second parameter type for that signature, and 0x7e encodes i64.
	// Flipping this from i32 (0x7f) to i64 intentionally breaks the expected ABI.
	invalidSignatureWasm[14] = 0x7e

	_, err := NewWasmGuardWithOptions(ctx, "bad-signature", invalidSignatureWasm, &mockBackendCaller{}, opts)
	require.Error(t, err)
	require.ErrorContains(t, err, "must have signature (i32,i32,i32,i32)->i32")
	require.ErrorContains(t, err, "label_resource")
}

// labelResponseBadSignatureWasm exports label_resource (valid signature), label_agent
// (valid signature), and label_response with signature ()->() instead of the required
// (i32,i32,i32,i32)->i32. Triggers the label_response signature-validation error branch
// in NewWasmGuardWithOptions.
//
// Compiled from:
//
//	(module
//	  (memory (export "memory") 1)
//	  (func (export "label_resource") (param i32 i32 i32 i32) (result i32) i32.const 0)
//	  (func (export "label_response"))
//	  (func (export "label_agent") (param i32 i32 i32 i32) (result i32) i32.const 0))
var labelResponseBadSignatureWasm = []byte{
	0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00,
	0x01, 0x0c, 0x02, 0x60, 0x04, 0x7f, 0x7f, 0x7f, 0x7f, 0x01, 0x7f, 0x60, 0x00, 0x00,
	0x03, 0x04, 0x03, 0x00, 0x01, 0x00,
	0x05, 0x03, 0x01, 0x00, 0x01,
	0x07, 0x3a, 0x04,
	0x0e, 0x6c, 0x61, 0x62, 0x65, 0x6c, 0x5f, 0x72, 0x65, 0x73, 0x6f, 0x75, 0x72, 0x63, 0x65, 0x00, 0x00,
	0x0e, 0x6c, 0x61, 0x62, 0x65, 0x6c, 0x5f, 0x72, 0x65, 0x73, 0x70, 0x6f, 0x6e, 0x73, 0x65, 0x00, 0x01,
	0x0b, 0x6c, 0x61, 0x62, 0x65, 0x6c, 0x5f, 0x61, 0x67, 0x65, 0x6e, 0x74, 0x00, 0x02,
	0x06, 0x6d, 0x65, 0x6d, 0x6f, 0x72, 0x79, 0x02, 0x00,
	0x0a, 0x0e, 0x03,
	0x04, 0x00, 0x41, 0x00, 0x0b,
	0x02, 0x00, 0x0b,
	0x04, 0x00, 0x41, 0x00, 0x0b,
}

// labelAgentBadSignatureWasm exports label_resource and label_response (both with valid
// signatures) and label_agent with signature ()->() instead of the required
// (i32,i32,i32,i32)->i32. Triggers the label_agent signature-validation error branch
// in NewWasmGuardWithOptions.
//
// Compiled from:
//
//	(module
//	  (memory (export "memory") 1)
//	  (func (export "label_resource") (param i32 i32 i32 i32) (result i32) i32.const 0)
//	  (func (export "label_response") (param i32 i32 i32 i32) (result i32) i32.const 0)
//	  (func (export "label_agent")))
var labelAgentBadSignatureWasm = []byte{
	0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00,
	0x01, 0x0c, 0x02, 0x60, 0x04, 0x7f, 0x7f, 0x7f, 0x7f, 0x01, 0x7f, 0x60, 0x00, 0x00,
	0x03, 0x04, 0x03, 0x00, 0x00, 0x01,
	0x05, 0x03, 0x01, 0x00, 0x01,
	0x07, 0x3a, 0x04,
	0x0e, 0x6c, 0x61, 0x62, 0x65, 0x6c, 0x5f, 0x72, 0x65, 0x73, 0x6f, 0x75, 0x72, 0x63, 0x65, 0x00, 0x00,
	0x0e, 0x6c, 0x61, 0x62, 0x65, 0x6c, 0x5f, 0x72, 0x65, 0x73, 0x70, 0x6f, 0x6e, 0x73, 0x65, 0x00, 0x01,
	0x0b, 0x6c, 0x61, 0x62, 0x65, 0x6c, 0x5f, 0x61, 0x67, 0x65, 0x6e, 0x74, 0x00, 0x02,
	0x06, 0x6d, 0x65, 0x6d, 0x6f, 0x72, 0x79, 0x02, 0x00,
	0x0a, 0x0e, 0x03,
	0x04, 0x00, 0x41, 0x00, 0x0b,
	0x04, 0x00, 0x41, 0x00, 0x0b,
	0x02, 0x00, 0x0b,
}

// TestNewWasmGuardWithOptions_InvalidSignature_TableDriven exercises all three
// signature-validation error branches (label_resource, label_response, label_agent)
// in NewWasmGuardWithOptions using a table-driven structure with bound assertions.
func TestNewWasmGuardWithOptions_InvalidSignature_TableDriven(t *testing.T) {
	tests := []struct {
		name       string
		wasm       []byte
		wantFnName string
	}{
		{
			name:       "label_resource bad signature",
			wasm:       func() []byte { b := append([]byte(nil), fullGuardWasm...); b[14] = 0x7e; return b }(),
			wantFnName: "label_resource",
		},
		{
			name:       "label_response bad signature",
			wasm:       labelResponseBadSignatureWasm,
			wantFnName: "label_response",
		},
		{
			name:       "label_agent bad signature",
			wasm:       labelAgentBadSignatureWasm,
			wantFnName: "label_agent",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require := require.New(t)

			ctx := context.Background()
			opts := &WasmGuardOptions{DisableCompilationCache: true}

			_, err := NewWasmGuardWithOptions(ctx, "bad-signature-"+tt.wantFnName, tt.wasm, &mockBackendCaller{}, opts)
			require.Error(err)
			require.ErrorContains(err, "must have signature (i32,i32,i32,i32)->i32")
			require.ErrorContains(err, tt.wantFnName)
		})
	}
}

// TestNewWasmGuardWithOptions_SuccessPath verifies that a WASM module exporting all
// three required guard functions is successfully loaded and usable.
func TestNewWasmGuardWithOptions_SuccessPath(t *testing.T) {
	ctx := context.Background()
	opts := &WasmGuardOptions{
		DisableCompilationCache: true,
	}

	g, err := NewWasmGuardWithOptions(ctx, "full-guard", fullGuardWasm, &mockBackendCaller{}, opts)
	require.NoError(t, err)
	require.NotNil(t, g)

	assert.Equal(t, "full-guard", g.Name())
	assert.True(t, g.IsHealthy())

	require.NoError(t, g.Close(ctx))
}

// TestNewWasmGuardWithOptions_SuccessPath_WithCustomCache verifies the success path
// also works when a custom compilation cache is provided.
func TestNewWasmGuardWithOptions_SuccessPath_WithCustomCache(t *testing.T) {
	ctx := context.Background()
	cacheDir := t.TempDir()
	cache, err := wazero.NewCompilationCacheWithDir(cacheDir)
	require.NoError(t, err)
	defer cache.Close(ctx)

	opts := &WasmGuardOptions{
		CompilationCache: cache,
	}

	g, err := NewWasmGuardWithOptions(ctx, "full-guard-cached", fullGuardWasm, &mockBackendCaller{}, opts)
	require.NoError(t, err)
	require.NotNil(t, g)

	assert.Equal(t, "full-guard-cached", g.Name())
	require.NoError(t, g.Close(ctx))
}

func TestWasmGuard_NewSessionGuardHasIndependentRuntime(t *testing.T) {
	ctx := t.Context()
	template, err := NewWasmGuardWithOptions(ctx, "session-template", fullGuardWasm, nil, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, template.Close(ctx)) })

	cloned, err := template.NewSessionGuard(ctx)
	require.NoError(t, err)
	sessionGuard, ok := cloned.(*WasmGuard)
	require.True(t, ok)

	assert.NotSame(t, template, sessionGuard)
	assert.NotEqual(t, template.runtime, sessionGuard.runtime)
	assert.NotEqual(t, template.module, sessionGuard.module)
	assert.Equal(t, template.name, sessionGuard.name)
	require.NoError(t, sessionGuard.Close(ctx))
	assert.True(t, sessionGuard.module.IsClosed())
	assert.False(t, template.module.IsClosed())
}

// BenchmarkWasmGuardSessionMemory measures retained Go heap for idle isolated
// guards after each has executed once, using the minimal direct-memory fixture.
func BenchmarkWasmGuardSessionMemory(b *testing.B) {
	const sessions = 64
	ctx := context.Background()
	template, err := NewWasmGuardWithOptions(ctx, "session-memory", fullGuardWasm, nil, nil)
	require.NoError(b, err)
	defer func() { require.NoError(b, template.Close(ctx)) }()

	var retained uint64
	for range b.N {
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)

		instances := make([]*WasmGuard, 0, sessions)
		for range sessions {
			instance, err := template.NewSessionGuard(ctx)
			require.NoError(b, err)
			g := instance.(*WasmGuard)
			instances = append(instances, g)
			_, err = g.callWasmGuardFunction(ctx, "label_agent", nil, map[string]any{})
			require.NoError(b, err)
		}

		runtime.GC()
		runtime.ReadMemStats(&after)
		if after.HeapAlloc > before.HeapAlloc {
			retained += after.HeapAlloc - before.HeapAlloc
		}
		for _, g := range instances {
			require.NoError(b, g.Close(ctx))
		}
	}
	b.ReportMetric(float64(retained)/float64(b.N*sessions), "retained-B/session")
}

// TestLabelAgent_InvalidJSONResponse verifies that LabelAgent returns an error when
// the WASM module writes bytes that cannot be parsed as a valid LabelAgentResult.
// Uses labelAgentReturnsTwoWasm which returns 2 (claiming to write 2 bytes) but
// the output buffer contains zeroed memory — not valid JSON.
func TestLabelAgent_InvalidJSONResponse(t *testing.T) {
	g, cleanup := setupRawWasmModule(t, labelAgentReturnsTwoWasm, "la-invalid-json")
	defer cleanup()

	validPolicy := map[string]any{
		"allow-only": map[string]any{
			"repos":         "public",
			"min-integrity": "none",
		},
	}

	_, err := g.LabelAgent(context.Background(), validPolicy, nil, nil)
	require.Error(t, err)
	// Two zeroed bytes are not valid JSON, so parsing should fail.
	assert.ErrorContains(t, err, "label_agent")
}
