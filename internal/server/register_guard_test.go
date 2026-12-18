package server

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/github/gh-aw-mcpg/internal/config"
	"github.com/github/gh-aw-mcpg/internal/guard"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newMinimalUnifiedServerForGuardTest returns a UnifiedServer with the minimum fields
// initialised for registerGuard tests (cfg + guardRegistry only).
func newMinimalUnifiedServerForGuardTest(cfg *config.Config) *UnifiedServer {
	return &UnifiedServer{
		cfg:           cfg,
		guardRegistry: guard.NewRegistry(),
	}
}

// ─── registerGuard: no guard configured ──────────────────────────────────────

// TestRegisterGuard_NoServerInConfig registers a noop guard when the serverID is
// absent from cfg.Servers (the outer else branch at line 664).
func TestRegisterGuard_NoServerInConfig(t *testing.T) {
	t.Setenv(guard.WASMGuardsDirEnvVar, "")

	cfg := &config.Config{
		Servers: map[string]*config.ServerConfig{
			"other-server": {Type: "http", URL: "https://example.com/mcp"},
		},
	}
	us := newMinimalUnifiedServerForGuardTest(cfg)

	err := us.registerGuard("github")

	require.NoError(t, err)
	assert.Equal(t, "noop", us.guardRegistry.Get("github").Name())
}

// TestRegisterGuard_NilServersMap registers a noop guard when cfg.Servers is nil.
func TestRegisterGuard_NilServersMap(t *testing.T) {
	t.Setenv(guard.WASMGuardsDirEnvVar, "")

	cfg := &config.Config{Servers: nil}
	us := newMinimalUnifiedServerForGuardTest(cfg)

	err := us.registerGuard("github")

	require.NoError(t, err)
	assert.Equal(t, "noop", us.guardRegistry.Get("github").Name())
}

// TestRegisterGuard_EmptyGuardField registers a noop guard when the server exists
// in config but its Guard field is empty (line 664 – no guard name set).
func TestRegisterGuard_EmptyGuardField(t *testing.T) {
	t.Setenv(guard.WASMGuardsDirEnvVar, "")

	cfg := &config.Config{
		Servers: map[string]*config.ServerConfig{
			"github": {Type: "http", URL: "https://example.com/mcp", Guard: ""},
		},
	}
	us := newMinimalUnifiedServerForGuardTest(cfg)

	err := us.registerGuard("github")

	require.NoError(t, err)
	assert.Equal(t, "noop", us.guardRegistry.Get("github").Name())
}

// ─── registerGuard: guard config found, type = noop / empty ──────────────────

// TestRegisterGuard_GuardConfigType_Noop exercises the "noop"/"" case inside
// createGuardFromConfigForServer, called via the Guard config path.
func TestRegisterGuard_GuardConfigType_Noop(t *testing.T) {
	t.Setenv(guard.WASMGuardsDirEnvVar, "")

	cfg := &config.Config{
		Servers: map[string]*config.ServerConfig{
			"github": {Type: "http", Guard: "my-guard"},
		},
		Guards: map[string]*config.GuardConfig{
			"my-guard": {Type: "noop"},
		},
	}
	us := newMinimalUnifiedServerForGuardTest(cfg)

	err := us.registerGuard("github")

	require.NoError(t, err)
	assert.Equal(t, "noop", us.guardRegistry.Get("github").Name())
}

// TestRegisterGuard_GuardConfigType_Empty exercises the empty-string type case
// inside createGuardFromConfigForServer, which also creates a NoopGuard.
func TestRegisterGuard_GuardConfigType_Empty(t *testing.T) {
	t.Setenv(guard.WASMGuardsDirEnvVar, "")

	cfg := &config.Config{
		Servers: map[string]*config.ServerConfig{
			"github": {Type: "http", Guard: "my-guard"},
		},
		Guards: map[string]*config.GuardConfig{
			"my-guard": {Type: ""},
		},
	}
	us := newMinimalUnifiedServerForGuardTest(cfg)

	err := us.registerGuard("github")

	require.NoError(t, err)
	assert.Equal(t, "noop", us.guardRegistry.Get("github").Name())
}

