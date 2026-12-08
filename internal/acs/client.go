package acs

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/github/gh-aw-mcpg/internal/config"
	"github.com/github/gh-aw-mcpg/internal/httputil"
	"github.com/github/gh-aw-mcpg/internal/logger"
)

var logClient = logger.ForFile()

const (
	// ProtocolVersion is the only ACS wire version supported by this client.
	ProtocolVersion = "0.1.0"
	// UpstreamCommit pins the normative schemas and reference implementation.
	UpstreamCommit = "6017441c2b5e6247f5f53f51bf641dd4a8b80c22"

	maxEnvelopeBytes = 1 << 20
	maxTimeoutMS     = 300000
	agentID          = "mcp-gateway"
	operation        = "mcp.tools/call"
	helloMethod      = "handshake/hello"
	startMethod      = "steps/sessionStart"
	requestMethod    = "steps/toolCallRequest"
	resultMethod     = "steps/toolCallResult"
	endMethod        = "steps/sessionEnd"
)

var (
	// ErrConfig indicates invalid deployment settings or credentials.
	ErrConfig = errors.New("acs: configuration_invalid")
	// ErrDenied indicates a verified Guardian denial.
	ErrDenied = errors.New("acs: denied")
	// ErrUnsupported indicates a known but unsupported disposition or capability.
	ErrUnsupported = errors.New("acs: unsupported")
	// ErrProtocol indicates a malformed or uncorrelated response.
	ErrProtocol = errors.New("acs: malformed_response")
	// ErrSignature indicates a missing, invalid, or unsupported signature.
	ErrSignature = errors.New("acs: signature_invalid")
	// ErrRemote indicates a verified JSON-RPC error from the Guardian.
	ErrRemote = errors.New("acs: guardian_error")
	// ErrTransport indicates a transport or HTTP status failure.
	ErrTransport = errors.New("acs: unreachable")
	// ErrTimeout indicates an expired or cancelled request.
	ErrTimeout = errors.New("acs: timeout")
	// ErrSize indicates that an envelope exceeds the client's size limit.
	ErrSize = errors.New("acs: size_limit")
	// ErrState indicates invalid invocation lifecycle use.
	ErrState = errors.New("acs: invocation_state")
	// ErrArguments indicates that the original arguments cannot be frozen safely.
	ErrArguments = errors.New("acs: arguments_invalid")
	// ErrOutOfScope indicates a server outside the configured Guardian scope.
	ErrOutOfScope = errors.New("acs: out_of_scope")
)

// ErrorCode returns a fixed, non-sensitive category suitable for audit logging.
func ErrorCode(err error) string {
	for _, category := range []struct {
		err  error
		code string
	}{
		{ErrConfig, "configuration_invalid"}, {ErrDenied, "denied"},
		{ErrUnsupported, "unsupported"}, {ErrProtocol, "malformed_response"},
		{ErrSignature, "signature_invalid"}, {ErrRemote, "guardian_error"},
		{ErrTransport, "unreachable"}, {ErrTimeout, "timeout"},
		{ErrSize, "size_limit"}, {ErrState, "invocation_state"},
		{ErrArguments, "arguments_invalid"}, {ErrOutOfScope, "out_of_scope"},
	} {
		if errors.Is(err, category.err) {
			return category.code
		}
	}
	if err == nil {
		return ""
	}
	return "other"
}

// Decision exposes only disposition, policy identifiers and the signed chain
// head. Remote reasoning, errors and payloads are intentionally never exposed.
type Decision struct {
	Disposition string
	PolicyIDs   []string
	ChainHash   string
}

// Client is immutable and safe for concurrent tool invocations.
type Client struct {
	endpoint        string
	scheme          string
	keyID           string
	secret          []byte
	token           string
	credentials     []string
	timeout         time.Duration
	servers         map[string]bool
	inspectResults  bool
	includePayloads bool
	http            *http.Client
}

