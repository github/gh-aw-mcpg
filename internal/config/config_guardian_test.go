package config

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func validGuardianConfig() *GuardianConfig {
	return &GuardianConfig{
		Endpoint:  "https://guardian.example.com/inspect",
		SecretEnv: "GUARDIAN_TEST_SECRET",
		KeyID:     "deployment-key",
	}
}

func TestGuardianHeaderForwardsCredentials(t *testing.T) {
	const secret = "classified-credential"
	encoded := base64.StdEncoding.EncodeToString([]byte("user:" + secret))
	noPassword := base64.StdEncoding.EncodeToString([]byte(secret))
	t.Setenv("GUARDIAN_HEADER_NAME", "Proxy-Authorization")
	t.Setenv("GUARDIAN_HEADER_VALUE", encoded)
	t.Setenv("GUARDIAN_MISSING_ALIAS", "")
	require.NoError(t, os.Unsetenv("GUARDIAN_MISSING_ALIAS"))
	policy := guardianCredentialPolicy{values: []string{secret}}
	tests := []struct {
		name    string
		header  string
		value   string
		forward bool
	}{
		{"basic", "Authorization", "Basic " + encoded, true},
		{"proxy and whitespace", "proxy-authorization", "\tbAsIc  " + encoded + " \t", true},
		{"no password", "Authorization", "Basic " + noPassword, true},
		{"expanded name and value", "${GUARDIAN_HEADER_NAME}", "Basic ${GUARDIAN_HEADER_VALUE}", true},
		{"missing alias resolves to empty", "Authorization", "Basic ${GUARDIAN_MISSING_ALIAS}${GUARDIAN_HEADER_VALUE}", true},
		{"direct bearer", "Authorization", "Bearer " + secret, true},
		{"direct other header", "X-Custom", secret, true},
		{"other scheme", "Authorization", "Bearer " + encoded, false},
		{"wrong header", "X-Authorization", "Basic " + encoded, false},
		{"invalid basic", "Authorization", "Basic !!!", false},
		{"bare token", "Authorization", encoded, false},
		{"extra field", "Authorization", "Basic " + encoded + " extra", false},
		{"unrelated basic", "Authorization", "Basic " + base64.StdEncoding.EncodeToString([]byte("user:ordinary")), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.forward, policy.headerForwardsCredentials(tt.header, tt.value))
		})
	}
}

func TestGuardianConfigValidation(t *testing.T) {
	tests := []struct {
		name   string
		change func(*GuardianConfig)
		want   string
	}{
		{"defaults", func(g *GuardianConfig) {}, ""},
		{"minimum timeout", func(g *GuardianConfig) { g.TimeoutMS = 1 }, ""},
		{"maximum timeout", func(g *GuardianConfig) { g.TimeoutMS = 300000 }, ""},
		{"negative timeout", func(g *GuardianConfig) { g.TimeoutMS = -1 }, "timeoutMs"},
		{"excessive timeout", func(g *GuardianConfig) { g.TimeoutMS = 300001 }, "timeoutMs"},
		{"supported protocol", func(g *GuardianConfig) { g.ProtocolVersion = "0.1.0" }, ""},
		{"unsupported protocol", func(g *GuardianConfig) { g.ProtocolVersion = "1.0.0" }, "protocolVersion"},
		{"missing secret", func(g *GuardianConfig) { g.SecretEnv = "" }, "secretEnv"},
		{"secret value instead of name", func(g *GuardianConfig) { g.SecretEnv = "secret-value!" }, "secretEnv"},
		{"expanded secret reference", func(g *GuardianConfig) { g.SecretEnv = "${GUARDIAN_TEST_SECRET}" }, "secretEnv"},
		{"invalid token reference", func(g *GuardianConfig) { g.TokenEnv = "9TOKEN" }, "tokenEnv"},
		{"valid env names", func(g *GuardianConfig) { g.SecretEnv = "_secret_123"; g.TokenEnv = "Token_123" }, ""},
		{"missing key", func(g *GuardianConfig) { g.KeyID = "" }, "keyId"},
		{"blank key", func(g *GuardianConfig) { g.KeyID = "  " }, "keyId"},
		{"relative ca file", func(g *GuardianConfig) { g.CACertFile = "ca.pem" }, "caCertFile"},
		{"absolute ca file", func(g *GuardianConfig) { g.CACertFile = "/deployment/ca.pem" }, ""},
		{"duplicate scope", func(g *GuardianConfig) { g.Servers = []string{"github", "github"} }, "duplicate"},
		{"wildcard scope", func(g *GuardianConfig) { g.Servers = []string{"*"} }, "wildcards"},
		{"pattern scope", func(g *GuardianConfig) { g.Servers = []string{"git?"} }, "wildcards"},
		{"empty scope item", func(g *GuardianConfig) { g.Servers = []string{""} }, "explicit"},
		{"blank scope item", func(g *GuardianConfig) { g.Servers = []string{" "} }, "explicit"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := validGuardianConfig()
			tt.change(g)
			err := g.Validate()
			if tt.want != "" {
				require.ErrorContains(t, err, tt.want)
				return
			}
			require.NoError(t, err)
			assert.Positive(t, g.TimeoutMS)
			assert.Equal(t, GuardianProtocolVersion, g.ProtocolVersion)
		})
	}
}

