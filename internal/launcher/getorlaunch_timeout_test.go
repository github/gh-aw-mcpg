package launcher

import (
	"context"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/github/gh-aw-mcpg/internal/config"
)

// newStdioTimeoutLauncher returns a Launcher with a single stdio server that runs
// `sleep <sleepSeconds>` and a startup timeout of timeoutSeconds. It is closed on cleanup.
func newStdioTimeoutLauncher(t *testing.T, serverID string, sleepSeconds, timeoutSeconds int) *Launcher {
	t.Helper()

	cfg := newTestConfig(map[string]*config.ServerConfig{
		serverID: {
			Type:    "stdio",
			Command: "sleep",
			Args:    []string{strconv.Itoa(sleepSeconds)},
		},
	})
	cfg.Gateway = &config.GatewayConfig{
		Port:           3001,
		Domain:         "localhost",
		StartupTimeout: timeoutSeconds,
	}

	l := New(context.Background(), cfg)
	t.Cleanup(l.Close)
	return l
}

// TestGetOrLaunch_StdioStartupTimeout verifies that a stdio backend that does not
// become ready within the configured startup timeout fails with a timeout error,
// stores no connection, and returns within the expected window.
func TestGetOrLaunch_StdioStartupTimeout(t *testing.T) {
	tests := []struct {
		name           string
		sleepSeconds   int
		timeoutSeconds int
		minElapsed     time.Duration
		maxElapsed     time.Duration
	}{
		{
			name:           "long-running command exceeds 1s timeout",
			sleepSeconds:   300,
			timeoutSeconds: 1,
			minElapsed:     time.Second,
			maxElapsed:     1500 * time.Millisecond,
		},
		{
			name:           "10s command exceeds 1s timeout",
			sleepSeconds:   10,
			timeoutSeconds: 1,
			minElapsed:     time.Second,
			maxElapsed:     1500 * time.Millisecond,
		},
		{
			name:           "10s command exceeds 2s timeout before completing",
			sleepSeconds:   10,
			timeoutSeconds: 2,
			minElapsed:     2 * time.Second,
			maxElapsed:     3 * time.Second,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := newStdioTimeoutLauncher(t, "slow-server", tt.sleepSeconds, tt.timeoutSeconds)

			start := time.Now()
			conn, err := GetOrLaunch(l, "slow-server")
			elapsed := time.Since(start)

			require.Error(t, err, "Expected timeout error")
			assert.Nil(t, conn, "Connection should be nil on timeout")
			require.ErrorContains(t, err, "timeout", "Error should mention timeout")

			assert.GreaterOrEqual(t, elapsed, tt.minElapsed, "Should wait at least the timeout duration")
			assert.Less(t, elapsed, tt.maxElapsed, "Should not wait too long past timeout")

			l.mu.RLock()
			assert.Empty(t, l.connections, "No connection should be stored on timeout")
			l.mu.RUnlock()
		})
	}
}

// TestGetOrLaunch_TimeoutWithDefaultTimeout verifies the default startup timeout is applied
// when the gateway config does not set one. The timeout itself is not awaited.
func TestGetOrLaunch_TimeoutWithDefaultTimeout(t *testing.T) {
	cfg := newTestConfig(map[string]*config.ServerConfig{
		"default-timeout-server": {
			Type:    "stdio",
			Command: "sleep",
			Args:    []string{"120"},
		},
	})

	l := New(context.Background(), cfg)
	t.Cleanup(l.Close)

	expectedDefault := time.Duration(config.DefaultStartupTimeout) * time.Second
	assert.Equal(t, expectedDefault, l.startupTimeout, "Should use default startup timeout")
}