// NewClient resolves deployment credentials once and creates an isolated HTTP
// transport: no environment proxy, redirects, retries, or insecure TLS.
func NewClient(cfg *config.GuardianConfig) (*Client, error) {
	if cfg == nil {
		return nil, configError("guardian settings are missing")
	}
	logClient.Printf("Creating ACS client: timeoutMs=%d, servers=%d, includePayloads=%t", cfg.TimeoutMS, len(cfg.Servers), cfg.IncludePayloads)
	copyCfg := *cfg
	copyCfg.Servers = slices.Clone(cfg.Servers)
	if cfg.InspectResults != nil {
		enabled := *cfg.InspectResults
		copyCfg.InspectResults = &enabled
	}
	if err := copyCfg.Validate(); err != nil {
		logClient.Print("Guardian configuration validation failed")
		for _, field := range []string{"endpoint", "secretEnv", "tokenEnv", "keyId", "timeoutMs", "protocolVersion", "caCertFile", "servers"} {
			if strings.HasPrefix(err.Error(), "guardian."+field+" ") {
				return nil, configError("invalid guardian." + field)
			}
		}
		return nil, ErrConfig
	}
	u, err := url.Parse(copyCfg.Endpoint)
	if err != nil || !safeEndpoint(u) {
		return nil, configError("invalid guardian.endpoint")
	}
	encoded, present := os.LookupEnv(copyCfg.SecretEnv)
	if !present {
		return nil, configError("guardian.secretEnv is unset")
	}
	secret, err := base64.StdEncoding.Strict().DecodeString(strings.TrimSpace(encoded))
	if err != nil || len(secret) < sha256.Size {
		return nil, configError("guardian.secretEnv must contain a base64-encoded key of at least 32 bytes")
	}
	token := ""
	if copyCfg.TokenEnv != "" {
		token, present = os.LookupEnv(copyCfg.TokenEnv)
		if !present || !validBearerToken(token) {
			return nil, configError("guardian.tokenEnv is unset or contains an invalid bearer token")
		}
	}
	for _, credential := range []string{strings.TrimSpace(encoded), string(secret), token} {
		if credential != "" && (strings.Contains(copyCfg.KeyID, credential) || strings.Contains(copyCfg.Endpoint, credential)) {
			return nil, configError("guardian endpoint or key ID contains a credential")
		}
	}
	tlsConfig := httputil.NewClientTLSConfig()
	if copyCfg.CACertFile != "" {
		logClient.Print("Loading custom CA certificate for ACS client")
		pemBytes, err := os.ReadFile(copyCfg.CACertFile)
		if err != nil {
			return nil, configError("guardian.caCertFile could not be read")
		}
		roots, err := x509.SystemCertPool()
		if err != nil || roots == nil {
			return nil, configError("system certificate pool unavailable")
		}
		if !roots.AppendCertsFromPEM(pemBytes) {
			return nil, configError("guardian.caCertFile contains no valid certificates")
		}
		tlsConfig.RootCAs = roots
	}
	timeout := time.Duration(copyCfg.TimeoutMS) * time.Millisecond
	transport := &http.Transport{
		Proxy:                  nil,
		DialContext:            (&net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}).DialContext,
		TLSClientConfig:        tlsConfig,
		TLSHandshakeTimeout:    timeout,
		ResponseHeaderTimeout:  timeout,
		IdleConnTimeout:        90 * time.Second,
		MaxResponseHeaderBytes: maxEnvelopeBytes,
		MaxIdleConns:           100,
		MaxIdleConnsPerHost:    10,
		DisableCompression:     true,
	}
	client := &Client{
		endpoint: copyCfg.Endpoint, scheme: u.Scheme, keyID: copyCfg.KeyID,
		secret: secret, token: token, timeout: timeout,
		inspectResults:  copyCfg.InspectResults == nil || *copyCfg.InspectResults,
		includePayloads: copyCfg.IncludePayloads,
		servers:         make(map[string]bool, len(copyCfg.Servers)),
		http: &http.Client{
			Transport: transport, Timeout: timeout,
			CheckRedirect: httputil.NoRedirectPolicy,
		},
	}
	for _, id := range copyCfg.Servers {
		client.servers[id] = true
	}
	credentials := []string{encoded, strings.TrimSpace(encoded), string(secret), token}
	for _, env := range os.Environ() {
		name, value, _ := strings.Cut(env, "=")
		lower := strings.ToLower(name)
		if strings.Contains(lower, "token") || strings.Contains(lower, "secret") ||
			strings.Contains(lower, "password") || strings.Contains(lower, "api_key") ||
			strings.HasSuffix(lower, "_key") ||
			strings.HasPrefix(name, "MCP_GATEWAY_AGENT_ID") {
			credentials = append(credentials, value)
		}
	}
	logClient.Printf("ACS client ready: inspectResults=%t, scopedServers=%d, redactedCredentials=%d", client.inspectResults, len(client.servers), len(credentials))
	return client.WithCredentials(credentials...), nil
}