func TestGuardianEndpointValidation(t *testing.T) {
	tests := []struct {
		name     string
		endpoint string
		valid    bool
	}{
		{"https DNS", "https://guardian.example.com/inspect", true},
		{"https IPv4", "https://192.0.2.1:443/inspect", true},
		{"https IPv6", "https://[2001:db8::1]:443/inspect", true},
		{"http IPv4 loopback", "http://127.0.0.1:8080/inspect", true},
		{"http loopback range", "http://127.1.2.3/inspect", true},
		{"http IPv6 loopback", "http://[::1]:8080/inspect", true},
		{"https localhost", "https://localhost/inspect", true},
		{"https trailing dot", "https://guardian.example.com./inspect", true},
		{"missing", "", false},
		{"relative", "/inspect", false},
		{"missing host", "https:///inspect", false},
		{"http DNS localhost", "http://localhost:8080/inspect", false},
		{"http public DNS", "http://guardian.example.com/inspect", false},
		{"http nonloopback IP", "http://192.0.2.1/inspect", false},
		{"http wildcard IP", "http://0.0.0.0/inspect", false},
		{"http IPv6 nonloopback", "http://[::2]/inspect", false},
		{"unsupported scheme", "ftp://127.0.0.1/inspect", false},
		{"userinfo", "https://user@guardian.example.com/inspect", false},
		{"token query", "https://guardian.example.com/inspect?token=private-value", false},
		{"arbitrary query", "https://guardian.example.com/inspect?mode=inspect", false},
		{"empty query", "https://guardian.example.com/inspect?", false},
		{"fragment", "https://guardian.example.com/inspect#private-value", false},
		{"empty fragment", "https://guardian.example.com/inspect#", false},
		{"empty port", "https://guardian.example.com:/inspect", false},
		{"invalid port", "https://guardian.example.com:abc/inspect", false},
		{"zero port", "https://guardian.example.com:0/inspect", false},
		{"large port", "https://guardian.example.com:65536/inspect", false},
		{"underscore hostname", "https://guardian_example.com/inspect", false},
		{"empty DNS label", "https://guardian..example.com/inspect", false},
		{"leading hyphen", "https://-guardian.example.com/inspect", false},
		{"trailing hyphen", "https://guardian-.example.com/inspect", false},
		{"host whitespace", "https://guardian example.com/inspect", false},
		{"malformed escape", "https://guardian.example.com/%zz-private-value", false},
		{"bracketed DNS", "https://[guardian.example.com]:443/inspect", false},
		{"bracketed IPv4", "https://[127.0.0.1]/inspect", false},
		{"unbracketed IPv6", "https://::1:443/inspect", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateGuardianEndpoint(tt.endpoint)
			if tt.valid {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
				assert.NotContains(t, err.Error(), "private-value")
			}
		})
	}
}

func TestGuardianScopeValidation(t *testing.T) {
	cfg := &Config{Servers: map[string]*ServerConfig{"github": {}, "memory": {}}}
	require.NoError(t, cfg.ValidateGuardian())
	cfg.Guardian = validGuardianConfig()
	require.NoError(t, cfg.ValidateGuardian())
	assert.Equal(t, DefaultGuardianTimeoutMS, cfg.Guardian.TimeoutMS)
	assert.Nil(t, cfg.Guardian.InspectResults)
	assert.False(t, cfg.Guardian.IncludePayloads)

	cfg.Guardian.Servers = []string{"github", "memory"}
	require.NoError(t, cfg.ValidateGuardian())
	cfg.Guardian.Servers = []string{"github", "github", "*"}
	require.ErrorContains(t, cfg.ValidateGuardian(), "duplicate server IDs")
	cfg.Guardian.Servers = []string{"*", "github", "github"}
	require.ErrorContains(t, cfg.ValidateGuardian(), "without wildcards")
	cfg.Guardian.Servers = []string{"unknown"}
	require.ErrorContains(t, cfg.ValidateGuardian(), "configured server IDs")
	cfg.Servers["unknown"] = nil
	require.ErrorContains(t, cfg.ValidateGuardian(), "configured server IDs")
	cfg.Guardian.TimeoutMS = -1
	require.ErrorContains(t, cfg.ValidateGuardian(), "timeoutMs")
}

func TestGuardianGatewayAndRuntimeValidationParity(t *testing.T) {
	t.Setenv("GUARDIAN_TEST_SECRET", "isolated-secret")
	const agentError = "guardian deployment credentials must not be used as agent credentials"
	const runtimeError = "guardian deployment credentials must not be forwarded to MCP servers"
	tests := []struct {
		name string
		gw   *GatewayConfig
		want string
	}{
		{"nil gateway", nil, ""},
		{"safe gateway", &GatewayConfig{AgentID: "agent", ContainerRuntimeArgs: []string{"--env=OTHER=safe"}}, ""},
		{"agent ID", &GatewayConfig{AgentID: "${GUARDIAN_TEST_SECRET}"}, agentError},
		{"API key", &GatewayConfig{APIKey: "isolated-secret"}, agentError},
		{"agent IDs", &GatewayConfig{AgentIDs: []string{"agent", "${GUARDIAN_TEST_SECRET}"}}, agentError},
		{"runtime command", &GatewayConfig{ContainerRuntimeCommand: "${GUARDIAN_TEST_SECRET}"}, runtimeError},
		{"runtime argument", &GatewayConfig{ContainerRuntimeArgs: []string{"--label=isolated-secret"}}, runtimeError},
		{"runtime environment", &GatewayConfig{ContainerRuntimeArgs: []string{"-e", "GUARDIAN_TEST_SECRET"}}, runtimeError},
		{"agent before runtime", &GatewayConfig{AgentID: "${GUARDIAN_TEST_SECRET}", ContainerRuntimeArgs: []string{"-e", "GUARDIAN_TEST_SECRET"}}, agentError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &Config{Guardian: validGuardianConfig(), Gateway: tt.gw}
			stdin := &StdinConfig{Guardian: validGuardianConfig()}
			if tt.gw != nil {
				stdin.Gateway = &StdinGatewayConfig{
					AgentID: tt.gw.AgentID, APIKey: tt.gw.APIKey, AgentIDs: tt.gw.AgentIDs,
					ContainerRuntimeCommand: tt.gw.ContainerRuntimeCommand, ContainerRuntimeArgs: tt.gw.ContainerRuntimeArgs,
				}
			}
			for _, err := range []error{cfg.ValidateGuardian(), validateGuardianStdinForwarding(stdin)} {
				if tt.want == "" {
					require.NoError(t, err)
				} else {
					require.EqualError(t, err, tt.want)
				}
			}
		})
	}
}

