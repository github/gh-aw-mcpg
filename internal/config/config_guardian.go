package config

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/github/gh-aw-mcpg/internal/logger"
)

var logGuardianCfg = logger.ForFile()

const (
	// DefaultGuardianTimeoutMS bounds each Guardian inspection request.
	DefaultGuardianTimeoutMS = 10000
	// GuardianProtocolVersion is the supported Guardian protocol version.
	GuardianProtocolVersion = "0.1.0"
)

var guardianEnvNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
var guardianHostnameLabelPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?$`)

// GuardianConfig enables fail-closed Guardian allow/deny inspections when present.
// Credential fields name deployment environment variables, never credential values.
type GuardianConfig struct {
	Endpoint        string   `toml:"endpoint" json:"endpoint"`
	TokenEnv        string   `toml:"token_env" json:"tokenEnv,omitempty"`
	SecretEnv       string   `toml:"secret_env" json:"secretEnv"`
	KeyID           string   `toml:"key_id" json:"keyId"`
	TimeoutMS       int      `toml:"timeout_ms" json:"timeoutMs,omitempty"`
	ProtocolVersion string   `toml:"protocol_version" json:"protocolVersion,omitempty"`
	Servers         []string `toml:"servers" json:"servers,omitempty"`
	InspectResults  *bool    `toml:"inspect_results" json:"inspectResults,omitempty"`
	IncludePayloads bool     `toml:"include_payloads" json:"includePayloads,omitempty"`
	CACertFile      string   `toml:"ca_cert_file" json:"caCertFile,omitempty"`
}

func init() {
	RegisterDefaults(func(cfg *Config) {
		if cfg.Guardian != nil {
			cfg.Guardian.applyDefaults()
		}
	})
	RegisterStdinConverter(func(cfg *Config, stdinCfg *StdinConfig) {
		if stdinCfg.Guardian == nil {
			return
		}
		guardian := *stdinCfg.Guardian
		guardian.Servers = append([]string(nil), guardian.Servers...)
		if guardian.InspectResults != nil {
			inspect := *guardian.InspectResults
			guardian.InspectResults = &inspect
		}
		guardian.applyDefaults()
		cfg.Guardian = &guardian
	})
}

func (g *GuardianConfig) applyDefaults() {
	if g.TimeoutMS == 0 {
		logGuardianCfg.Printf("Applying default guardian timeout: %dms", DefaultGuardianTimeoutMS)
		g.TimeoutMS = DefaultGuardianTimeoutMS
	}
	if g.ProtocolVersion == "" {
		logGuardianCfg.Printf("Applying default guardian protocol version: %s", GuardianProtocolVersion)
		g.ProtocolVersion = GuardianProtocolVersion
	}
}

// UnmarshalJSON rejects unknown Guardian fields rather than silently ignoring them.
// Errors deliberately omit supplied values, which may contain credentials.
func (g *GuardianConfig) UnmarshalJSON(data []byte) error {
	type plain GuardianConfig
	var decoded plain
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&decoded); err != nil {
		return errors.New("guardian contains an unknown field or invalid field type")
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return errors.New("guardian must be a single JSON object")
	}
	*g = GuardianConfig(decoded)
	return nil
}

// Validate checks Guardian settings and applies defaults without resolving secrets.
// Environment existence, values, and CA contents are checked by the Guardian client.
func (g *GuardianConfig) Validate() error {
	if g == nil {
		return nil
	}
	g.applyDefaults()
	logGuardianCfg.Printf("Validating guardian config: timeoutMs=%d, scopedServers=%d", g.TimeoutMS, len(g.Servers))
	if err := ValidateGuardianEndpoint(g.Endpoint); err != nil {
		logGuardianCfg.Print("Guardian endpoint validation failed")
		return err
	}
	if !guardianEnvNamePattern.MatchString(g.SecretEnv) {
		return errors.New("guardian.secretEnv must name a deployment environment variable")
	}
	if g.TokenEnv != "" && !guardianEnvNamePattern.MatchString(g.TokenEnv) {
		return errors.New("guardian.tokenEnv must name a deployment environment variable")
	}
	if strings.TrimSpace(g.KeyID) == "" {
		return errors.New("guardian.keyId must be non-empty")
	}
	if g.TimeoutMS < 1 || g.TimeoutMS > 300000 {
		return errors.New("guardian.timeoutMs must be between 1 and 300000")
	}
	if g.ProtocolVersion != GuardianProtocolVersion {
		return errors.New("guardian.protocolVersion must be 0.1.0")
	}
	if g.CACertFile != "" && !filepath.IsAbs(g.CACertFile) {
		return errors.New("guardian.caCertFile must be an absolute path")
	}
	seen := make(map[string]bool, len(g.Servers))
	for _, server := range g.Servers {
		if strings.TrimSpace(server) == "" || strings.ContainsAny(server, "*?[]") {
			return errors.New("guardian.servers must contain explicit server IDs without wildcards")
		}
		if seen[server] {
			return errors.New("guardian.servers must not contain duplicate server IDs")
		}
		seen[server] = true
	}
	return nil
}

// ValidateGuardian validates optional Guardian configuration against configured servers.
// A nil Guardian disables the feature; an empty server scope covers all servers.
func (cfg *Config) ValidateGuardian() error {
	if cfg.Guardian == nil {
		logGuardianCfg.Print("Guardian not configured, skipping validation")
		return nil
	}
	logGuardianCfg.Printf("Validating guardian against %d configured servers", len(cfg.Servers))
	if err := cfg.Guardian.Validate(); err != nil {
		return err
	}
	for _, id := range cfg.Guardian.Servers {
		if server, exists := cfg.Servers[id]; !exists || server == nil {
			return errors.New("guardian.servers must reference configured server IDs")
		}
	}
	policy := newGuardianCredentialPolicy(cfg.Guardian)
	for _, server := range cfg.Servers {
		if server != nil && policy.serverForwardsCredentials(server) {
			return errors.New("guardian deployment credentials must not be forwarded to MCP servers")
		}
	}
	return policy.gatewayAndRuntimeError(cfg.Gateway)
}

type guardianCredentialPolicy struct {
	names  map[string]bool
	values []string
}

func newGuardianCredentialPolicy(g *GuardianConfig) guardianCredentialPolicy {
	policy := guardianCredentialPolicy{names: make(map[string]bool)}
	for _, name := range []string{g.SecretEnv, g.TokenEnv} {
		if name == "" {
			continue
		}
		policy.names[name] = true
		if value := os.Getenv(name); value != "" {
			policy.values = append(policy.values, value)
		}
	}
	encoded := strings.TrimSpace(os.Getenv(g.SecretEnv))
	if encoded != "" {
		policy.values = append(policy.values, encoded)
		if decoded, err := base64.StdEncoding.Strict().DecodeString(encoded); err == nil && len(decoded) >= 32 {
			policy.values = append(policy.values, string(decoded), base64.StdEncoding.EncodeToString(decoded))
		}
	}
	return policy
}

func (p guardianCredentialPolicy) containsCredential(value string) bool {
	for _, ref := range varExprPattern.FindAllStringSubmatch(value, -1) {
		if p.names[ref[1]] {
			return true
		}
	}
	// Resolve other variable aliases without logging or requiring their existence.
	expanded := varExprPattern.ReplaceAllStringFunc(value, func(ref string) string {
		return os.Getenv(ref[2 : len(ref)-1])
	})
	for _, credential := range p.values {
		if strings.Contains(value, credential) || strings.Contains(expanded, credential) {
			return true
		}
	}
	return false
}

func (p guardianCredentialPolicy) envForwardsCredentials(env map[string]string) bool {
	for name, value := range env {
		if p.names[name] || p.containsCredential(name) || p.containsCredential(value) ||
			(value == "" && p.containsCredential(os.Getenv(name))) {
			return true
		}
	}
	return false
}

func (p guardianCredentialPolicy) argsForwardCredentials(args []string) bool {
	for _, arg := range args {
		if p.containsCredential(arg) {
			return true
		}
	}
	return false
}

func (p guardianCredentialPolicy) dockerEnvForwardsCredentials(args []string) bool {
	forwards := false
	unbounded := WalkContainerEnvArgs(args, func(name, value string, present bool) {
		if p.names[name] || p.containsCredential(name) || (present && p.containsCredential(value)) {
			forwards = true
		}
		if !present && strings.HasSuffix(name, "*") {
			prefix := strings.TrimSuffix(name, "*")
			for protected := range p.names {
				if strings.HasPrefix(protected, prefix) {
					forwards = true
				}
			}
		}
	})
	return unbounded || forwards
}

func (p guardianCredentialPolicy) headerForwardsCredentials(name, header string) bool {
	if p.containsCredential(name) || p.containsCredential(header) {
		return true
	}
	name = varExprPattern.ReplaceAllStringFunc(name, func(ref string) string {
		return os.Getenv(ref[2 : len(ref)-1])
	})
	expanded := varExprPattern.ReplaceAllStringFunc(header, func(ref string) string {
		return os.Getenv(ref[2 : len(ref)-1])
	})
	scheme, value, ok := SplitAuthorizationHeader(name, expanded)
	if !ok {
		return false
	}
	decoded, ok := DecodeBasicCredential(scheme, value)
	return ok && p.containsCredential(decoded)
}

func (p guardianCredentialPolicy) authForwardsCredentials(auth *AuthConfig) bool {
	return auth != nil && p.argsForwardCredentials([]string{
		auth.Type, auth.Provider, auth.Audience, auth.AzureTenantID,
		auth.AzureClientID, auth.AzureScope, auth.AzureCloud,
	})
}

func (p guardianCredentialPolicy) serverForwardsCredentials(server *ServerConfig) bool {
	if p.envForwardsCredentials(server.Env) || p.argsForwardCredentials(server.Args) ||
		p.argsForwardCredentials(server.ContainerRuntimeArgs) || p.containsCredential(server.Command) ||
		p.containsCredential(server.URL) || p.containsCredential(server.WorkingDirectory) ||
		p.containsCredential(server.CACertFile) || p.authForwardsCredentials(server.Auth) {
		return true
	}
	for name, header := range server.Headers {
		if p.headerForwardsCredentials(name, header) {
			return true
		}
	}
	if IsStdioServerType(server.Type) {
		return p.dockerEnvForwardsCredentials(server.EffectiveContainerRuntimeArgs())
	}
	return false
}

func (p guardianCredentialPolicy) gatewayForwardsCredentials(agentID, apiKey string, agentIDs []string) bool {
	return p.containsCredential(agentID) || p.containsCredential(apiKey) || p.argsForwardCredentials(agentIDs)
}

func (p guardianCredentialPolicy) runtimeForwardsCredentials(command string, args []string) bool {
	return p.containsCredential(command) || p.argsForwardCredentials(args) || p.dockerEnvForwardsCredentials(args)
}

func (p guardianCredentialPolicy) gatewayAndRuntimeError(gw *GatewayConfig) error {
	if gw == nil {
		return nil
	}
	if p.gatewayForwardsCredentials(gw.AgentID, gw.APIKey, gw.AgentIDs) {
		return errors.New("guardian deployment credentials must not be used as agent credentials")
	}
	if p.runtimeForwardsCredentials(gw.ContainerRuntimeCommand, gw.ContainerRuntimeArgs) {
		return errors.New("guardian deployment credentials must not be forwarded to MCP servers")
	}
	return nil
}

func validateGuardianStdinForwarding(cfg *StdinConfig) error {
	if cfg.Guardian == nil {
		return nil
	}
	logGuardianCfg.Printf("Validating guardian credential forwarding for %d stdin servers", len(cfg.MCPServers))
	guardian := *cfg.Guardian
	if err := guardian.Validate(); err != nil {
		return err
	}
	policy := newGuardianCredentialPolicy(cfg.Guardian)
	for _, server := range cfg.MCPServers {
		if server == nil {
			continue
		}
		view := &ServerConfig{
			Type: server.Type, Env: server.Env, Headers: server.Headers, URL: server.URL,
			Args: server.Args, ContainerRuntimeArgs: server.Args, Auth: server.Auth, CACertFile: server.CACertFile,
		}
		if policy.serverForwardsCredentials(view) || policy.containsCredential(server.Entrypoint) ||
			policy.containsCredential(server.Container) || policy.argsForwardCredentials(server.Mounts) ||
			policy.argsForwardCredentials(server.EntrypointArgs) {
			return errors.New("guardian deployment credentials must not be forwarded to MCP servers")
		}
	}
	if cfg.Gateway == nil {
		return nil
	}
	return policy.gatewayAndRuntimeError(&GatewayConfig{
		AgentID: cfg.Gateway.AgentID, APIKey: cfg.Gateway.APIKey, AgentIDs: cfg.Gateway.AgentIDs,
		ContainerRuntimeCommand: cfg.Gateway.ContainerRuntimeCommand, ContainerRuntimeArgs: cfg.Gateway.ContainerRuntimeArgs,
	})
}

// ValidateGuardianEndpoint requires HTTPS or literal-loopback HTTP, without userinfo, query, or fragment.
func ValidateGuardianEndpoint(endpoint string) error {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || u.Opaque != "" {
		return errors.New("guardian.endpoint must be a valid absolute HTTP(S) URL")
	}
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(endpoint, "#") {
		return errors.New("guardian.endpoint must not contain userinfo, query parameters, or fragments")
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	authority := host
	if strings.Contains(host, ":") {
		authority = "[" + host + "]"
	}
	if port := u.Port(); port != "" {
		authority += ":" + port
	}
	if u.Host != authority {
		return errors.New("guardian.endpoint has a malformed hostname or port")
	}
	if ip == nil {
		dnsHost := strings.TrimSuffix(host, ".")
		if len(dnsHost) == 0 || len(dnsHost) > 253 {
			return errors.New("guardian.endpoint has a malformed hostname")
		}
		for _, label := range strings.Split(dnsHost, ".") {
			if len(label) > 63 || !guardianHostnameLabelPattern.MatchString(label) {
				return errors.New("guardian.endpoint has a malformed hostname")
			}
		}
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return errors.New("guardian.endpoint has an invalid port")
		}
	}
	if u.Scheme != "https" && (u.Scheme != "http" || ip == nil || !ip.IsLoopback()) {
		return errors.New("guardian.endpoint requires HTTPS except for literal loopback IP HTTP development endpoints")
	}
	return nil
}

// Guardian configuration is deliberately excluded from global ${VAR} expansion:
// credential references must remain environment names, not become secret values.
func expandStdinVariables(data []byte) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	guardian, present := fields["guardian"]
	if !present {
		return ExpandRawJSONVariables(data)
	}
	logGuardianCfg.Print("Guardian section present, excluding it from variable expansion")
	var parsed *GuardianConfig
	if err := json.Unmarshal(guardian, &parsed); err != nil {
		return nil, err
	}
	if err := parsed.Validate(); err != nil {
		return nil, err
	}
	var stdinCfg StdinConfig
	if err := json.Unmarshal(data, &stdinCfg); err != nil {
		return nil, errors.New("invalid configuration field type")
	}
	if err := validateGuardianStdinForwarding(&stdinCfg); err != nil {
		return nil, err
	}
	delete(fields, "guardian")
	rest, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	if parsed != nil && newGuardianCredentialPolicy(parsed).containsCredential(string(rest)) {
		return nil, errors.New("guardian deployment credentials must not be expanded into configuration")
	}
	expanded, err := ExpandRawJSONVariables(rest)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(expanded, &fields); err != nil {
		return nil, err
	}
	fields["guardian"] = guardian
	return json.Marshal(fields)
}