// ─── registerGuard: wasm guard config path (requires empty path → error) ────

// TestRegisterGuard_GuardConfigType_WasmEmptyPath covers the case where the guard
// config specifies type="wasm" but has no path set.  createGuardFromConfigForServer returns
// an error and registerGuard falls back to a noop guard (line 652-653).
func TestRegisterGuard_GuardConfigType_WasmEmptyPath(t *testing.T) {
	t.Setenv(guard.WASMGuardsDirEnvVar, "")

	cfg := &config.Config{
		Servers: map[string]*config.ServerConfig{
			"github": {Type: "http", Guard: "wasm-guard"},
		},
		Guards: map[string]*config.GuardConfig{
			"wasm-guard": {Type: "wasm", Path: ""},
		},
	}
	us := newMinimalUnifiedServerForGuardTest(cfg)

	err := us.registerGuard("github")

	// Should not error – falls back to noop on wasm path failure
	require.NoError(t, err)
	assert.Equal(t, "noop", us.guardRegistry.Get("github").Name())
}

// ─── registerGuard: guard name set but no Guard config ───────────────────────

// TestRegisterGuard_GuardNameSet_NoGuardConfig_UnknownType exercises the path at
// line 658 where the Guard name is not in cfg.Guards.  CreateGuard("unknown") fails
// and the guard falls back to noop (line 660-661).
func TestRegisterGuard_GuardNameSet_NoGuardConfig_UnknownType(t *testing.T) {
	t.Setenv(guard.WASMGuardsDirEnvVar, "")

	cfg := &config.Config{
		Servers: map[string]*config.ServerConfig{
			"github": {Type: "http", Guard: "unregistered-guard"},
		},
		Guards: map[string]*config.GuardConfig{}, // empty – guard name not present
	}
	us := newMinimalUnifiedServerForGuardTest(cfg)

	err := us.registerGuard("github")

	require.NoError(t, err)
	assert.Equal(t, "noop", us.guardRegistry.Get("github").Name())
}

// TestRegisterGuard_GuardNameSet_NoGuardConfig_RegisteredType exercises the path
// where the Guard name is not in cfg.Guards but IS registered via RegisterGuardType.
// The guard returned by the factory should be registered.
func TestRegisterGuard_GuardNameSet_NoGuardConfig_RegisteredType(t *testing.T) {
	t.Setenv(guard.WASMGuardsDirEnvVar, "")

	const guardTypeName = "test-registered-guard-type"

	// Register a temporary custom guard factory
	guard.RegisterGuardType(guardTypeName, func() (guard.Guard, error) {
		return guard.NewNoopGuard(), nil // factory returns a noop-like guard
	})

	cfg := &config.Config{
		Servers: map[string]*config.ServerConfig{
			"github": {Type: "http", Guard: guardTypeName},
		},
		// Guards map absent – factory path will be used
	}
	us := newMinimalUnifiedServerForGuardTest(cfg)

	err := us.registerGuard("github")

	require.NoError(t, err)
	// The guard registered via factory was used; noop guard was returned by factory
	registeredGuard := us.guardRegistry.Get("github")
	require.NotNil(t, registeredGuard)
}

// ─── registerGuard: write-sink policy path ───────────────────────────────────

