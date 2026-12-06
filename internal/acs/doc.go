// Package acs implements an experimental, fail-closed ACS allow/deny client.
//
// The wire contract is pinned to ACS v0.1.0 at UpstreamCommit, specifically
// docs/spec/instrument/{specification,hooks}.md and specification/v0.1.0/
// {request-envelope,response-envelope,handshake}.json in
// https://github.com/GenAI-Security-Project/agent-control-standard.
// It does not claim ACS-Core, provenance, wrapped MCP, or audit-chain
// recomputation. Each tool call has a fresh session; published, signed chain
// heads are checked for shape and carried forward, not independently recomputed.
//
// SecretEnv contains standard base64 encoding of at least 32 cryptographically
// random bytes, matching the pinned Go reference Guardian. HKDF uses the decoded
// bytes, no salt, and the exact session identifier as its info. TokenEnv, when
// configured, contains an HTTP bearer token. Credentials are captured at
// construction, not read on each tool call.
//
// Payload inspection is metadata-only unless IncludePayloads is enabled.
// The payload's mcp_gateway extension commits to the original serialized
// arguments, server and tool using a length-prefixed SHA-256 digest. The
// supported_dispositions, modify_capable, approver_capable and
// authentication_mechanism ClientHello fields are deployment extensions, not
// standardized v0.1.0 capability fields. Guardians must configure the matching
// allow/deny-only policy out of band. No negotiated setting can permit fail-open.
//
// Integrators must register any literal gateway credentials with
// Client.WithCredentials before inspecting payloads. Only sanitized inspection
// copies go to the Guardian; Invocation.Arguments returns the unchanged frozen
// original for backend execution. Inspect must receive the final, already
// DIFC-filtered gateway result. JSON object or array text embedded in strings
// is recursively sanitized; malformed JSON-like text and ambiguous redacted
// property names fail closed. In particular, ordinary text beginning with "{"
// or "[" must itself be valid JSON or inspection fails. Session start/end hooks
// are sent only when negotiated; request and enabled result inspection remain
// mandatory.
package acs