func TestGuardianServerValidationPrecedesGatewayValidation(t *testing.T) {
	const forwardedError = "guardian deployment credentials must not be forwarded to MCP servers"
	gw := &GatewayConfig{AgentID: "${GUARDIAN_TEST_SECRET}"}
	cfg := &Config{
		Guardian: validGuardianConfig(), Gateway: gw,
		Servers: map[string]*ServerConfig{"backend": {Env: map[string]string{"GUARDIAN_TEST_SECRET": ""}}},
	}
	require.EqualError(t, cfg.ValidateGuardian(), forwardedError)
	for _, server := range []*StdinServerConfig{
		{Env: map[string]string{"GUARDIAN_TEST_SECRET": ""}},
		{Entrypoint: "${GUARDIAN_TEST_SECRET}"},
		{Container: "${GUARDIAN_TEST_SECRET}"},
		{Mounts: []string{"${GUARDIAN_TEST_SECRET}"}},
		{EntrypointArgs: []string{"${GUARDIAN_TEST_SECRET}"}},
	} {
		stdin := &StdinConfig{
			Guardian: validGuardianConfig(), Gateway: &StdinGatewayConfig{AgentID: gw.AgentID},
			MCPServers: map[string]*StdinServerConfig{"backend": server},
		}
		require.EqualError(t, validateGuardianStdinForwarding(stdin), forwardedError)
	}
}