// TestRegisterGuard_WriteSinkPolicy_CreatesWriteSinkGuard verifies that when the
// server's resolved guard policy is a write-sink policy (lines 633-636), a
// WriteSinkGuard is registered instead of a noop guard.
func TestRegisterGuard_WriteSinkPolicy_CreatesWriteSinkGuard(t *testing.T) {
	t.Setenv(guard.WASMGuardsDirEnvVar, "")

	cfg := &config.Config{
		Servers: map[string]*config.ServerConfig{
			"safe-outputs": {Type: "http", URL: "https://safe.example.com/mcp"},
		},
		// Global write-sink policy: resolveWriteSinkPolicy will return this
		GuardPolicy: &config.GuardPolicy{
			WriteSink: &config.WriteSinkPolicy{
				Accept: []string{"*"},
			},
		},
	}
	us := newMinimalUnifiedServerForGuardTest(cfg)

	err := us.registerGuard("safe-outputs")

	require.NoError(t, err)
	registeredGuard := us.guardRegistry.Get("safe-outputs")
	require.NotNil(t, registeredGuard)
	assert.Equal(t, "write-sink", registeredGuard.Name(),
		"write-sink policy should create a WriteSinkGuard")
}

// TestRegisterGuard_WriteSinkPolicy_NonSafeOutputs_DefaultsSinkVisibilityPublic
// covers the "security-by-default" branch in registerGuard (guard_init.go:70-74):
// when a non-safe-outputs server has a write-sink policy with no explicit
// sink-visibility configured, and the server is not exempted, registerGuard
// must default effectiveVisibility to "public" before constructing the
// WriteSinkGuard. Using a serverID other than "safe-outputs"/"safeoutputs"
// ensures guard.IsSafeOutputsServer returns false, and omitting
// SinkVisibilityExemptServers/ForcePublicRepos=false ensures
// isServerExemptFromSinkVisibility also returns false, so this branch (rather
// than the safe-outputs safety net at lines 83-89) is the one exercised.
func TestRegisterGuard_WriteSinkPolicy_NonSafeOutputs_DefaultsSinkVisibilityPublic(t *testing.T) {
	t.Setenv(guard.WASMGuardsDirEnvVar, "")
	t.Setenv("GITHUB_REPOSITORY", "")

	cfg := &config.Config{
		Servers: map[string]*config.ServerConfig{
			"external-sink": {
				Type: "http",
				GuardPolicies: map[string]interface{}{
					"write-sink": map[string]interface{}{
						"accept": []interface{}{"*"},
						// sink-visibility intentionally omitted.
					},
				},
			},
		},
	}
	us := newMinimalUnifiedServerForGuardTest(cfg)

	err := us.registerGuard("external-sink")

	require.NoError(t, err)
	registeredGuard := us.guardRegistry.Get("external-sink")
	require.NotNil(t, registeredGuard)
	writeSinkGuard, ok := registeredGuard.(*guard.WriteSinkGuard)
	require.True(t, ok, "expected a WriteSinkGuard to be registered")
	assert.Equal(t, guard.SinkVisibilityPublic, writeSinkGuard.SinkVisibility(),
		"non-safe-outputs write-sink server with no configured sink-visibility should default to public")
}

// TestRegisterGuard_WriteSinkPolicy_MultipleAcceptPatterns ensures write-sink guard
// creation works correctly with multiple accept patterns.
func TestRegisterGuard_WriteSinkPolicy_MultipleAcceptPatterns(t *testing.T) {
	t.Setenv(guard.WASMGuardsDirEnvVar, "")

	cfg := &config.Config{
		Servers: map[string]*config.ServerConfig{
			"safe-outputs": {Type: "http"},
		},
		GuardPolicy: &config.GuardPolicy{
			WriteSink: &config.WriteSinkPolicy{
				Accept: []string{"private:myorg/repo1", "private:myorg/repo2"},
			},
		},
	}
	us := newMinimalUnifiedServerForGuardTest(cfg)

	err := us.registerGuard("safe-outputs")

	require.NoError(t, err)
	registeredGuard := us.guardRegistry.Get("safe-outputs")
	require.NotNil(t, registeredGuard)
	assert.Equal(t, "write-sink", registeredGuard.Name())
}

// ─── registerGuard: policy validation error ──────────────────────────────────

