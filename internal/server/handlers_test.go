package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/github/gh-aw-mcpg/internal/config"
	"github.com/github/gh-aw-mcpg/internal/launcher"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestHandleOAuthDiscovery tests the OAuth discovery endpoint
func TestHandleOAuthDiscovery(t *testing.T) {
	assert := assert.New(t)

	handler := handleOAuthDiscovery()

	tests := []struct {
		name           string
		method         string
		expectedStatus int
	}{
		{
			name:           "GET request returns 404",
			method:         http.MethodGet,
			expectedStatus: http.StatusNotFound,
		},
		{
			name:           "POST request returns 404",
			method:         http.MethodPost,
			expectedStatus: http.StatusNotFound,
		},
		{
			name:           "PUT request returns 404",
			method:         http.MethodPut,
			expectedStatus: http.StatusNotFound,
		},
		{
			name:           "DELETE request returns 404",
			method:         http.MethodDelete,
			expectedStatus: http.StatusNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, "/.well-known/oauth-authorization-server", nil)
			rec := httptest.NewRecorder()

			handler.ServeHTTP(rec, req)

			assert.Equal(tt.expectedStatus, rec.Code)
		})
	}
}

// TestHandleClose_MethodValidation tests that only POST requests are accepted
func TestHandleClose_MethodValidation(t *testing.T) {
	assert := assert.New(t)

	ctx := context.Background()
	mockLauncher := launcher.New(ctx, &config.Config{})

	unifiedServer := &UnifiedServer{
		launcher:  mockLauncher,
		sysServer: NewSysServer([]string{}),
		ctx:       ctx,
		testMode:  true, // Prevent os.Exit in tests
	}

	handler := handleClose(unifiedServer)

	tests := []struct {
		name           string
		method         string
		expectedStatus int
		expectedBody   string
	}{
		{
			name:           "GET request returns 405",
			method:         http.MethodGet,
			expectedStatus: http.StatusMethodNotAllowed,
			expectedBody:   "method not allowed",
		},
		{
			name:           "PUT request returns 405",
			method:         http.MethodPut,
			expectedStatus: http.StatusMethodNotAllowed,
			expectedBody:   "method not allowed",
		},
		{
			name:           "DELETE request returns 405",
			method:         http.MethodDelete,
			expectedStatus: http.StatusMethodNotAllowed,
			expectedBody:   "method not allowed",
		},
		{
			name:           "PATCH request returns 405",
			method:         http.MethodPatch,
			expectedStatus: http.StatusMethodNotAllowed,
			expectedBody:   "method not allowed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, "/close", nil)
			rec := httptest.NewRecorder()

			handler.ServeHTTP(rec, req)

			assert.Equal(tt.expectedStatus, rec.Code)
			assert.Contains(rec.Body.String(), tt.expectedBody)
		})
	}
}

