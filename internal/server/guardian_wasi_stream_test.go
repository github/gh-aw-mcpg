package server

import (
	"context"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/github/gh-aw-mcpg/internal/acs"
	"github.com/github/gh-aw-mcpg/internal/config"
	"github.com/github/gh-aw-mcpg/internal/guard"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The module writes the label_response input to both WASI output streams.
func wasiEchoGuard() []byte {
	leb := func(n int) []byte {
		var b [binary.MaxVarintLen64]byte
		return append([]byte(nil), b[:binary.PutUvarint(b[:], uint64(n))]...)
	}
	str := func(s string) []byte { return append(leb(len(s)), []byte(s)...) }
	section := func(id byte, body []byte) []byte {
		return append(append([]byte{id}, leb(len(body))...), body...)
	}
	wasm := []byte{0, 'a', 's', 'm', 1, 0, 0, 0}
	wasm = append(wasm, section(1, []byte{1, 0x60, 4, 0x7f, 0x7f, 0x7f, 0x7f, 1, 0x7f})...)
	imports := []byte{1}
	imports = append(imports, str("wasi_snapshot_preview1")...)
	imports = append(imports, str("fd_write")...)
	imports = append(imports, 0, 0)
	wasm = append(wasm, section(2, imports)...)
	wasm = append(wasm, section(3, []byte{3, 0, 0, 0})...)
	wasm = append(wasm, section(5, []byte{1, 0, 1})...)
	exports := []byte{4}
	for i, name := range []string{"label_resource", "label_response", "label_agent", "memory"} {
		exports = append(exports, str(name)...)
		if name == "memory" {
			exports = append(exports, 2, 0)
		} else {
			exports = append(exports, 0, byte(i+1))
		}
	}
	wasm = append(wasm, section(7, exports)...)
	empty := []byte{0, 0x41, 0, 0x0b}
	echo := []byte{0,
		0x41, 0x80, 1, 0x20, 0, 0x36, 2, 0,
		0x41, 0x84, 1, 0x20, 1, 0x36, 2, 0,
	}
	for _, fd := range []byte{1, 2} {
		echo = append(echo, 0x41, fd, 0x41, 0x80, 1, 0x41, 1, 0x41, 0x8c, 1, 0x10, 0, 0x1a)
	}
	echo = append(echo, 0x41, 0, 0x0b)
	code := []byte{3}
	for _, body := range [][]byte{empty, echo, empty} {
		code = append(code, leb(len(body))...)
		code = append(code, body...)
	}
	return append(wasm, section(10, code)...)
}

func TestGuardianWASIGuardStreams(t *testing.T) {
	for _, source := range []string{"configured", "discovered"} {
		for _, mode := range []string{"inspected", "disabled", "out-of-scope", "no-guardian"} {
			t.Run(source+"/"+mode, func(t *testing.T) {
				dir := t.TempDir()
				serverID := "wasi-test"
				path := filepath.Join(dir, "test.wasm")
				if source == "discovered" {
					path = filepath.Join(dir, serverID, "test.wasm")
					require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
					t.Setenv(guard.WASMGuardsDirEnvVar, dir)
				} else {
					t.Setenv(guard.WASMGuardsDirEnvVar, "")
				}
				require.NoError(t, os.WriteFile(path, wasiEchoGuard(), 0o600))
				cfg := &config.Config{
					Servers: map[string]*config.ServerConfig{serverID: {
						Guard: "configured",
						GuardPolicies: map[string]interface{}{
							"allow-only": map[string]interface{}{"repos": "public", "min-integrity": "none"},
						},
					}},
					Guards: map[string]*config.GuardConfig{"configured": {Type: "wasm", Path: path}},
				}
				us := newMinimalUnifiedServerForGuardTest(cfg)
				if mode != "no-guardian" {
					peer := newGuardianTestPeer(t)
					guardianCfg := peer.config(t)
					if mode == "disabled" {
						inspect := false
						guardianCfg.InspectResults = &inspect
					}
					if mode == "out-of-scope" {
						guardianCfg.Servers = []string{"different-server"}
					}
					client, err := acs.NewClient(guardianCfg)
					require.NoError(t, err)
					us.guardian = client
				}
				output, err := os.Create(filepath.Join(dir, "stderr"))
				require.NoError(t, err)
				oldStderr := os.Stderr
				os.Stderr = output
				defer func() { os.Stderr = oldStderr; _ = output.Close() }()

				require.NoError(t, us.registerGuard(serverID))
				template, ok := us.guardRegistry.Get(serverID).(*guard.WasmGuard)
				require.True(t, ok)
				defer template.Close(context.Background())
				session, err := template.NewSessionGuard(context.Background())
				require.NoError(t, err)
				defer session.(*guard.WasmGuard).Close(context.Background())
				for _, g := range []guard.Guard{template, session} {
					_, err = g.LabelResponse(context.Background(), "test_tool", map[string]any{"value": "wasi-response-sentinel"}, nil, nil)
					require.NoError(t, err)
				}
				_, err = output.Seek(0, io.SeekStart)
				require.NoError(t, err)
				data, err := io.ReadAll(output)
				require.NoError(t, err)
				if mode == "inspected" {
					assert.NotContains(t, string(data), "wasi-response-sentinel")
				} else {
					assert.Equal(t, 4, strings.Count(string(data), "wasi-response-sentinel"))
				}
			})
		}
	}
}