// TestRegisterGuard_InvalidPolicy_ReturnsError verifies that when resolveGuardPolicy
// returns an error (invalid AllowOnly policy), registerGuard propagates the error.
// NOTE: The guard must be non-noop because requireGuardPolicyIfGuardEnabled
// short-circuits for noop guards without validating the policy (by design).
func TestRegisterGuard_InvalidPolicy_ReturnsError(t *testing.T) {
	t.Setenv(guard.WASMGuardsDirEnvVar, "")

	// Register a non-noop guard type so the policy validation path is reached.
	const guardType = "test-non-noop-for-invalid-policy"
	guard.RegisterGuardType(guardType, func() (guard.Guard, error) {
		return guard.NewWriteSinkGuard([]string{"*"}), nil
	})

	cfg := &config.Config{
		Servers: map[string]*config.ServerConfig{
			"github": {Type: "http", Guard: "my-guard"},
		},
		Guards: map[string]*config.GuardConfig{
			"my-guard": {Type: guardType},
		},
		// Invalid global policy: min-integrity value is not recognised
		GuardPolicy: &config.GuardPolicy{
			AllowOnly: &config.AllowOnlyPolicy{
				MinIntegrity: "not-a-real-level",
				Repos:        "public",
			},
		},
	}
	us := newMinimalUnifiedServerForGuardTest(cfg)

	err := us.registerGuard("github")

	require.Error(t, err, "invalid policy should propagate as an error")
}

// ─── registerGuard: WASM guards directory integration ────────────────────────

// TestRegisterGuard_WasmDirNotSet_UsesConfigGuard verifies that when the
// MCP_GATEWAY_WASM_GUARDS_DIR env var is empty (the default), no WASM discovery
// occurs and the function falls through to the guard config path.
func TestRegisterGuard_WasmDirNotSet_UsesConfigGuard(t *testing.T) {
	t.Setenv(guard.WASMGuardsDirEnvVar, "")

	cfg := &config.Config{
		Servers: map[string]*config.ServerConfig{
			"github": {Type: "http", Guard: ""},
		},
	}
	us := newMinimalUnifiedServerForGuardTest(cfg)

	err := us.registerGuard("github")

	require.NoError(t, err)
	assert.Equal(t, "noop", us.guardRegistry.Get("github").Name(),
		"no WASM dir and no guard config should yield a noop guard")
}

// TestRegisterGuard_WasmDirSet_ServerSubdirMissing verifies that when the WASM
// guards root directory exists but has no subdirectory for the given serverID, the
// function falls through to the guard config path without error (line 738-739).
func TestRegisterGuard_WasmDirSet_ServerSubdirMissing(t *testing.T) {
	rootDir := t.TempDir()
	t.Setenv(guard.WASMGuardsDirEnvVar, rootDir)

	cfg := &config.Config{
		Servers: map[string]*config.ServerConfig{
			"github": {Type: "http", Guard: ""},
		},
	}
	us := newMinimalUnifiedServerForGuardTest(cfg)

	err := us.registerGuard("github")

	require.NoError(t, err)
	assert.Equal(t, "noop", us.guardRegistry.Get("github").Name(),
		"missing server subdirectory should fall through to noop guard")
}

// TestRegisterGuard_WasmDirSet_InvalidWasmFile_FallsBackToConfigGuard verifies that
// when a WASM file is found (lines 620-628) but guard.NewWasmGuard fails to load it
// (the file is not a valid WASM binary), g stays nil and the function continues to
// check the guard config, eventually ending with a noop.
func TestRegisterGuard_WasmDirSet_InvalidWasmFile_FallsBackToConfigGuard(t *testing.T) {
	rootDir := t.TempDir()
	t.Setenv(guard.WASMGuardsDirEnvVar, rootDir)

	// Create a WASM file with invalid content so NewWasmGuard fails
	serverDir := filepath.Join(rootDir, "github")
	require.NoError(t, os.MkdirAll(serverDir, 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(serverDir, "invalid.wasm"),
		[]byte("this is not a valid WASM binary"),
		0o644,
	))

	cfg := &config.Config{
		Servers: map[string]*config.ServerConfig{
			"github": {Type: "http", Guard: ""},
		},
	}
	us := newMinimalUnifiedServerForGuardTest(cfg)

	err := us.registerGuard("github")

	// WASM load failure is a warning, not an error – falls back gracefully
	require.NoError(t, err)
	assert.Equal(t, "noop", us.guardRegistry.Get("github").Name(),
		"invalid WASM file should fall back to noop guard")
}