func TestGuardianConfigUnmarshalJSON(t *testing.T) {
	tests := []struct {
		name  string
		input string
	}{
		{"unknown field", `{"endpoint":"https://guardian.example.com","secretEnv":"SECRET","keyId":"key","enabled":true}`},
		{"unknown credential field", `{"token":"private-value"}`},
		{"wrong type", `{"timeoutMs":"private-value"}`},
		{"array", `[]`},
		{"trailing object", `{} {}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var g GuardianConfig
			err := g.UnmarshalJSON([]byte(tt.input))
			require.Error(t, err)
			assert.NotContains(t, err.Error(), "private-value")
		})
	}
}

func TestGuardianLoadFromFile(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		name := "disabled"
		input := validHTTPServerTOML
		if enabled {
			name = "enabled"
			input += `
[guardian]
endpoint = "https://guardian.example.com/inspect"
token_env = "GUARDIAN_TEST_TOKEN"
secret_env = "GUARDIAN_TEST_SECRET"
key_id = "deployment-key"
timeout_ms = 0
protocol_version = "0.1.0"
servers = ["myservice"]
inspect_results = false
include_payloads = true
ca_cert_file = "/deployment/ca.pem"
`
		}
		t.Run(name, func(t *testing.T) {
			cfg, err := LoadFromFile(writeTempTOML(t, input))
			require.NoError(t, err)
			if !enabled {
				assert.Nil(t, cfg.Guardian)
				return
			}
			g := cfg.Guardian
			require.NotNil(t, g)
			assert.Equal(t, "GUARDIAN_TEST_TOKEN", g.TokenEnv)
			assert.Equal(t, "GUARDIAN_TEST_SECRET", g.SecretEnv)
			assert.Equal(t, "deployment-key", g.KeyID)
			assert.Equal(t, DefaultGuardianTimeoutMS, g.TimeoutMS)
			assert.Equal(t, GuardianProtocolVersion, g.ProtocolVersion)
			assert.Equal(t, []string{"myservice"}, g.Servers)
			require.NotNil(t, g.InspectResults)
			assert.False(t, *g.InspectResults)
			assert.True(t, g.IncludePayloads)
			assert.Equal(t, "/deployment/ca.pem", g.CACertFile)
		})
	}
}

func TestGuardianLoadFromFileRejectsInvalid(t *testing.T) {
	base := validHTTPServerTOML + `
[guardian]
endpoint = "https://guardian.example.com/inspect"
secret_env = "GUARDIAN_TEST_SECRET"
key_id = "deployment-key"
`
	for _, tt := range []struct{ name, extra, want string }{
		{"unknown field", "enabled = true", "unrecognized field"},
		{"missing server", `servers = ["missing"]`, "configured server IDs"},
		{"invalid timeout", "timeout_ms = -1", "timeoutMs"},
		{"unsupported version", `protocol_version = "0.2.0"`, "protocolVersion"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := LoadFromFile(writeTempTOML(t, base+tt.extra))
			require.ErrorContains(t, err, tt.want)
		})
	}
	_, err := LoadFromFile(writeTempTOML(t, validHTTPServerTOML+"\n[guardian]\n"))
	require.ErrorContains(t, err, "endpoint")
}

func guardianStdinJSON(t *testing.T, guardian any) string {
	t.Helper()
	input := map[string]any{
		"mcpServers": map[string]any{"myservice": map[string]any{"type": "http", "url": "https://example.com/mcp"}},
		"gateway":    map[string]any{"port": 3000, "agentId": "test-agent", "domain": "localhost"},
	}
	if guardian != nil {
		input["guardian"] = guardian
	}
	data, err := json.Marshal(input)
	require.NoError(t, err)
	return string(data)
}

func TestGuardianLoadFromStdin(t *testing.T) {
	for _, tt := range []struct {
		name     string
		guardian any
	}{
		{"omitted", nil},
		{"null", json.RawMessage("null")},
		{"enabled defaults", validGuardianConfig()},
		{"enabled explicit", map[string]any{
			"endpoint": "http://[::1]:8080/inspect", "tokenEnv": "GUARDIAN_TEST_TOKEN",
			"secretEnv": "GUARDIAN_TEST_SECRET", "keyId": "deployment-key", "timeoutMs": 1234,
			"protocolVersion": "0.1.0", "servers": []string{"myservice"},
			"inspectResults": false, "includePayloads": true, "caCertFile": "/deployment/ca.pem",
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var cfg *Config
			var err error
			stdinFromString(t, guardianStdinJSON(t, tt.guardian), func() { cfg, err = LoadFromStdin() })
			require.NoError(t, err)
			if tt.name == "omitted" || tt.name == "null" {
				assert.Nil(t, cfg.Guardian)
				return
			}
			g := cfg.Guardian
			require.NotNil(t, g)
			assert.Equal(t, "GUARDIAN_TEST_SECRET", g.SecretEnv)
			assert.Equal(t, GuardianProtocolVersion, g.ProtocolVersion)
			if tt.name == "enabled defaults" {
				assert.Equal(t, DefaultGuardianTimeoutMS, g.TimeoutMS)
				assert.Nil(t, g.InspectResults)
				assert.False(t, g.IncludePayloads)
				return
			}
			assert.Equal(t, 1234, g.TimeoutMS)
			assert.Equal(t, "GUARDIAN_TEST_TOKEN", g.TokenEnv)
			assert.Equal(t, []string{"myservice"}, g.Servers)
			require.NotNil(t, g.InspectResults)
			assert.False(t, *g.InspectResults)
			assert.True(t, g.IncludePayloads)
			assert.Equal(t, "/deployment/ca.pem", g.CACertFile)
		})
	}
}

func TestGuardianLoadFromStdinRejectsInvalid(t *testing.T) {
	for _, tt := range []struct {
		name     string
		guardian any
		want     string
	}{
		{"empty", map[string]any{}, "endpoint"},
		{"unknown", map[string]any{"enabled": true}, "unknown field"},
		{"unknown nested", map[string]any{"extra": map[string]any{"private-value": true}}, "unknown field"},
		{"invalid type", map[string]any{"timeoutMs": "private-value"}, "invalid field type"},
		{"scope", map[string]any{"endpoint": "https://guardian.example.com", "secretEnv": "SECRET", "keyId": "key", "servers": []string{"missing"}}, "configured server IDs"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var err error
			stdinFromString(t, guardianStdinJSON(t, tt.guardian), func() { _, err = LoadFromStdin() })
			require.ErrorContains(t, err, tt.want)
			assert.NotContains(t, err.Error(), "private-value")
		})
	}
}

func TestGuardianStdinConversionCopiesConfig(t *testing.T) {
	inspect := false
	g := validGuardianConfig()
	g.Servers = []string{"myservice"}
	g.InspectResults = &inspect
	stdinCfg := &StdinConfig{
		MCPServers: map[string]*StdinServerConfig{"myservice": {Type: "http", URL: "https://example.com/mcp"}},
		Guardian:   g,
	}
	cfg, err := convertStdinConfig(stdinCfg)
	require.NoError(t, err)
	require.NotNil(t, cfg.Guardian)
	assert.Equal(t, DefaultGuardianTimeoutMS, cfg.Guardian.TimeoutMS)
	assert.Equal(t, GuardianProtocolVersion, cfg.Guardian.ProtocolVersion)
	assert.Zero(t, g.TimeoutMS)
	cfg.Guardian.Servers[0] = "changed"
	*cfg.Guardian.InspectResults = true
	assert.Equal(t, []string{"myservice"}, g.Servers)
	assert.False(t, *g.InspectResults)
}

func TestGuardianDeploymentReferencesNotExpanded(t *testing.T) {
	t.Setenv("GUARDIAN_TEST_SECRET", "private-value")
	t.Setenv("GUARDIAN_TEST_ENDPOINT", "https://guardian.example.com")
	t.Setenv("GUARDIAN_TEST_AGENT", "expanded-agent")
	g := validGuardianConfig()
	g.SecretEnv = "${GUARDIAN_TEST_SECRET}"
	_, err := expandStdinVariables([]byte(guardianStdinJSON(t, g)))
	require.ErrorContains(t, err, "secretEnv")
	assert.NotContains(t, err.Error(), "private-value")

	g.SecretEnv = "GUARDIAN_TEST_SECRET"
	input := `{"guardian":{"endpoint":"https://guardian.example.com","secretEnv":"GUARDIAN_TEST_SECRET","keyId":"key"},"gateway":{"agentId":"${GUARDIAN_TEST_AGENT}"}}`
	expanded, err := expandStdinVariables([]byte(input))
	require.NoError(t, err)
	assert.Contains(t, string(expanded), "expanded-agent")
	assert.Contains(t, string(expanded), "GUARDIAN_TEST_SECRET")
	assert.NotContains(t, string(expanded), "private-value")

	g.Endpoint = "${GUARDIAN_TEST_ENDPOINT}"
	_, err = expandStdinVariables([]byte(guardianStdinJSON(t, g)))
	require.ErrorContains(t, err, "endpoint")
}

func TestGuardianRejectsDockerCredentialForwarding(t *testing.T) {
	for _, name := range []string{"GUARDIAN_TEST_SECRET", "GUARDIAN_TEST_TOKEN"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, "")
			for _, envArgs := range [][]string{
				{"-e", name}, {"--env", name}, {"--env=" + name}, {"-e" + name},
				{"-e", name + "=replacement"}, {"--env", name + "=replacement"},
				{"--env=" + name + "=replacement"}, {"-e" + name + "=replacement"},
			} {
				t.Run(strings.Join(envArgs, " "), func(t *testing.T) {
					g := validGuardianConfig()
					g.TokenEnv = "GUARDIAN_TEST_TOKEN"
					server := &ServerConfig{Type: "stdio", Args: append(append([]string{"run"}, envArgs...), "image:latest")}
					cfg := &Config{Guardian: g, Servers: map[string]*ServerConfig{"backend": server}}
					require.ErrorContains(t, cfg.ValidateGuardian(), "must not be forwarded")
					server.ContainerRuntimeArgs = server.Args[:len(server.Args)-1]
					server.Args = nil
					require.ErrorContains(t, cfg.ValidateGuardian(), "must not be forwarded")
				})
			}
		})
	}
}

func TestGuardianRejectsCredentialValuesAndAliases(t *testing.T) {
	secret := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("z", 32)))
	token := "guardian-test-bearer-value"
	t.Setenv("GUARDIAN_TEST_SECRET", secret)
	t.Setenv("GUARDIAN_TEST_TOKEN", token)
	t.Setenv("COPIED_GUARDIAN_SECRET", secret)
	for _, tt := range []struct {
		name   string
		server *ServerConfig
	}{
		{"secret Env name", &ServerConfig{Env: map[string]string{"GUARDIAN_TEST_SECRET": ""}}},
		{"token Env name", &ServerConfig{Env: map[string]string{"GUARDIAN_TEST_TOKEN": "replacement"}}},
		{"renamed secret Env", &ServerConfig{Env: map[string]string{"OTHER": "${GUARDIAN_TEST_SECRET}"}}},
		{"expanded Env key", &ServerConfig{Env: map[string]string{"${GUARDIAN_TEST_SECRET}": "harmless"}}},
		{"literal secret Env", &ServerConfig{Env: map[string]string{"OTHER": secret}}},
		{"literal token Env", &ServerConfig{Env: map[string]string{"OTHER": token}}},
		{"alias Env", &ServerConfig{Env: map[string]string{"OTHER": "${COPIED_GUARDIAN_SECRET}"}}},
		{"alias passthrough Env", &ServerConfig{Env: map[string]string{"COPIED_GUARDIAN_SECRET": ""}}},
		{"literal bearer header", &ServerConfig{Type: "http", Headers: map[string]string{"Authorization": "Bearer " + token}}},
		{"secret header", &ServerConfig{Type: "http", Headers: map[string]string{"X-Copied": secret}}},
		{"renamed header", &ServerConfig{Type: "http", Headers: map[string]string{"X-Copied": "${GUARDIAN_TEST_SECRET}"}}},
		{"expanded header name", &ServerConfig{Type: "http", Headers: map[string]string{"${GUARDIAN_TEST_SECRET}": "harmless"}}},
		{"alias header", &ServerConfig{Type: "http", Headers: map[string]string{"X-Copied": "${COPIED_GUARDIAN_SECRET}"}}},
		{"literal argument", &ServerConfig{Args: []string{"run", "image:latest", "--token=" + token}}},
		{"secret argument", &ServerConfig{Args: []string{"run", "image:latest", secret}}},
		{"renamed argument", &ServerConfig{Args: []string{"run", "image:latest", "${GUARDIAN_TEST_SECRET}"}}},
		{"aliased argument", &ServerConfig{Args: []string{"run", "image:latest", "${COPIED_GUARDIAN_SECRET}"}}},
		{"Docker copied Env value", &ServerConfig{Args: []string{"run", "-e", "OTHER=" + secret, "image:latest"}}},
		{"Docker aliased Env", &ServerConfig{Args: []string{"run", "--env=COPIED_GUARDIAN_SECRET", "image:latest"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			g := validGuardianConfig()
			g.TokenEnv = "GUARDIAN_TEST_TOKEN"
			// Credential isolation is not limited to observed server scope.
			g.Servers = []string{"observed"}
			cfg := &Config{Guardian: g, Servers: map[string]*ServerConfig{"backend": tt.server, "observed": {}}}
			err := cfg.ValidateGuardian()
			require.ErrorContains(t, err, "must not be forwarded")
			assert.NotContains(t, err.Error(), secret)
			assert.NotContains(t, err.Error(), token)
			cfg.Guardian = nil
			require.NoError(t, cfg.ValidateGuardian())
		})
	}
}

func TestGuardianCredentialForwardingExactNames(t *testing.T) {
	t.Setenv("GUARDIAN_TEST_SECRET", "")
	g := validGuardianConfig()
	for _, args := range [][]string{
		{"run", "-e", "GUARDIAN_TEST_SECRET_SUFFIX", "image:latest"},
		{"run", "--env=PREFIX_GUARDIAN_TEST_SECRET", "image:latest"},
		{"run", "-eGUARDIAN_TEST_SECRET_SUFFIX=harmless", "image:latest"},
		{"run", "image:latest", "--env", "GUARDIAN_TEST_SECRET"},
	} {
		cfg := &Config{Guardian: g, Servers: map[string]*ServerConfig{
			"backend": {Args: args, Env: map[string]string{"GUARDIAN_TEST_SECRET_SUFFIX": "harmless"},
				Headers: map[string]string{"X-Note": "GUARDIAN_TEST_SECRET is an environment name"}},
		}}
		require.NoError(t, cfg.ValidateGuardian())
	}
	cfg := &Config{Guardian: g, Gateway: &GatewayConfig{AgentID: "ordinary-agent"},
		Servers: map[string]*ServerConfig{"backend": {Env: map[string]string{"EMPTY": ""}}}}
	require.NoError(t, cfg.ValidateGuardian())
	cfg.Servers["backend"].Env["OTHER"] = "${GUARDIAN_TEST_SECRET}"
	require.ErrorContains(t, cfg.ValidateGuardian(), "must not be forwarded")
}

func TestGuardianLoadersRejectCredentialForwarding(t *testing.T) {
	t.Setenv("GUARDIAN_TEST_SECRET", base64.StdEncoding.EncodeToString([]byte(strings.Repeat("z", 32))))
	g := validGuardianConfig()
	guardianTOML := `
[guardian]
endpoint = "https://guardian.example.com/inspect"
secret_env = "GUARDIAN_TEST_SECRET"
key_id = "deployment-key"
`
	for _, extra := range []string{
		"[servers.github.env]\nGUARDIAN_TEST_SECRET = \"\"",
		"[servers.github.env]\nOTHER = \"${GUARDIAN_TEST_SECRET}\"",
	} {
		_, err := LoadFromFile(writeTempTOML(t, validDockerServerTOML+extra+guardianTOML))
		require.ErrorContains(t, err, "must not be forwarded")
	}
	for _, server := range []map[string]any{
		{"container": "image:latest", "env": map[string]string{"GUARDIAN_TEST_SECRET": ""}},
		{"container": "image:latest", "env": map[string]string{"OTHER": "${GUARDIAN_TEST_SECRET}"}},
		{"container": "image:latest", "args": []string{"--env=GUARDIAN_TEST_SECRET"}},
		{"container": "image:latest", "entrypointArgs": []string{"${GUARDIAN_TEST_SECRET}"}},
		{"type": "http", "url": "https://example.com/mcp", "headers": map[string]string{"X-Copy": "${GUARDIAN_TEST_SECRET}"}},
	} {
		input := map[string]any{
			"mcpServers": map[string]any{"backend": server},
			"gateway":    map[string]any{"port": 3000, "agentId": "test-agent", "domain": "localhost"},
			"guardian":   g,
		}
		raw, err := json.Marshal(input)
		require.NoError(t, err)
		stdinFromString(t, string(raw), func() { _, err = LoadFromStdin() })
		require.ErrorContains(t, err, "must not be forwarded")
		assert.NotContains(t, err.Error(), "GUARDIAN_TEST_SECRET")
	}
}

func TestGuardianStdinConversionRejectsCredentialForwarding(t *testing.T) {
	g := validGuardianConfig()
	for _, server := range []*StdinServerConfig{
		{Container: "image:latest", Env: map[string]string{"GUARDIAN_TEST_SECRET": ""}},
		{Container: "image:latest", Args: []string{"-eGUARDIAN_TEST_SECRET"}},
		{Container: "image:latest", EntrypointArgs: []string{"${GUARDIAN_TEST_SECRET}"}},
		{Type: "http", URL: "https://example.com/mcp", Headers: map[string]string{"X-Copy": "${GUARDIAN_TEST_SECRET}"}},
	} {
		_, err := convertStdinConfig(&StdinConfig{Guardian: g, MCPServers: map[string]*StdinServerConfig{"backend": server}})
		require.ErrorContains(t, err, "must not be forwarded")
	}
}

func TestGuardianRejectsAgentAndRuntimeCredentialForwarding(t *testing.T) {
	g := validGuardianConfig()
	for _, gateway := range []*GatewayConfig{
		{AgentID: "${GUARDIAN_TEST_SECRET}"},
		{AgentIDs: []string{"normal-agent", "${GUARDIAN_TEST_SECRET}"}},
		{APIKey: "${GUARDIAN_TEST_SECRET}"},
		{ContainerRuntimeArgs: []string{"--env=GUARDIAN_TEST_SECRET"}},
		{ContainerRuntimeCommand: "${GUARDIAN_TEST_SECRET}"},
	} {
		cfg := &Config{Guardian: g, Gateway: gateway}
		require.Error(t, cfg.ValidateGuardian())
	}
}

func TestGuardianCredentialsNotExpandedElsewhere(t *testing.T) {
	t.Setenv("GUARDIAN_TEST_SECRET", "guardian-test-secret-value")
	for _, ref := range []string{"GUARDIAN_TEST_SECRET", "COPIED_GUARDIAN_SECRET"} {
		t.Setenv("COPIED_GUARDIAN_SECRET", "guardian-test-secret-value")
		input := map[string]any{
			"guardian": validGuardianConfig(),
			"gateway":  map[string]any{"domain": "${" + ref + "}"},
		}
		raw, err := json.Marshal(input)
		require.NoError(t, err)
		_, err = expandStdinVariables(raw)
		require.ErrorContains(t, err, "must not be expanded")
		assert.NotContains(t, err.Error(), "guardian-test-secret-value")
	}
}

func TestGuardianProtectsTrimmedAndDecodedSigningSecret(t *testing.T) {
	rawKey := strings.Repeat("raw-test-key-", 3)
	encoded := base64.StdEncoding.EncodeToString([]byte(rawKey))
	t.Setenv("GUARDIAN_TEST_SECRET", " \n"+encoded+"\t ")
	t.Setenv("RAW_KEY_ALIAS", rawKey)
	g := validGuardianConfig()
	for _, server := range []*ServerConfig{
		{Env: map[string]string{"OTHER": encoded}},
		{Env: map[string]string{"OTHER": rawKey}},
		{Env: map[string]string{"OTHER": "${RAW_KEY_ALIAS}"}},
		{Env: map[string]string{"RAW_KEY_ALIAS": ""}},
		{Type: "http", Headers: map[string]string{"X-Key": encoded}},
		{Type: "http", Headers: map[string]string{"X-Key": rawKey}},
		{Type: "http", Headers: map[string]string{"X-Key": "${RAW_KEY_ALIAS}"}},
	} {
		cfg := &Config{Guardian: g, Servers: map[string]*ServerConfig{"backend": server}}
		err := cfg.ValidateGuardian()
		require.ErrorContains(t, err, "must not be forwarded")
		assert.NotContains(t, err.Error(), encoded)
		assert.NotContains(t, err.Error(), rawKey)
	}
	input := map[string]any{
		"guardian":   g,
		"mcpServers": map[string]any{"backend": map[string]any{"container": "image:latest", "env": map[string]string{"OTHER": "${RAW_KEY_ALIAS}"}}},
		"gateway":    map[string]any{"port": 3000, "agentId": "test-agent", "domain": "localhost"},
	}
	jsonInput, err := json.Marshal(input)
	require.NoError(t, err)
	stdinFromString(t, string(jsonInput), func() { _, err = LoadFromStdin() })
	require.ErrorContains(t, err, "must not be forwarded")
	assert.NotContains(t, err.Error(), rawKey)
}

func TestGuardianCredentialPolicySkipsInvalidDecodedKeys(t *testing.T) {
	g := validGuardianConfig()
	t.Setenv("GUARDIAN_TEST_SECRET", base64.StdEncoding.EncodeToString([]byte("short-key")))
	policy := newGuardianCredentialPolicy(g)
	assert.False(t, policy.containsCredential("short-key"))
	t.Setenv("GUARDIAN_TEST_SECRET", "invalid-base64%%%")
	policy = newGuardianCredentialPolicy(g)
	assert.True(t, policy.containsCredential("invalid-base64%%%"))
	assert.False(t, policy.containsCredential("ordinary-value"))
}

func TestGuardianRejectsDockerEnvFiles(t *testing.T) {
	g := validGuardianConfig()
	guardianTOML := `
[guardian]
endpoint = "https://guardian.example.com/inspect"
secret_env = "GUARDIAN_TEST_SECRET"
key_id = "deployment-key"
`
	for _, flags := range [][]string{{"--env-file", "deployment.env"}, {"--env-file=deployment.env"}} {
		t.Run(strings.Join(flags, " "), func(t *testing.T) {
			args := append(append([]string{"run"}, flags...), "image:latest")
			cfg := &Config{Guardian: g, Servers: map[string]*ServerConfig{"backend": {Args: args}}}
			require.ErrorContains(t, cfg.ValidateGuardian(), "must not be forwarded")
			cfg.Guardian = nil
			require.NoError(t, cfg.ValidateGuardian())

			tomlArgs := make([]string, len(args))
			for i, arg := range args {
				tomlArgs[i] = `"` + arg + `"`
			}
			input := "\n[gateway]\nagent_id = \"test-agent\"\n[servers.backend]\ncommand = \"docker\"\nargs = [" +
				strings.Join(tomlArgs, ", ") + "]\n" + guardianTOML
			_, err := LoadFromFile(writeTempTOML(t, input))
			require.ErrorContains(t, err, "must not be forwarded")

			stdinCfg := &StdinConfig{Guardian: g, MCPServers: map[string]*StdinServerConfig{
				"backend": {Container: "image:latest", Args: flags},
			}, Gateway: &StdinGatewayConfig{Port: intPtr(3000), AgentID: "test-agent", Domain: "localhost"}}
			_, err = convertStdinConfig(stdinCfg)
			require.ErrorContains(t, err, "must not be forwarded")
			jsonInput, err := json.Marshal(stdinCfg)
			require.NoError(t, err)
			stdinFromString(t, string(jsonInput), func() { _, err = LoadFromStdin() })
			require.ErrorContains(t, err, "must not be forwarded")
		})
	}
}

func TestGuardianEnvFileCheckPreservesOtherRuntimeArguments(t *testing.T) {
	g := validGuardianConfig()
	for _, args := range [][]string{
		{"run", "--mount", "type=bind,source=/workspace,target=/data,readonly", "image:latest"},
		{"run", "--label", "--env-file", "image:latest"},
		{"run", "--env-file-suffix=metadata", "image:latest"},
		{"run", "image:latest", "--env-file", "application.env"},
	} {
		cfg := &Config{Guardian: g, Servers: map[string]*ServerConfig{"backend": {Args: args}}}
		require.NoError(t, cfg.ValidateGuardian())
	}
}

func TestGuardianCanonicalSigningKeyIsolation(t *testing.T) {
	rawKey := strings.Repeat("k", 32)
	canonical := base64.StdEncoding.EncodeToString([]byte(rawKey))
	t.Setenv("GUARDIAN_TEST_SECRET", canonical[:12]+"\r\n"+canonical[12:])
	policy := newGuardianCredentialPolicy(validGuardianConfig())
	assert.True(t, policy.containsCredential(canonical))
	assert.True(t, policy.containsCredential(rawKey))
	cfg := &Config{Guardian: validGuardianConfig(), Servers: map[string]*ServerConfig{
		"backend": {Env: map[string]string{"KEY_COPY": canonical}},
	}}
	require.ErrorContains(t, cfg.ValidateGuardian(), "must not be forwarded")
}

func TestGuardianDockerGroupedAndInheritedEnvironment(t *testing.T) {
	t.Setenv("GUARDIAN_TEST_SECRET", "test-isolated-secret")
	t.Setenv("OTHER_KEY_COPY", "test-isolated-secret")
	for _, tt := range []struct {
		name string
		args []string
		want bool
	}{
		{"grouped separate env", []string{"-ite", "GUARDIAN_TEST_SECRET"}, true},
		{"grouped attached env", []string{"-iteGUARDIAN_TEST_SECRET"}, true},
		{"grouped equals env", []string{"-ite=GUARDIAN_TEST_SECRET"}, true},
		{"host env", []string{"--env-host"}, true},
		{"host env explicit", []string{"--env-host=true"}, true},
		{"host env disabled", []string{"--env-host=false"}, false},
		{"wildcard protected name", []string{"--env=GUARDIAN_TEST_*"}, true},
		{"wildcard alias", []string{"-e", "OTHER_KEY_*"}, true},
		{"wildcard all", []string{"--env=*"}, true},
		{"wildcard unrelated", []string{"--env=NO_SUCH_PREFIX_*"}, false},
		{"wildcard explicit assignment", []string{"--env=GUARDIAN_TEST_*=safe"}, false},
		{"value taking flag eats env", []string{"-itv", "--env-host"}, false},
		{"value taking flag attached", []string{"-ivsome-eGUARDIAN_TEST_SECRET"}, false},
		{"memory flag consumes value", []string{"-im", "--env-host"}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			args := append(append([]string{"run"}, tt.args...), "image")
			cfg := &Config{Guardian: validGuardianConfig(), Servers: map[string]*ServerConfig{
				"backend": {Args: args},
			}}
			err := cfg.ValidateGuardian()
			if tt.want {
				require.ErrorContains(t, err, "must not be forwarded")
			} else {
				require.NoError(t, err)
			}

			stdin := &StdinConfig{Guardian: validGuardianConfig(), MCPServers: map[string]*StdinServerConfig{
				"backend": {Container: "image", Args: tt.args},
			}}
			err = validateGuardianStdinForwarding(stdin)
			if tt.want {
				require.ErrorContains(t, err, "must not be forwarded")
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestGuardianLoadersRejectEncodedHeadersAndExpandedAuth(t *testing.T) {
	token := "isolated-token"
	t.Setenv("GUARDIAN_TEST_TOKEN", token)
	t.Setenv("AUTH_ALIAS", token)
	header := "Basic " + base64.StdEncoding.EncodeToString([]byte("user:"+token))
	guardian := validGuardianConfig()
	guardian.TokenEnv = "GUARDIAN_TEST_TOKEN"
	guardianTOML := `
[guardian]
endpoint = "https://guardian.example.com/inspect"
secret_env = "GUARDIAN_TEST_SECRET"
token_env = "GUARDIAN_TEST_TOKEN"
key_id = "deployment-key"
`
	for _, field := range []string{
		"[servers.myservice.headers]\nProxy-Authorization = \"" + header + "\"",
		"[servers.myservice.auth]\ntype = \"github-oidc\"\naudience = \"${AUTH_ALIAS}\"",
	} {
		_, err := LoadFromFile(writeTempTOML(t, validHTTPServerTOML+field+guardianTOML))
		require.ErrorContains(t, err, "must not be forwarded")
		assert.NotContains(t, err.Error(), token)
	}
	for _, server := range []map[string]any{
		{"type": "http", "url": "https://example.com/mcp", "headers": map[string]string{"Proxy-Authorization": header}},
		{"type": "http", "url": "https://example.com/mcp", "auth": map[string]string{"type": "github-oidc", "audience": "${AUTH_ALIAS}"}},
	} {
		raw, err := json.Marshal(map[string]any{
			"guardian": guardian, "mcpServers": map[string]any{"backend": server},
			"gateway": map[string]any{"port": 3000, "agentId": "test-agent", "domain": "localhost"},
		})
		require.NoError(t, err)
		stdinFromString(t, string(raw), func() { _, err = LoadFromStdin() })
		require.ErrorContains(t, err, "must not be forwarded")
		assert.NotContains(t, err.Error(), token)
	}
}

func TestGuardianAuthorizationBasicCredentialIsolation(t *testing.T) {
	secret := strings.Repeat("key", 12)
	token := "isolated-token"
	t.Setenv("GUARDIAN_TEST_SECRET", base64.StdEncoding.EncodeToString([]byte(secret)))
	t.Setenv("GUARDIAN_TEST_TOKEN", token)
	encoded := base64.StdEncoding.EncodeToString([]byte("user:" + token))
	t.Setenv("BASIC_ALIAS", "Basic "+encoded)
	t.Setenv("AUTH_HEADER_NAME", "Proxy-Authorization")
	g := validGuardianConfig()
	g.TokenEnv = "GUARDIAN_TEST_TOKEN"
	for _, headers := range []map[string]string{
		{"Authorization": "Basic " + encoded},
		{"proxy-authorization": "bAsIc " + base64.StdEncoding.EncodeToString([]byte(secret+":password"))},
		{"Authorization": "${BASIC_ALIAS}"},
		{"${AUTH_HEADER_NAME}": "${BASIC_ALIAS}"},
	} {
		cfg := &Config{Guardian: g, Servers: map[string]*ServerConfig{"backend": {Type: "http", Headers: headers}}}
		err := cfg.ValidateGuardian()
		require.ErrorContains(t, err, "must not be forwarded")
		assert.NotContains(t, err.Error(), token)
		assert.NotContains(t, err.Error(), secret)
	}

	for _, header := range []string{"Basic not-base64!", "Bearer " + encoded, "Basic " + base64.StdEncoding.EncodeToString([]byte("user:other"))} {
		cfg := &Config{Guardian: g, Servers: map[string]*ServerConfig{"backend": {Type: "http", Headers: map[string]string{"Authorization": header}}}}
		require.NoError(t, cfg.ValidateGuardian())
	}
}

func TestGuardianAuthFieldsIsolation(t *testing.T) {
	t.Setenv("GUARDIAN_TEST_SECRET", "isolated-secret")
	t.Setenv("AUTH_ALIAS", "isolated-secret")
	for _, auth := range []*AuthConfig{
		{Type: "${AUTH_ALIAS}"}, {Provider: "${AUTH_ALIAS}"}, {Audience: "${AUTH_ALIAS}"},
		{AzureTenantID: "${AUTH_ALIAS}"}, {AzureClientID: "${AUTH_ALIAS}"},
		{AzureScope: "${AUTH_ALIAS}"}, {AzureCloud: "${AUTH_ALIAS}"},
	} {
		cfg := &Config{Guardian: validGuardianConfig(), Servers: map[string]*ServerConfig{
			"backend": {Type: "http", Auth: auth},
		}}
		err := cfg.ValidateGuardian()
		require.ErrorContains(t, err, "must not be forwarded")
		assert.NotContains(t, err.Error(), "isolated-secret")
		stdin := &StdinConfig{Guardian: validGuardianConfig(), MCPServers: map[string]*StdinServerConfig{
			"backend": {Type: "http", Auth: auth},
		}}
		require.ErrorContains(t, validateGuardianStdinForwarding(stdin), "must not be forwarded")
	}
}

func TestGuardianHeaderForwardingCharacterization(t *testing.T) {
	const secret = "protected-value"
	encoded := base64.StdEncoding.EncodeToString([]byte("user:" + secret))
	noPassword := base64.StdEncoding.EncodeToString([]byte(secret))
	t.Setenv("HEADER_ALIAS", "proxy-authorization")
	t.Setenv("BASIC_HEADER_ALIAS", "Basic "+encoded)
	p := guardianCredentialPolicy{values: []string{secret}}
	tests := []struct {
		name, header string
		want         bool
	}{
		{"Authorization", "Basic " + encoded, true},
		{"${HEADER_ALIAS}", "${BASIC_HEADER_ALIAS}", true},
		{"authorization", "bAsIc " + noPassword, true},
		{"Authorization", "Bearer " + encoded, false},
		{"Other", "Basic " + encoded, false},
		{"Authorization", "Basic invalid!", false},
		{"Authorization", encoded, false},
		{"Authorization", "Basic " + encoded + " extra", false},
		{"Other", "Bearer " + secret, true},
	}

	for _, tt := range tests {
		t.Run(tt.name+"/"+tt.header, func(t *testing.T) {
			assert.Equal(t, tt.want, p.headerForwardsCredentials(tt.name, tt.header))
		})
	}
}

func TestGuardianEffectiveContainerRuntimeArgs(t *testing.T) {
	tests := []struct {
		name   string
		server ServerConfig
		want   []string
	}{
		{"explicit", ServerConfig{ContainerRuntimeArgs: []string{"-e", "VAR"}, Args: []string{"run", "image"}}, []string{"-e", "VAR"}},
		{"explicit empty", ServerConfig{ContainerRuntimeArgs: []string{}, Args: []string{"run", "image"}}, []string{}},
		{"inferred", ServerConfig{Args: []string{"run", "-e", "VAR", "image", "command"}}, []string{"run", "-e", "VAR"}},
		{"fallback", ServerConfig{Args: []string{"-e", "VAR"}}, []string{"-e", "VAR"}},
		{"nil", ServerConfig{}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.server.EffectiveContainerRuntimeArgs())
		})
	}
}