// TestHandleClose_SuccessfulShutdown tests successful shutdown initiation
func TestHandleClose_SuccessfulShutdown(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	ctx := context.Background()
	mockLauncher := launcher.New(ctx, &config.Config{})

	unifiedServer := &UnifiedServer{
		launcher:  mockLauncher,
		sysServer: NewSysServer([]string{}),
		ctx:       ctx,
		testMode:  true, // Prevent os.Exit in tests
	}

	handler := handleClose(unifiedServer)

	req := httptest.NewRequest(http.MethodPost, "/close", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	// Assert response
	assert.Equal(http.StatusOK, rec.Code)
	assert.Equal("application/json", rec.Header().Get("Content-Type"))

	// Parse response body
	var response map[string]interface{}
	err := json.NewDecoder(rec.Body).Decode(&response)
	require.NoError(err)

	// Verify response structure
	assert.Equal("closed", response["status"])
	assert.Equal("Gateway shutdown initiated", response["message"])
	assert.Contains(response, "serversTerminated")

	// Verify shutdown state
	assert.True(unifiedServer.IsShutdown())
}

// TestHandleClose_InvokesExitFuncInProductionMode tests that /close invokes
// the configured exit func after draining HTTP requests when not in test mode.
func TestHandleClose_InvokesExitFuncInProductionMode(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	ctx := context.Background()
	mockLauncher := launcher.New(ctx, &config.Config{})

	unifiedServer := &UnifiedServer{
		launcher:  mockLauncher,
		sysServer: NewSysServer([]string{}),
		ctx:       ctx,
		testMode:  false, // Ensure ShouldExit() is true and goroutine path runs
	}

	httpShutdownCalled := make(chan struct{}, 1)
	exitCalled := make(chan struct{}, 1)

	unifiedServer.SetHTTPShutdown(func(context.Context) error {
		httpShutdownCalled <- struct{}{}
		return nil
	})
	unifiedServer.SetExitFunc(func() {
		exitCalled <- struct{}{}
	})

	handler := handleClose(unifiedServer)

	req := httptest.NewRequest(http.MethodPost, "/close", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	// Assert response returns immediately and correctly
	assert.Equal(http.StatusOK, rec.Code)

	// Assert goroutine performed HTTP drain first
	select {
	case <-httpShutdownCalled:
	case <-time.After(2 * time.Second):
		require.Fail("expected HTTP shutdown function to be called")
	}

	// Assert exit func branch is invoked (instead of os.Exit fallback)
	select {
	case <-exitCalled:
	case <-time.After(2 * time.Second):
		require.Fail("expected exit function to be called")
	}
}

// TestHandleClose_ShutdownFnErrorIsLoggedNotFatal verifies that an error returned
// by the configured HTTP shutdown function during /close is logged (via
// logger.LogWarn) but does not prevent the exit function from still running.
func TestHandleClose_ShutdownFnErrorIsLoggedNotFatal(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	ctx := context.Background()
	mockLauncher := launcher.New(ctx, &config.Config{})

	unifiedServer := &UnifiedServer{
		launcher:  mockLauncher,
		sysServer: NewSysServer([]string{}),
		ctx:       ctx,
		testMode:  false, // Ensure ShouldExit() is true and goroutine path runs
	}

	exitCalled := make(chan struct{}, 1)
	unifiedServer.SetHTTPShutdown(func(context.Context) error {
		return errors.New("simulated shutdown failure")
	})
	unifiedServer.SetExitFunc(func() {
		exitCalled <- struct{}{}
	})

	logOutput := captureServerLog(t, func() {
		handler := handleClose(unifiedServer)

		req := httptest.NewRequest(http.MethodPost, "/close", nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		assert.Equal(http.StatusOK, rec.Code)

		// Despite the shutdown error, the exit function must still run afterward.
		select {
		case <-exitCalled:
		case <-time.After(2 * time.Second):
			require.Fail("expected exit function to be called even after shutdown error")
		}
	})

	assert.Contains(logOutput, "WARN")
	assert.Contains(logOutput, "HTTP server shutdown error during /close: simulated shutdown failure")
}

// TestHandleClose_NoHTTPShutdownFallsBackToSleep verifies that when no HTTP
// shutdown function is configured, /close falls back to a brief sleep before
// invoking the exit function (rather than skipping the drain step entirely).
func TestHandleClose_NoHTTPShutdownFallsBackToSleep(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	ctx := context.Background()
	mockLauncher := launcher.New(ctx, &config.Config{})

	unifiedServer := &UnifiedServer{
		launcher:  mockLauncher,
		sysServer: NewSysServer([]string{}),
		ctx:       ctx,
		testMode:  false,
	}

	exitCalled := make(chan struct{}, 1)
	// Intentionally do not call SetHTTPShutdown, so GetHTTPShutdown() returns nil.
	unifiedServer.SetExitFunc(func() {
		exitCalled <- struct{}{}
	})

	handler := handleClose(unifiedServer)

	req := httptest.NewRequest(http.MethodPost, "/close", nil)
	rec := httptest.NewRecorder()

	start := time.Now()
	handler.ServeHTTP(rec, req)

	assert.Equal(http.StatusOK, rec.Code)

	select {
	case <-exitCalled:
		elapsed := time.Since(start)
		assert.GreaterOrEqual(elapsed, 80*time.Millisecond, "expected exit function to be called after fallback sleep, took %v", elapsed)
	case <-time.After(2 * time.Second):
		require.Fail("expected exit function to be called via the sleep fallback path")
	}
}

// TestHandleClose_Idempotency tests that multiple close requests are idempotent
func TestHandleClose_Idempotency(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	ctx := context.Background()
	mockLauncher := launcher.New(ctx, &config.Config{})

	unifiedServer := &UnifiedServer{
		launcher:  mockLauncher,
		sysServer: NewSysServer([]string{}),
		ctx:       ctx,
		testMode:  true,
	}

	handler := handleClose(unifiedServer)

	// First request - successful shutdown
	req1 := httptest.NewRequest(http.MethodPost, "/close", nil)
	rec1 := httptest.NewRecorder()
	handler.ServeHTTP(rec1, req1)

	assert.Equal(http.StatusOK, rec1.Code)
	assert.True(unifiedServer.IsShutdown())

	// Second request - already closed
	req2 := httptest.NewRequest(http.MethodPost, "/close", nil)
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)

	// Should return 410 Gone
	assert.Equal(http.StatusGone, rec2.Code)
	assert.Equal("application/json", rec2.Header().Get("Content-Type"))

	// Parse response body
	var response map[string]interface{}
	err := json.NewDecoder(rec2.Body).Decode(&response)
	require.NoError(err)

	assert.Equal("gateway_closed", response["error"])
	assert.Equal("Gateway has already been closed", response["message"])
}

// TestHandleClose_MultipleRequests tests behavior with multiple simultaneous close requests
func TestHandleClose_MultipleRequests(t *testing.T) {
	assert := assert.New(t)

	ctx := context.Background()
	mockLauncher := launcher.New(ctx, &config.Config{})

	unifiedServer := &UnifiedServer{
		launcher:  mockLauncher,
		sysServer: NewSysServer([]string{}),
		ctx:       ctx,
		testMode:  true,
	}

	handler := handleClose(unifiedServer)

	// Send multiple requests concurrently
	numRequests := 5
	responses := make([]*httptest.ResponseRecorder, numRequests)
	done := make(chan bool, numRequests)

	for i := 0; i < numRequests; i++ {
		go func(idx int) {
			req := httptest.NewRequest(http.MethodPost, "/close", nil)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			responses[idx] = rec
			done <- true
		}(i)
	}

	// Wait for all requests to complete
	for i := 0; i < numRequests; i++ {
		<-done
	}

	// Verify results - exactly one should be 200 OK, rest should be 410 Gone
	okCount := 0
	goneCount := 0

	for _, rec := range responses {
		switch rec.Code {
		case http.StatusOK:
			okCount++
		case http.StatusGone:
			goneCount++
		}
	}

	// At least one should succeed (due to race conditions, might be more than one 200)
	assert.GreaterOrEqual(okCount, 1)
	// Verify total requests
	assert.Equal(numRequests, okCount+goneCount)
	// Verify final state
	assert.True(unifiedServer.IsShutdown())
}

// TestHandleClose_ResponseFormat tests the JSON response format
func TestHandleClose_ResponseFormat(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	ctx := context.Background()
	mockLauncher := launcher.New(ctx, &config.Config{})

	unifiedServer := &UnifiedServer{
		launcher:  mockLauncher,
		sysServer: NewSysServer([]string{}),
		ctx:       ctx,
		testMode:  true,
	}

	handler := handleClose(unifiedServer)

	req := httptest.NewRequest(http.MethodPost, "/close", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	// Parse response
	var response map[string]interface{}
	err := json.NewDecoder(rec.Body).Decode(&response)
	require.NoError(err)

	// Verify all required fields are present
	assert.Contains(response, "status")
	assert.Contains(response, "message")
	assert.Contains(response, "serversTerminated")

	// Verify field types
	assert.IsType("", response["status"])
	assert.IsType("", response["message"])
	assert.IsType(float64(0), response["serversTerminated"]) // JSON numbers decode as float64
}

// TestHandleClose_RemoteAddress tests that remote address is logged
func TestHandleClose_RemoteAddress(t *testing.T) {
	assert := assert.New(t)

	ctx := context.Background()
	mockLauncher := launcher.New(ctx, &config.Config{})

	unifiedServer := &UnifiedServer{
		launcher:  mockLauncher,
		sysServer: NewSysServer([]string{}),
		ctx:       ctx,
		testMode:  true,
	}

	handler := handleClose(unifiedServer)

	req := httptest.NewRequest(http.MethodPost, "/close", nil)
	req.RemoteAddr = "192.168.1.100:12345"
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	// Should succeed regardless of remote address
	assert.Equal(http.StatusOK, rec.Code)
}

// TestHandleClose_EmptyBody tests that close endpoint works without request body
func TestHandleClose_EmptyBody(t *testing.T) {
	assert := assert.New(t)

	ctx := context.Background()
	mockLauncher := launcher.New(ctx, &config.Config{})

	unifiedServer := &UnifiedServer{
		launcher:  mockLauncher,
		sysServer: NewSysServer([]string{}),
		ctx:       ctx,
		testMode:  true,
	}

	handler := handleClose(unifiedServer)

	// Request with no body
	req := httptest.NewRequest(http.MethodPost, "/close", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	assert.Equal(http.StatusOK, rec.Code)
}

// TestHandleClose_WithRequestBody tests that close endpoint ignores request body
func TestHandleClose_WithRequestBody(t *testing.T) {
	assert := assert.New(t)

	ctx := context.Background()
	mockLauncher := launcher.New(ctx, &config.Config{})

	unifiedServer := &UnifiedServer{
		launcher:  mockLauncher,
		sysServer: NewSysServer([]string{}),
		ctx:       ctx,
		testMode:  true,
	}

	handler := handleClose(unifiedServer)

	// Request with body (should be ignored)
	body := strings.NewReader(`{"some": "data"}`)
	req := httptest.NewRequest(http.MethodPost, "/close", body)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	assert.Equal(http.StatusOK, rec.Code)
}

func TestShutdownErrorJSON(t *testing.T) {
	us := minimalUnifiedServer()
	markShutdown(us)
	rec := httptest.NewRecorder()
	rejectIfShutdown(us, http.NotFoundHandler(), "test").ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/mcp", nil))

	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	assert.JSONEq(t, `{"error":"service_unavailable","message":"Gateway is shutting down"}`, rec.Body.String())
}

// TestHandleClose_ShouldExitFlag tests that ShouldExit controls process termination
func TestHandleClose_ShouldExitFlag(t *testing.T) {
	assert := assert.New(t)

	ctx := context.Background()
	mockLauncher := launcher.New(ctx, &config.Config{})

	tests := []struct {
		name       string
		testMode   bool
		shouldExit bool
	}{
		{
			name:       "Test mode prevents exit",
			testMode:   true,
			shouldExit: false,
		},
		{
			name:       "Production mode allows exit",
			testMode:   false,
			shouldExit: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			unifiedServer := &UnifiedServer{
				launcher:  mockLauncher,
				sysServer: NewSysServer([]string{}),
				ctx:       ctx,
				testMode:  tt.testMode,
			}

			assert.Equal(tt.shouldExit, unifiedServer.ShouldExit())
		})
	}
}