// TestRegisterGuard_WasmDirSet_ValidWasmFile_LoadsDiscoveredGuard covers the
// success branch in registerGuard (guard_init.go:56-58) where guard.FindGuardFile
// discovers a valid per-server WASM guard under $MCP_GATEWAY_WASM_GUARDS_DIR and
// guard.NewWasmGuard successfully loads it. This differs from
// TestCreateGuardFromConfig_WasmType_Success_ViaRegisterGuard, which exercises
// the wasm guard loaded via cfg.Guards / serverCfg.Guard — here the guard is
// discovered purely via the WASM guards directory convention, with no
// cfg.Guards entry and no serverCfg.Guard name, so g is populated by the
// "else" branch at the top of registerGuard rather than createGuardFromConfigForServer.
//
// A non-"github" serverID is used so discovery cannot be satisfied by the
// baked-in container guard at guard.ContainerGuardWasmPath, which
// guard.FindGuardFile checks first for the "github" server. GITHUB_REPOSITORY
// is cleared so no repo-visibility API request is attempted.
func TestRegisterGuard_WasmDirSet_ValidWasmFile_LoadsDiscoveredGuard(t *testing.T) {
	const serverID = "discovered-wasm-server"

	rootDir := t.TempDir()
	t.Setenv(guard.WASMGuardsDirEnvVar, rootDir)
	t.Setenv("GITHUB_REPOSITORY", "")

	serverDir := filepath.Join(rootDir, serverID)
	require.NoError(t, os.MkdirAll(serverDir, 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(serverDir, "valid.wasm"),
		fullGuardWasm,
		0o644,
	))

	cfg := &config.Config{
		Servers: map[string]*config.ServerConfig{
			serverID: {
				Type: "http",
				GuardPolicies: map[string]interface{}{
					"allow-only": map[string]interface{}{
						"repos":         "public",
						"min-integrity": "none",
					},
				},
			},
		},
	}
	us := newMinimalUnifiedServerForGuardTest(cfg)

	err := us.registerGuard(serverID)

	require.NoError(t, err)
	registeredGuard := us.guardRegistry.Get(serverID)
	require.NotNil(t, registeredGuard)
	wasmGuard, ok := registeredGuard.(*guard.WasmGuard)
	require.True(t, ok, "expected the discovered WASM guard to be registered")
	t.Cleanup(func() { require.NoError(t, wasmGuard.Close(t.Context())) })
}

// TestRegisterGuard_WasmDirSet_ReadDirError_WarnsAndContinues covers the error
// branch (line 619) inside findServerWASMGuardFile where the server path exists
// as a regular file rather than a directory, causing ReadDir to fail.  The error
// is logged as a WARNING and registerGuard continues with the guard config path.
func TestRegisterGuard_WasmDirSet_ReadDirError_WarnsAndContinues(t *testing.T) {
	rootDir := t.TempDir()
	t.Setenv(guard.WASMGuardsDirEnvVar, rootDir)

	// Write a *file* at the server directory path to force ReadDir to fail
	serverPath := filepath.Join(rootDir, "github")
	require.NoError(t, os.WriteFile(serverPath, []byte("not-a-directory"), 0o644))

	cfg := &config.Config{
		Servers: map[string]*config.ServerConfig{
			"github": {Type: "http", Guard: ""},
		},
	}
	us := newMinimalUnifiedServerForGuardTest(cfg)

	err := us.registerGuard("github")

	// A read-dir error for the WASM guard is a WARNING, not a fatal error
	require.NoError(t, err)
	assert.Equal(t, "noop", us.guardRegistry.Get("github").Name(),
		"read-dir error on WASM path should fall back to noop guard")
}