func configError(detail string) error {
	return fmt.Errorf("%w: %s", ErrConfig, detail)
}

func safeEndpoint(u *url.URL) bool {
	if u == nil || u.Host == "" || u.User != nil || u.Opaque != "" ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return u.Scheme == "https" || (u.Scheme == "http" && ip != nil && ip.IsLoopback())
}

func validBearerToken(token string) bool {
	if token == "" {
		return false
	}
	padding := false
	for _, c := range token {
		if c == '=' {
			padding = true
			continue
		}
		valid := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') ||
			(c >= '0' && c <= '9') || strings.ContainsRune("-._~+/", c)
		if padding || !valid {
			return false
		}
	}
	return token[0] != '='
}

// WithCredentials returns an immutable client copy that additionally redacts
// literal deployment credentials, including non-environment gateway agent IDs.
// Register these before invoking tools. The original client is not modified.
func (c *Client) WithCredentials(values ...string) *Client {
	copyClient := *c
	copyClient.credentials = slices.Clone(c.credentials)
	for _, value := range values {
		if value != "" && !slices.Contains(copyClient.credentials, value) {
			copyClient.credentials = append(copyClient.credentials, value)
		}
	}
	slices.SortFunc(copyClient.credentials, func(a, b string) int { return len(b) - len(a) })
	return &copyClient
}

// InScope reports whether a configured server requires Guardian enforcement.
func (c *Client) InScope(serverID string) bool {
	return c != nil && (len(c.servers) == 0 || c.servers[serverID])
}

// InspectResults reports whether final tool results require inspection.
func (c *Client) InspectResults() bool {
	return c != nil && c.inspectResults
}

// CloseIdleConnections releases this client's idle HTTP connections. In-flight
// requests are unaffected; this is safe to call during gateway shutdown.
func (c *Client) CloseIdleConnections() {
	if c != nil {
		c.http.CloseIdleConnections()
	}
}

// Close releases idle connections without interrupting in-flight invocations.
func (c *Client) Close() error {
	c.CloseIdleConnections()
	return nil
}

// NewInvocation freezes the original arguments and opens a cryptographically
// independent session. Arguments are never replaced by Guardian modifications.
func (c *Client) NewInvocation(serverID, toolName string, args any) (*Invocation, error) {
	if c == nil {
		return nil, ErrConfig
	}
	if !c.InScope(serverID) {
		logClient.Printf("Server out of Guardian scope, skipping invocation: serverID=%s", serverID)
		return nil, ErrOutOfScope
	}
	if serverID == "" || toolName == "" {
		logClient.Print("Rejecting invocation: serverID or toolName is empty")
		return nil, ErrArguments
	}
	logClient.Printf("Creating ACS invocation: serverID=%s, toolName=%s", serverID, toolName)
	var raw []byte
	var err error
	if message, ok := args.(json.RawMessage); ok {
		if message == nil {
			raw = []byte("null")
		} else {
			raw = bytes.Clone(message)
		}
	} else {
		raw, err = json.Marshal(args)
	}
	if err != nil || len(raw) == 0 {
		return nil, ErrArguments
	}
	if !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		if _, err := strictObject(raw); err != nil {
			return nil, ErrArguments
		}
	}
	sessionID, err := newUUID()
	if err != nil {
		return nil, ErrState
	}
	id, err := newUUID()
	if err != nil {
		return nil, ErrState
	}
	key, err := sessionKey(c.secret, sessionID)
	if err != nil {
		return nil, ErrState
	}
	return &Invocation{
		client: c, serverID: serverID, toolName: toolName,
		args: raw, sessionID: sessionID, id: id, key: key,
	}, nil
}

func newUUID() (string, error) {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	random[6] = random[6]&0x0f | 0x40
	random[8] = random[8]&0x3f | 0x80
	value := hex.EncodeToString(random[:])
	return value[:8] + "-" + value[8:12] + "-" + value[12:16] + "-" + value[16:20] + "-" + value[20:], nil
}