// TestGetOrLaunch_TimeoutMultipleServers verifies that each stdio server times out
// independently and that no connections are stored for either.
func TestGetOrLaunch_TimeoutMultipleServers(t *testing.T) {
	cfg := newTestConfig(map[string]*config.ServerConfig{
		"timeout-server-1": {Type: "stdio", Command: "sleep", Args: []string{"300"}},
		"timeout-server-2": {Type: "stdio", Command: "sleep", Args: []string{"300"}},
	})
	cfg.Gateway = &config.GatewayConfig{
		Port:           3001,
		Domain:         "localhost",
		StartupTimeout: 1,
	}

	l := New(context.Background(), cfg)
	t.Cleanup(l.Close)

	for _, serverID := range []string{"timeout-server-1", "timeout-server-2"} {
		conn, err := GetOrLaunch(l, serverID)
		require.Error(t, err, "server %s should time out", serverID)
		assert.Nil(t, conn, "server %s should not return a connection", serverID)
		require.ErrorContains(t, err, "timeout", "server %s error should mention timeout", serverID)
	}

	l.mu.RLock()
	assert.Empty(t, l.connections, "No connections should be stored after timeouts")
	l.mu.RUnlock()
}

// TestGetOrLaunch_ConcurrentTimeout verifies that concurrent callers for the same
// stdio server all observe the timeout error (singleflight shares the single launch),
// and that no connection is stored afterwards.
func TestGetOrLaunch_ConcurrentTimeout(t *testing.T) {
	const serverID = "concurrent-timeout-server"
	l := newStdioTimeoutLauncher(t, serverID, 300, 1)

	const numGoroutines = 5
	var wg sync.WaitGroup
	errs := make([]error, numGoroutines)
	conns := make([]any, numGoroutines)

	wg.Add(numGoroutines)
	for i := range numGoroutines {
		go func(idx int) {
			defer wg.Done()
			conn, err := GetOrLaunch(l, serverID)
			errs[idx] = err
			if conn != nil {
				conns[idx] = conn
			}
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		require.Error(t, err, "goroutine %d should observe a timeout", i)
		require.ErrorContains(t, err, "timeout", "goroutine %d error should mention timeout", i)
		assert.Nil(t, conns[i], "goroutine %d should not receive a connection", i)
	}

	l.mu.RLock()
	assert.Empty(t, l.connections, "No connection should be stored after concurrent timeouts")
	l.mu.RUnlock()
}

// TestGetOrLaunch_TimeoutDoesNotBlockOtherServers verifies that a stdio server timing out
// does not prevent a separate HTTP server from launching in the same launcher.
func TestGetOrLaunch_TimeoutDoesNotBlockOtherServers(t *testing.T) {
	mockServer := newTestHTTPMCPServer(t, nil)
	t.Cleanup(mockServer.Close)

	cfg := newTestConfig(map[string]*config.ServerConfig{
		"timeout-server": {Type: "stdio", Command: "sleep", Args: []string{"300"}},
		"working-server": {Type: "http", URL: mockServer.URL},
	})
	cfg.Gateway = &config.GatewayConfig{
		Port:           3001,
		Domain:         "localhost",
		StartupTimeout: 1,
	}

	l := New(context.Background(), cfg)
	t.Cleanup(l.Close)

	conn1, err1 := GetOrLaunch(l, "timeout-server")
	require.Error(t, err1)
	assert.Nil(t, conn1)
	require.ErrorContains(t, err1, "timeout")

	conn2, err2 := GetOrLaunch(l, "working-server")
	require.NoError(t, err2, "HTTP backend should launch independently of the timed-out stdio backend")
	require.NotNil(t, conn2)
	assert.True(t, conn2.IsHTTP())
}

// TestGetOrLaunch_InvalidCommandFailsFast verifies that a stdio command that cannot be
// executed fails immediately with a command error rather than waiting for the startup timeout.
func TestGetOrLaunch_InvalidCommandFailsFast(t *testing.T) {
	cfg := newTestConfig(map[string]*config.ServerConfig{
		"invalid-server": {
			Type:    "stdio",
			Command: "/nonexistent/binary",
			Args:    []string{},
		},
	})
	cfg.Gateway = &config.GatewayConfig{
		Port:           3001,
		Domain:         "localhost",
		StartupTimeout: 2,
	}

	l := New(context.Background(), cfg)
	t.Cleanup(l.Close)

	start := time.Now()
	conn, err := GetOrLaunch(l, "invalid-server")
	elapsed := time.Since(start)

	require.Error(t, err)
	assert.Nil(t, conn)
	assert.Less(t, elapsed, 2*time.Second, "Invalid command should fail fast, not wait for timeout")
	assert.NotContains(t, err.Error(), "timeout", "Should be command error, not timeout error")
}

// TestGetOrLaunch_HTTPNoTimeout verifies that HTTP backends are launched synchronously
// and do not go through the stdio startup-timeout path.
func TestGetOrLaunch_HTTPNoTimeout(t *testing.T) {
	mockServer := newTestHTTPMCPServer(t, nil)
	t.Cleanup(mockServer.Close)

	cfg := newTestConfig(map[string]*config.ServerConfig{
		"http-server": {Type: "http", URL: mockServer.URL},
	})
	cfg.Gateway = &config.GatewayConfig{
		Port:           3001,
		Domain:         "localhost",
		StartupTimeout: 1,
	}

	l := New(context.Background(), cfg)
	t.Cleanup(l.Close)

	conn, err := GetOrLaunch(l, "http-server")
	require.NoError(t, err)
	require.NotNil(t, conn)
	assert.True(t, conn.IsHTTP())
}

// TestGetOrLaunch_ContextCancellationDuringTimeout verifies that cancelling the launcher
// context while a stdio launch is pending makes GetOrLaunch return well before the
// configured startup timeout elapses.
func TestGetOrLaunch_ContextCancellationDuringTimeout(t *testing.T) {
	const serverID = "cancel-test-server"
	cfg := newTestConfig(map[string]*config.ServerConfig{
		serverID: {Type: "stdio", Command: "sleep", Args: []string{"300"}},
	})
	cfg.Gateway = &config.GatewayConfig{
		Port:           3001,
		Domain:         "localhost",
		StartupTimeout: 10,
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	l := New(ctx, cfg)
	t.Cleanup(l.Close)

	time.AfterFunc(time.Second, cancel)

	start := time.Now()
	conn, err := GetOrLaunch(l, serverID)
	elapsed := time.Since(start)

	require.Error(t, err)
	assert.Nil(t, conn)
	assert.Less(t, elapsed, 3*time.Second, "Should return well before the 10s startup timeout")
}

// TestGetOrLaunch_TimeoutLeavesLauncherUsable verifies that after a startup timeout the
// launcher is not left holding a pending result: Close completes promptly and a later
// launch of a different server still succeeds.
func TestGetOrLaunch_TimeoutLeavesLauncherUsable(t *testing.T) {
	mockServer := newTestHTTPMCPServer(t, nil)
	t.Cleanup(mockServer.Close)

	cfg := newTestConfig(map[string]*config.ServerConfig{
		"buffered-test-server": {Type: "stdio", Command: "sleep", Args: []string{"5"}},
		"http-after-timeout":   {Type: "http", URL: mockServer.URL},
	})
	cfg.Gateway = &config.GatewayConfig{
		Port:           3001,
		Domain:         "localhost",
		StartupTimeout: 1,
	}

	l := New(context.Background(), cfg)

	conn, err := GetOrLaunch(l, "buffered-test-server")
	require.Error(t, err)
	require.Nil(t, conn)
	require.ErrorContains(t, err, "timeout")

	httpConn, err := GetOrLaunch(l, "http-after-timeout")
	require.NoError(t, err)
	require.NotNil(t, httpConn)

	closed := make(chan struct{})
	go func() {
		l.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		require.Fail(t, "Launcher.Close blocked after a startup timeout")
	}
}