// ─── registerGuard: guard config found with Guard in cfg.Guards ──────────────

// TestRegisterGuard_GuardConfigFound_NoopType_GlobalAllowOnlyPolicy verifies the
// interaction between guard config discovery and global allow-only policy.
// A "noop" guard from config is returned by createGuardFromConfigForServer, and since it is
// "noop", requireGuardPolicyIfGuardEnabled returns it without policy validation.
func TestRegisterGuard_GuardConfigFound_NoopType_GlobalAllowOnlyPolicy(t *testing.T) {
	t.Setenv(guard.WASMGuardsDirEnvVar, "")

	cfg := &config.Config{
		Servers: map[string]*config.ServerConfig{
			"github": {Type: "http", Guard: "my-guard"},
		},
		Guards: map[string]*config.GuardConfig{
			"my-guard": {Type: "noop"},
		},
		GuardPolicy: &config.GuardPolicy{
			AllowOnly: &config.AllowOnlyPolicy{
				MinIntegrity: config.IntegrityNone,
				Repos:        "public",
			},
		},
	}
	us := newMinimalUnifiedServerForGuardTest(cfg)

	err := us.registerGuard("github")

	require.NoError(t, err)
	// noop guard is returned as-is by requireGuardPolicyIfGuardEnabled
	assert.Equal(t, "noop", us.guardRegistry.Get("github").Name())
}

// TestRegisterGuard_GuardNameSet_NilGuardsMap covers line 646 where cfg.Guards is
// nil – hasGuardCfg will be false so the registered-type path (line 658) is taken.
// Since the guard name is not registered, it falls back to noop.
func TestRegisterGuard_GuardNameSet_NilGuardsMap(t *testing.T) {
	t.Setenv(guard.WASMGuardsDirEnvVar, "")

	cfg := &config.Config{
		Servers: map[string]*config.ServerConfig{
			"github": {Type: "http", Guard: "some-guard"},
		},
		Guards: nil,
	}
	us := newMinimalUnifiedServerForGuardTest(cfg)

	err := us.registerGuard("github")

	require.NoError(t, err)
	assert.Equal(t, "noop", us.guardRegistry.Get("github").Name(),
		"nil Guards map with unregistered guard name should fall back to noop")
}

// ─── createGuardFromConfigForServer direct tests ─────────────────────────────

// TestCreateGuardFromConfig_Noop verifies the "noop" type branch returns a noop guard.
func TestCreateGuardFromConfig_Noop(t *testing.T) {
	us := newMinimalUnifiedServerForGuardTest(&config.Config{})

	g, err := us.createGuardFromConfigForServer("", "my-guard", &config.GuardConfig{Type: "noop"})

	require.NoError(t, err)
	require.NotNil(t, g)
	assert.Equal(t, "noop", g.Name())
}

// TestCreateGuardFromConfig_EmptyType verifies the empty-type branch also returns
// a noop guard (the "noop" and "" cases share a single switch arm).
func TestCreateGuardFromConfig_EmptyType(t *testing.T) {
	us := newMinimalUnifiedServerForGuardTest(&config.Config{})

	g, err := us.createGuardFromConfigForServer("", "my-guard", &config.GuardConfig{Type: ""})

	require.NoError(t, err)
	require.NotNil(t, g)
	assert.Equal(t, "noop", g.Name())
}

// TestCreateGuardFromConfig_WasmType_EmptyPath verifies the wasm branch returns an
// error when cfg.Path is empty (line 775-777 in unified.go).
func TestCreateGuardFromConfig_WasmType_EmptyPath(t *testing.T) {
	us := newMinimalUnifiedServerForGuardTest(&config.Config{})

	g, err := us.createGuardFromConfigForServer("", "wasm-guard", &config.GuardConfig{Type: "wasm", Path: ""})

	require.Error(t, err)
	assert.Nil(t, g)
	assert.ErrorContains(t, err, "requires a 'path' field")
}

// TestCreateGuardFromConfig_WasmType_InvalidPath verifies the wasm branch returns an
// error when cfg.Path points to an invalid / non-existent WASM binary (line 782-784).
func TestCreateGuardFromConfig_WasmType_InvalidPath(t *testing.T) {
	us := newMinimalUnifiedServerForGuardTest(&config.Config{})

	// Use a temp file with garbage content so NewWasmGuard fails
	tmpFile, err := os.CreateTemp("", "invalid-*.wasm")
	require.NoError(t, err)
	defer os.Remove(tmpFile.Name())
	_, err = tmpFile.WriteString("this is not valid WASM")
	require.NoError(t, err)
	require.NoError(t, tmpFile.Close())

	g, err := us.createGuardFromConfigForServer("", "wasm-guard", &config.GuardConfig{
		Type: "wasm",
		Path: tmpFile.Name(),
	})

	require.Error(t, err)
	assert.Nil(t, g)
	assert.ErrorContains(t, err, "failed to load WASM guard")
}

// TestCreateGuardFromConfig_Default_UnknownType verifies the default branch for an
// unregistered guard type returns an error from guard.CreateGuard (line 790).
func TestCreateGuardFromConfig_Default_UnknownType(t *testing.T) {
	us := newMinimalUnifiedServerForGuardTest(&config.Config{})

	g, err := us.createGuardFromConfigForServer("", "my-guard", &config.GuardConfig{Type: "does-not-exist"})

	require.Error(t, err)
	assert.Nil(t, g)
	assert.ErrorContains(t, err, "unknown guard type")
}

// TestCreateGuardFromConfig_Default_RegisteredType verifies the default branch
// succeeds when the guard type name has been registered via RegisterGuardType.
func TestCreateGuardFromConfig_Default_RegisteredType(t *testing.T) {
	const customType = "test-custom-type-direct"

	guard.RegisterGuardType(customType, func() (guard.Guard, error) {
		return guard.NewNoopGuard(), nil
	})

	us := newMinimalUnifiedServerForGuardTest(&config.Config{})

	g, err := us.createGuardFromConfigForServer("", "my-guard", &config.GuardConfig{Type: customType})

	require.NoError(t, err)
	require.NotNil(t, g)
}

// fullGuardWasm is a minimal valid WASM module exporting all three required
// guard functions (label_resource, label_response, label_agent) plus memory;
// every function returns i32.const 0 (empty result). This is the smallest
// module that satisfies guard.NewWasmGuard's export/signature validation, so
// it exercises the success path of the "wasm" branch in createGuardFromConfigForServer
// (previously 0% covered: NewWasmGuard succeeds, logger.LogInfo is called, and
// the created guard + nil error are returned).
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

// TestCreateGuardFromConfig_WasmType_Success verifies that the "wasm" branch in
// createGuardFromConfigForServer succeeds end-to-end when cfg.Path points to a valid WASM
// guard module: NewWasmGuard must succeed, and createGuardFromConfigForServer must return
// the created guard with a nil error (the previously uncovered success path,
// including the logger.LogInfo call at that line).
func TestCreateGuardFromConfig_WasmType_Success(t *testing.T) {
	tmpFile, err := os.CreateTemp(t.TempDir(), "full-guard-*.wasm")
	require.NoError(t, err)
	_, err = tmpFile.Write(fullGuardWasm)
	require.NoError(t, err)
	require.NoError(t, tmpFile.Close())

	us := newMinimalUnifiedServerForGuardTest(&config.Config{})

	g, err := us.createGuardFromConfigForServer("", "wasm-guard", &config.GuardConfig{
		Type: "wasm",
		Path: tmpFile.Name(),
	})

	require.NoError(t, err)
	require.NotNil(t, g)
	wasmGuard, ok := g.(*guard.WasmGuard)
	require.True(t, ok)
	t.Cleanup(func() { require.NoError(t, wasmGuard.Close(t.Context())) })
	assert.Equal(t, "wasm-guard", g.Name())
}

// TestCreateGuardFromConfig_WasmType_Success_ViaRegisterGuard verifies the same
// success path but exercised through the higher-level registerGuard entry point,
// confirming the guard created from a valid WASM module is registered correctly
// and is not replaced by a noop guard.
func TestCreateGuardFromConfig_WasmType_Success_ViaRegisterGuard(t *testing.T) {
	t.Setenv(guard.WASMGuardsDirEnvVar, "")

	tmpFile, err := os.CreateTemp(t.TempDir(), "full-guard-*.wasm")
	require.NoError(t, err)
	_, err = tmpFile.Write(fullGuardWasm)
	require.NoError(t, err)
	require.NoError(t, tmpFile.Close())

	cfg := &config.Config{
		Servers: map[string]*config.ServerConfig{
			"github": {
				Type:  "http",
				Guard: "wasm-guard",
				GuardPolicies: map[string]interface{}{
					"allow-only": map[string]interface{}{
						"repos":         "public",
						"min-integrity": "none",
					},
				},
			},
		},
		Guards: map[string]*config.GuardConfig{
			"wasm-guard": {Type: "wasm", Path: tmpFile.Name()},
		},
	}
	us := newMinimalUnifiedServerForGuardTest(cfg)

	err = us.registerGuard("github")

	require.NoError(t, err)
	registeredGuard := us.guardRegistry.Get("github")
	require.NotNil(t, registeredGuard)
	wasmGuard, ok := registeredGuard.(*guard.WasmGuard)
	require.True(t, ok)
	t.Cleanup(func() { require.NoError(t, wasmGuard.Close(t.Context())) })
	assert.Equal(t, "wasm-guard", registeredGuard.Name())
}

func TestRegisterGuard_RetainsWasmForPerAgentAllowOnlyPolicies(t *testing.T) {
	t.Setenv(guard.WASMGuardsDirEnvVar, "")

	tmpFile, err := os.CreateTemp(t.TempDir(), "full-guard-*.wasm")
	require.NoError(t, err)
	_, err = tmpFile.Write(fullGuardWasm)
	require.NoError(t, err)
	require.NoError(t, tmpFile.Close())

	allowOnly := &config.AllowOnlyPolicy{Repos: "public", MinIntegrity: "none"}
	cfg := &config.Config{
		Gateway: &config.GatewayConfig{
			AgentIDs: []string{"primary", "enclave"},
			AgentPolicies: map[string]*config.AgentPolicy{
				"primary": {Servers: []string{"github"}, AllowOnly: allowOnly},
				"enclave": {Servers: []string{"github"}, AllowOnly: allowOnly},
			},
		},
		Servers: map[string]*config.ServerConfig{
			"github": {Type: "http", Guard: "wasm-guard"},
		},
		Guards: map[string]*config.GuardConfig{
			"wasm-guard": {Type: "wasm", Path: tmpFile.Name()},
		},
	}
	us := newMinimalUnifiedServerForGuardTest(cfg)

	require.NoError(t, us.registerGuard("github"))
	registeredGuard := us.guardRegistry.Get("github")
	wasmGuard, ok := registeredGuard.(*guard.WasmGuard)
	require.True(t, ok, "per-agent allow-only policies require the configured guard")
	t.Cleanup(func() { require.NoError(t, wasmGuard.Close(t.Context())) })
}
