# Configuration Reference

This document provides the complete field-by-field reference for MCP Gateway configuration.

The gateway advertises MCP Gateway specification version `1.18.0` in its `/health` response. For the upstream specification, see the **[MCP Gateway Configuration Reference](https://github.com/github/gh-aw/blob/main/docs/src/content/docs/reference/mcp-gateway.md)**.

This implementation reference also documents extensions and known differences from that specification, including the upstream `auth` compatibility notes below. These notes do not amend the upstream specification.

## Configuration Formats

MCP Gateway supports two configuration formats:
1. **JSON stdin** — Use with `--config-stdin` flag (primary format for containerized deployments)
2. **TOML file** — Use with `--config` flag for file-based configuration

Repository examples you can copy and adapt:
- [`config.example.toml`](../config.example.toml) — comprehensive TOML example with full field coverage and guard policy examples
- [`config.example-payload-threshold.toml`](../config.example-payload-threshold.toml) — payload size threshold tuning example
- [`example-http-config.json`](../example-http-config.json) — JSON stdin example with an HTTP MCP server definition

### TOML Format (`config.toml`)

TOML files are parsed as **TOML 1.1** using `github.com/BurntSushi/toml` v1.6.0+. If you validate or edit `config.toml` outside the gateway, use a TOML 1.1-compatible tool. This also means TOML 1.1 features such as multi-line inline tables are accepted.

TOML configuration requires `command = "docker"` for stdio-based MCP servers to ensure containerization:

```toml
[gateway]
port = 3000
agent_id = "your-agent-id"

[servers.github]
command = "docker"
args = ["run", "--rm", "-e", "GITHUB_PERSONAL_ACCESS_TOKEN", "-i", "ghcr.io/github/github-mcp-server:latest"]

[servers.github.guard_policies.allow-only]
repos = ["github/gh-aw-mcpg", "github/gh-aw"]
min-integrity = "unapproved"

[servers.safeoutputs]
command = "docker"
args = ["run", "--rm", "-i", "ghcr.io/github/safe-outputs:latest"]

[servers.safeoutputs.guard_policies.write-sink]
accept = ["private:github/gh-aw-mcpg", "private:github/gh-aw"]
sink-visibility = "private"
```

**Important**: Per [MCP Gateway Specification Section 3.2.1](https://github.com/github/gh-aw/blob/main/docs/src/content/docs/reference/mcp-gateway.md#321-containerization-requirement), all stdio-based MCP servers MUST be containerized. The gateway rejects configurations where `command` is not `"docker"`.

For HTTP-based MCP servers, use the `url` field instead of `command`:

```toml
[servers.myhttp]
type = "http"
url = "https://example.com/mcp"
```

> **Format note**: JSON format uses `"guard-policies"` (with hyphen), TOML uses `guard_policies` (with underscore).

### JSON Stdin Format

JSON configuration is the primary format for containerized deployments. Pass via stdin:

```json
{
  "mcpServers": {
    "github": {
      "type": "stdio",
      "container": "ghcr.io/github/github-mcp-server:latest",
      "env": {
        "GITHUB_PERSONAL_ACCESS_TOKEN": ""
      },
      "guard-policies": {
        "allow-only": {
          "repos": ["github/gh-aw-mcpg", "github/gh-aw"],
          "min-integrity": "unapproved"
        }
      }
    },
    "safeoutputs": {
      "type": "stdio",
      "container": "ghcr.io/github/safe-outputs:latest",
      "guard-policies": {
        "write-sink": {
          "accept": ["private:github/gh-aw-mcpg", "private:github/gh-aw"],
          "sink-visibility": "private"
        }
      }
    }
  },
  "gateway": {
    "port": 8080,
    "agentId": "${MCP_GATEWAY_AGENT_ID}",
    "domain": "localhost"
  }
}
```

### Configuration Validation

The gateway provides fail-fast validation with precise error locations (line/column for TOML parse errors), unknown field rejection (typos like `prot` instead of `port` are rejected with an error per spec §4.3.1), and environment variable expansion validation.

### Usage

Run `./awmg --help` for full CLI options. Selected frequently-used flags (run `./awmg --help` for the complete list):

```bash
./awmg --config config.toml                    # TOML config file
./awmg --config-stdin < config.json            # JSON stdin
./awmg --config config.toml --routed           # Routed mode (default)
./awmg --config config.toml --unified          # Unified mode
./awmg --config config.toml --log-dir /path    # Custom log directory
```

## Guardian Configuration

Guardian is an optional **top-level** `guardian` object, alongside `gateway` and
`mcpServers` (JSON) or `servers` (TOML). Omit it to disable Guardian; a present
section activates inspections and must be valid. There is no `enabled` flag.
Guardian provides fail-closed **allow/deny only**, not ACS-Core policy negotiation,
transformation, or remediation. See the Guardian protocol support section for the
supported protocol surface.

For servers in Guardian's result-inspection scope, WASM guard WASI stdout and stderr
are discarded because guards may receive results before Guardian authorizes their
release. Guards for other servers retain the default output behavior.

| TOML key | JSON key | Meaning / default |
| --- | --- | --- |
| `endpoint` | `endpoint` | Required inspection URL. HTTPS except HTTP to a literal loopback IP for development only (`127.0.0.1` or `[::1]`, not DNS `localhost`). Userinfo, query strings, fragments, and malformed hostnames are rejected. |
| `token_env` | `tokenEnv` | Optional deployment environment variable name containing the bearer token. |
| `secret_env` | `secretEnv` | Required deployment environment variable name containing a base64 signing secret (at least 32 decoded random bytes). |
| `key_id` | `keyId` | Required non-empty signing key identifier. |
| `timeout_ms` | `timeoutMs` | Inspection timeout in milliseconds, `1..300000`; omitted or `0` defaults to `10000`. |
| `protocol_version` | `protocolVersion` | Defaults to `0.1.0`, the only accepted version. |
| `servers` | `servers` | Empty/omitted means all configured servers. Otherwise exact configured server IDs only; duplicates and wildcards are rejected. |
| `inspect_results` | `inspectResults` | Inspect tool results as well as calls; defaults to `true`. |
| `include_payloads` | `includePayloads` | Defaults to `false`: only metadata and SHA-256 digests are sent. Set to `true` only when sending full payloads to Guardian is authorized. |
| `ca_cert_file` | `caCertFile` | Optional absolute path to a PEM bundle that adds trusted CAs for Guardian TLS. Every certificate must be a CA; leaf certificates are rejected. |

```toml
[guardian]
endpoint = "https://guardian.example.com/inspect"
secret_env = "GUARDIAN_SIGNING_SECRET"
key_id = "deployment-key"
servers = ["github"]
```

Equivalent JSON object to add at the top level of a valid stdin configuration:

```json
{
  "guardian": {
    "endpoint": "https://guardian.example.com/inspect",
    "secretEnv": "GUARDIAN_SIGNING_SECRET",
    "keyId": "deployment-key",
    "servers": ["github"]
  }
}
```

**Deployment security:** Environment names must match `[A-Za-z_][A-Za-z0-9_]*`.
Use the literal name `GUARDIAN_SIGNING_SECRET`, never its value or
`${GUARDIAN_SIGNING_SECRET}`. Guardian settings are excluded from JSON stdin's
global environment expansion. Config validation checks references, not environment
existence or credential contents; the Guardian client validates those at startup.
Keep these variables deployment-only: never route Guardian token or signing-secret
variables into MCP server `env`, Docker arguments, headers, or agent credentials.
Validation rejects exact credential environment names in server `env` and Docker
environment flags, credential variable expansions under other names, and copies
of non-empty deployment credential values in server environment values, headers,
arguments (including entrypoint arguments), URLs, or agent credentials. These
checks apply to all configured backends, not just the Guardian inspection scope.
Both the encoded signing secret and valid decoded keying bytes are protected.
Docker runtime `--env-file` flags are rejected while Guardian is active because
their credential-forwarding contents cannot be inspected safely.
JSON stdin also rejects expansion of these credentials anywhere outside the
Guardian object, including aliases whose deployment values match the credentials.
Unknown Guardian fields are rejected in both formats. HTTP loopback is strictly a
development exception; use HTTPS in deployments.

### Guardian protocol support (experimental)

This implementation pins **ACS Instrument v0.1.0** and the schemas, MCP integration
document, reference implementations, and decision log at
[`GenAI-Security-Project/agent-control-standard@6017441c2b5e6247f5f53f51bf641dd4a8b80c22`](https://github.com/GenAI-Security-Project/agent-control-standard/tree/6017441c2b5e6247f5f53f51bf641dd4a8b80c22).
The normative [Instrument specification](https://github.com/GenAI-Security-Project/agent-control-standard/blob/6017441c2b5e6247f5f53f51bf641dd4a8b80c22/docs/spec/instrument/specification.md)
and [decision log](https://github.com/GenAI-Security-Project/agent-control-standard/blob/6017441c2b5e6247f5f53f51bf641dd4a8b80c22/docs/decisions/index.md)
are evolving independently. This is a deliberately limited enforcement-point
integration, **not a claim of ACS-Core or complete ACS conformance**.

| Surface | Support / limitation |
| --- | --- |
| Transport | JSON-RPC 2.0 HTTP POST. No redirects, environment-configured HTTP proxies, retries, notifications, streaming, or batches. |
| Negotiation | `handshake/hello`, pinned version, transport, evaluated methods, HMAC signatures, and bounded request timeouts. No conformance profiles or provenance production are advertised. |
| Lifecycle | A fresh random ACS session per eligible MCP invocation: hello, negotiated `steps/sessionStart`, request, optional result, negotiated `steps/sessionEnd`. The request hook and enabled result hook are required. Not a complete agent conversation or cumulative session context. Gateway authentication identities are never used as ACS identifiers. |
| Request authorization | `steps/toolCallRequest` after mandatory local delegation, per-agent, allowed-tool, budget, and DIFC checks. Only the frozen authorized operation is sent to the backend. Guard-internal metadata enrichment is not separately instrumented. |
| Result inspection | `steps/toolCallResult`, correlated with `request_id_ref`, after local DIFC response enforcement and before release. Inspection covers the MCP result, JSON-RPC errors, and all retained data used by payload middleware (including metadata). A denial withholds both the MCP result and intermediate middleware data. It cannot roll back side effects of a completed tool. |
| Dispositions | Only `allow` and `deny`. `modify`, `ask`, `defer`, unknown dispositions, invalid decisions, and communication or cryptographic failures block execution or result release. There is no modification or approval workflow. |
| Cryptography | Required HMAC-SHA256 signatures using HKDF-SHA256, session ID as UTF-8 info, no salt, 32-byte derived key; RFC 8785 JCS over the complete envelope without its signature. Pre-shared secrets are provisioned out of band. Asymmetric, hybrid, PQC, and key rotation are not implemented. |
| Replay / substitution | Fresh UUID request IDs, timestamps, nonces, strict JSON-RPC and ACS request correlation, and per-session response verification. Decisions are never cached or reused. |
| Data minimization | Metadata and a digest of the exact operation by default. Payload inspection is opt-in and secrets are redacted. Guardians must not interpret omitted/redacted content as fully inspected data. No backend headers, environment, agent authentication, or Guardian credentials are attached. |
| Context chain | Carry the Guardian's published chain head where supplied. No independent ContextEntry chain recomputation or non-repudiation claim. |
| Observability | Metadata-only `guardian_enforcement` events (`_schema: "guardian-enforcement/v1"`) in the existing JSONL and operational logs: hashed local session and policy IDs, invocation/request/Guardian-session IDs, server/tool, disposition, latency, failure category, and actual outcome. No payloads or Guardian reasoning are logged. No new ACS OpenTelemetry semantic conventions are introduced. |
| MCP wrapping | `protocols/MCP/*` was evaluated but is not advertised or used. Standard tool hooks suffice for this scope; discovery, prompts, resources, native operations, and agent-engine hooks remain outside it. |

**Pinned-spec differences:** D-036/D-045 change the published default failure
posture from proceed to deny; this integration always denies regardless of the
Guardian's preference. D-040/D-046 make refusals, integrity failures, and HTTP 429
blocking; they are blocking here too. D-039 requires signing every response,
including ServerHello, although `handshake.json` does not declare its signature
property. Signed ServerHello uses `result.signature`, consistent with the
decision-result envelope, matching the pinned Go reference Guardian; an unsigned
handshake is rejected. The `supported_dispositions`, `modify_capable`, and
`approver_capable` hello extensions advertise this client's limited capability,
but v0.1 defines no disposition-negotiation fields. Per §6.5/§9.2, configure the
Guardian's policy for `agent_id: "mcp-gateway"` out of band to support only
allow/deny; unknown extensions may be ignored. Unsupported dispositions still
block locally. The `payload.mcp_gateway` extension carries length-delimited
operation and payload SHA-256 commitments, payload size, and inspection mode.
These gateway extensions are not new ACS normative fields.

Session-end delivery is bounded best-effort audit finalization, not an additional
authorization decision. Its failure is recorded and cannot undo an executed
operation. A Guardian outage during request authorization or result inspection
always fails closed.

**Interoperability:** `TestPinnedReferenceRequestAndResponseVectors` checks the
upstream Go Guardian's HKDF, JCS, and signed request/response vectors.
`TestGuardianUpstreamReference` additionally exercises the gateway against the
unchanged pinned upstream
[`examples/custom-engine`](https://github.com/GenAI-Security-Project/agent-control-standard/tree/6017441c2b5e6247f5f53f51bf641dd4a8b80c22/reference-implementations/agt-go/examples/custom-engine)
Guardian over HTTP: a signed request/result lifecycle succeeds, and an invalid
request signature prevents backend execution. This example needs Go 1.27.4 but
no LLM or native AGT runtime. Normal repository tests do not fetch or start it.

To repeat the live test, download the upstream source archive at the pinned
commit, generate a temporary base64 secret with `openssl rand -base64 32`, and
start the example from its directory with that secret in `ACS_HMAC_SECRET` and
`ACS_HMAC_KEY_ID=interoperability-test`. Then, from the gateway checkout:

```bash
# Use the same temporary secret as the reference Guardian; do not log it.
export AWMG_ACS_REFERENCE_URL=http://127.0.0.1:8788/acs
export AWMG_ACS_REFERENCE_KEY_ID=interoperability-test
export AWMG_ACS_REFERENCE_SECRET="$ACS_HMAC_SECRET"
go test ./internal/server -run '^TestGuardianUpstreamReference$' -count=1 -v
```

Measure the additional Guardian gating cost (four HTTP round trips per invocation
without result inspection, five with it) with:

```bash
go test ./internal/acs -run '^$' -bench BenchmarkInvocationRoundTrips -benchmem
```

Network distance and the Guardian's evaluator cost dominate production latency;
the loopback benchmark is not an SLA.

## Server Configuration Fields

- **`type`** (optional): Server transport type
  - `"stdio"` - Standard input/output transport (default)
  - `"http"` - HTTP transport (fully supported)
  - `"local"` - Alias for `"stdio"` (backward compatibility)

- **`container`** (required for stdio in JSON format): Docker container image (e.g., `"ghcr.io/github/github-mcp-server:latest"`)
  - Supports an optional `@sha256:<64 hex characters>` digest suffix, with or without a tag (e.g., `ghcr.io/owner/image:tag@sha256:<digest>` or `ghcr.io/owner/image@sha256:<digest>`), per specification 1.18.0 section 4.1.2
  - Automatically wraps as `<runtime> run --rm -i <container>` where `<runtime>` defaults to `docker`
  - **Note**: The `command` field is NOT supported in JSON stdin format (stdio servers must use `container` instead)
  - **TOML format uses `command` and `args` fields - `command` must match the configured runtime command (default: `"docker"`)**

- **`gateway.containerRuntime`** (optional): Container runtime for stdio `container` launches in JSON stdin configs
  - Supported values: `"docker"` (default), `"podman"`
  - Can be overridden by environment variable `MCP_GATEWAY_CONTAINER_RUNTIME`
  - If `MCP_GATEWAY_CONTAINER_RUNTIME` is set to an unsupported value, it is ignored and the configured/default runtime is used

- **`gateway.dockerless`** (optional, JSON stdin only): Run containerized stdio MCP servers with Podman without requiring Docker
  - Defaults to `false`
  - When `true`, Podman takes precedence over `MCP_GATEWAY_CONTAINER_RUNTIME`
  - `gateway.containerRuntime`, when also set, must be `"podman"`
  - `gateway.containerRuntimeCommand`, when also set, must point to a `podman` executable

```json
{
  "gateway": {
    "dockerless": true
  }
}
```

- **`gateway.containerRuntimeCommand`** (optional): Override runtime binary/path (for example, `"/usr/bin/podman"` or `"nerdctl"`)

- **`gateway.containerRuntimeArgs`** (optional): Additional runtime-level args inserted before `run` for JSON stdin `container` launches
  - Example: `["--namespace", "k8s.io"]`

- **`entrypoint`** (optional): Custom entrypoint for the container
  - Overrides the default container entrypoint
  - Applied as `--entrypoint` flag to Docker

- **`entrypointArgs`** (optional): Arguments passed to container entrypoint
  - Array of strings passed after the container image

- **`args`** (optional): Additional Docker runtime arguments inserted before the container image name
  - Array of strings passed to `<runtime> run` before the container image
  - Example: `["--network", "host"]`
  - Useful for advanced container runtime configurations
  - Options that would bypass the host mount policy (`--mount`, `--volumes-from`, `--privileged`, `--device`) are rejected at launch time

### Rootless Podman Notes

When using `gateway.containerRuntime: "podman"` in containerized/Kubernetes environments, ensure your runtime supports rootless execution prerequisites (for example user namespaces and `/dev/fuse` availability where required by your storage driver).

- **`mounts`** (optional): Volume mounts for the container
  - Array of strings in format `"source:dest:mode"`
  - `source` - Host path to mount (can reference environment variables, e.g. `${HOME}`, because JSON stdin applies `${VAR}` expansion globally across all fields before parsing)
  - `dest` - Container path where the volume is mounted
  - `mode` - Either `"ro"` (read-only) or `"rw"` (read-write)
  - Example: `["/host/config:/app/config:ro", "/host/data:/app/data:rw"]`
  - **Enforced at launch time**: before a container-backed MCP server is started, the launcher independently validates every mount against a trusted host-path allowlist (see [Host mount policy](#host-mount-policy)). Mounts outside the allowed roots, symlink or `..` escapes, and read-write mounts under read-only roots are rejected with a configuration error.

### Host Mount Policy

The gateway applies a default-deny host-path policy immediately before launching a container-backed (stdio) MCP server. The allowlist is owned by the launcher and is never derived from MCP server configuration.

Default allowed roots:

- `$GITHUB_WORKSPACE` (read-only)
- The gateway working directory (read-only)
- The system temporary directory, e.g. `/tmp` (read-write; used for gateway logs and large payload exchange)

Enforcement rules:

- Host sources are canonicalized (symlinks and `..` components resolved) before the allowlist check.
- Mounts whose canonicalized source is outside every allowed root are rejected.
- Read-write mounts (`:rw`, or a declaration with no mode) are only permitted under roots explicitly marked writable.
- Container runtime options that bypass structured mount declarations are rejected: `--mount`, `--volumes-from`, `--privileged`, and `--device`.

Operators can replace the default allowlist with `MCP_GATEWAY_ALLOWED_MOUNT_ROOTS`, a comma-separated list of `path[:ro|:rw]` entries (default `ro`), for example:

```bash
MCP_GATEWAY_ALLOWED_MOUNT_ROOTS="/srv/workspace:ro,/var/lib/mcp-data:rw"
```

Non-absolute entries and the filesystem root (`/`) are ignored. When the resulting allowlist is empty, all mounts are denied.

- **`env`** (optional): Environment variables
  - Set to `""` (empty string) for passthrough from host environment
  - Set to `"value"` for explicit value
  - Use `"${VAR_NAME}"` for environment variable expansion (JSON stdin format only; fails if undefined)
  - **TOML note**: For passthrough, use `""` (empty string) or provide explicit values; `${VAR_NAME}` syntax is not expanded in TOML server `env` values

- **`url`** (required for http): HTTP endpoint URL for `type: "http"` servers
  - All HTTP MCP connections reject redirects, including same-origin redirects, across Streamable HTTP, SSE, and plain JSON-RPC fallback. Configure the final MCP endpoint URL directly; static headers and OIDC tokens are never forwarded to redirect targets.
  - The plain JSON-RPC fallback rejects response bodies larger than 16 MiB rather than returning a partial message.

- **`headers`** (optional): HTTP headers to include in requests (for `type: "http"` servers)
  - Map of header name to value (e.g., `{"Authorization": "Bearer token"}`)

- **`caCertFile`** (optional JSON stdin) / **`ca_cert_file`** (optional TOML): Path to a PEM file containing CA certificates trusted only for this HTTP server's outbound TLS connections. System trust remains enabled, and certificate and hostname verification are not disabled. Relative paths are resolved from the gateway's working directory. Unreadable files or files without valid CA certificates cause the connection to fail with an error that does not include certificate contents.

- **`auth`** (optional, HTTP servers only): Upstream authentication configuration
  - Only supported for `type: "http"` servers; using `auth` with stdio servers returns a validation error
  - **Specification scope**: Specification `1.18.0` §4.1.2 refers to §7.6, whose auth field list defines only `type` and `audience`. The `provider`, `azureTenantId`, `azureClientId`, `azureScope`, and `azureCloud` fields documented below are MCP Gateway implementation extensions for Microsoft Entra federation, not fields defined by that specification version. Their contract is defined by this reference and the bundled configuration schema; the JSON stdin schema still rejects unrecognized `auth` fields. Standardizing these extensions requires an upstream specification update to §4.1.2 and §7.6.
  - Currently supports this `type`:
    - `"github-oidc"` — Obtains a GitHub Actions OIDC token and attaches it as `Authorization: Bearer <token>` on every request to the HTTP backend. Requires the GitHub Actions job to have `permissions: { id-token: write }`.
  - **`provider`** (optional): Set to `"azure"` to exchange the GitHub assertion for a Microsoft Entra access token. Omit it to preserve direct GitHub OIDC authentication.
  - **`audience`** (optional): Audience requested for the GitHub OIDC assertion. Defaults to the server URL for direct authentication, or `api://AzureADTokenExchange` for Azure.
  - **`azureTenantId`** and **`azureClientId`** (required when `provider` is `"azure"`; TOML `azure_tenant_id` and `azure_client_id`): Non-blank Entra tenant ID and federated application client ID.
  - **`azureScope`** (optional for Azure; TOML `azure_scope`): Non-blank scope requested for the Entra access token. Defaults to `https://cognitiveservices.azure.com/.default` when omitted.
  - **`azureCloud`** (optional for Azure; TOML `azure_cloud`): Authority cloud for token exchange: `public` (default), `usgovernment`, or `china`. For sovereign clouds, configure `audience` and `azureScope` to match your federated credential and target resource; the defaults are for public Azure. For example, Azure US Government commonly uses `api://AzureADTokenExchangeUSGov` as the audience.
  - **Startup validation (known specification divergence)**: For either direct GitHub OIDC or the Azure provider, an unset or empty `ACTIONS_ID_TOKEN_REQUEST_URL` causes configuration loading to return an error and prevents gateway startup. `ACTIONS_ID_TOKEN_REQUEST_TOKEN` is used for token acquisition but is not checked by startup validation. This retains the fail-fast behavior established in [#3364](https://github.com/github/gh-aw-mcpg/issues/3364) and [#3538](https://github.com/github/gh-aw-mcpg/issues/3538), rather than the startup log plus deferred first-access error required by specification `1.18.0` §7.6.1 behavior step 2. The launcher's startup-log/first-access fallback applies only when configuration validation is bypassed. Revising §7.6.1 to match fail-fast validation is the preferred resolution proposed in [#17106](https://github.com/github/gh-aw-mcpg/issues/17106); a specification-owner decision is still required before changing this runtime contract.
  - GitHub assertions and Entra access tokens are cached and refreshed before expiry. The gateway handles the exchange; OIDC request credentials and access tokens are not passed to the MCP agent.
  - Example:
    ```json
    "my-http-server": {
      "type": "http",
      "url": "https://my-internal-mcp.example.com",
      "auth": {
        "type": "github-oidc",
        "audience": "https://my-internal-mcp.example.com"
      }
    }
    ```
  - Azure AI Gateway example:
    ```toml
    [servers.azure-ai-gateway]
    type = "http"
    url = "https://YOUR_GATEWAY_HOST/default/toolservers/YOUR_SERVER_NAME/mcp"

    [servers.azure-ai-gateway.auth]
    type = "github-oidc"
    provider = "azure"
    azure_tenant_id = "${AZURE_TENANT_ID}"
    azure_client_id = "${AZURE_CLIENT_ID}"
    azure_scope = "${AZURE_AI_GATEWAY_SCOPE}"
    # azure_cloud = "usgovernment"
    ```
    Configure the Entra application's federated credential to trust the workflow's GitHub OIDC issuer, subject, and `api://AzureADTokenExchange` audience, and grant the application access to the gateway. Set the three referenced variables in the gateway process environment.

- **`tools`** (optional): List of tool names to allow for this server
  - Enforced at runtime: tools not in this list are hidden from `tools/list` responses and rejected when invoked via `tools/call` (for example, as an MCP/tool error)
  - Use `["*"]` (wildcard) to allow all tools (default behavior when field is omitted)
  - Example: `["get_file_contents", "search_code"]` (only these tools are accessible)

- **`prompts`** (optional): List of prompt names to allow for this server
  - Enforced at runtime: prompts not in this list are hidden from `prompts/list` responses and rejected if invoked via `prompts/get`
  - Use `["*"]` (wildcard) to allow all prompts (default behavior when field is omitted)
  - Prompt retrieval runs through session initialization, per-agent server authorization, and the configured DIFC guard pipeline
  - Example: `["assign_coding_agent", "issue_to_fix_workflow"]`

- **`tool_response_filters`** (optional): Per-tool jq expressions that transform tool response data before it is returned to the agent and before large-payload preview/schema processing runs
  - Map key: tool name; map value: jq expression string
  - Expressions are validated at startup (compile check); invalid jq causes startup/config validation failure
  - Startup validation does not execute the filter or verify it against response data. At runtime, a filter must produce exactly one value; errors (including type errors on null/missing fields or `error(...)`), no output (`empty` or `halt`), and multiple outputs cause a warning to be logged and the original, unfiltered response to continue through normal large-payload processing (**fail-open**). This can disclose sensitive fields if a filter is being used for redaction.
  - Filters are for response shaping only, not access control or deterministic security redaction. Do **not** rely on `tool_response_filters` to remove secrets, PII, or policy-restricted data. Use fail-closed controls (for example, server/tool allowlists and DIFC guards) to prevent sensitive data exposure. When the first content item is JSON text, only that item is filtered and subsequent items are preserved; error results bypass filtering entirely.
  - Runtime variables such as `$serverID` and `$sessionID` are not provided. Locally bound jq variables (`. as $value | ...`) are supported; `$ENV` and `env` expose no process environment variables.
  - JSON key name is intentionally snake_case: `tool_response_filters` (there is no `toolResponseFilters` alias)
  - Example:
    ```json
    "tool_response_filters": {
      "search_code": ".results[:20]",
      "get_file_contents": "{path: .path, sha: .sha, content: .content}"
    }
    ```

- **`registry`** (optional): Informational URI to the server's entry in an MCP registry
  - Used for documentation and discoverability purposes only; not used at runtime

- **`guard`** (optional): Name of the guard to use for this server (DIFC)
  - References a guard defined in the top-level `[guards]` section
  - Enables per-server DIFC guard assignment independent of `guard-policies`
  - Example: `guard = "github"` (uses the guard named `github` from `[guards.github]`)
  - Worked example (TOML):
    ```toml
    [guards.github]
    type = "wasm"
    path = "guards/github-guard/github_guard.wasm"

    [servers.github]
    command = "docker"
    args = ["run", "--rm", "-i", "ghcr.io/github/github-mcp-server:latest"]
    guard = "github"
    ```
  - Worked example (JSON stdin):
    ```json
    {
      "guards": {
        "github": {
          "type": "wasm",
          "path": "guards/github-guard/github_guard.wasm"
        }
      },
      "mcpServers": {
        "github": {
          "type": "stdio",
          "container": "ghcr.io/github/github-mcp-server:latest",
          "guard": "github"
        }
      }
    }
    ```

- **`connectTimeout`** (preferred JSON) / **`connect_timeout`** (legacy JSON alias, HTTP servers only): Per-transport connection timeout in seconds for connecting to HTTP backends. The gateway tries streamable HTTP, then SSE, then plain JSON-RPC over HTTP POST in sequence; this timeout applies to each attempt. It does **not** set the end-to-end `tools/call` execution timeout. Default: `30`.

- **`toolTimeout`** (preferred JSON) / **`tool_timeout`** (legacy JSON alias, optional): Per-server tool invocation timeout in seconds. When set to a positive value, overrides the global tool timeout for `tools/call` requests to this specific server. This allows reusable shared workflow components wrapping long-running HTTP MCP servers to set an appropriate timeout once, without requiring every consumer to configure `MCP_GATEWAY_TOOL_TIMEOUT`. Minimum: `10`. Omit the field (or set to `0`) to fall back to the global timeout.
  - Global timeout field name: **`toolTimeout`** in stdin JSON (`gateway.toolTimeout`), **`tool_timeout`** in TOML (`[gateway]` → `tool_timeout`)
  - Example (stdin JSON): `"toolTimeout": 600` on an HTTP MCP server that may take up to 10 minutes
  - Example (TOML): `tool_timeout = 600` under a `[servers.my-server]` section

- **`required`** (boolean, default `true`): An HTTP or stdio server that cannot connect blocks startup unless you set `"required": false` in its JSON object or `required = false` in its TOML server table. Optional connection failures produce warnings. If every server is optional, at least one must connect. Configuration and policy validation still apply.
  - For HTTP backends that start after the gateway, set `GH_AW_MCP_DEFERRED_SERVERS` in the gateway process or container to a comma-separated list of exact server IDs (for example, `awf-enclave`). When `required` is omitted, connection failures for listed HTTP servers produce warnings even if no backend is connected yet. Routed requests retry discovery after startup. Explicit `required` settings take precedence.

### Late-starting HTTP backends

Routed mode supports HTTP MCP servers that are configured before their upstream process
starts. To allow startup before any backend connects, omit `required` and include
the server's exact ID in the gateway's comma-separated `GH_AW_MCP_DEFERRED_SERVERS`
list. Alternatively, set `required` to `false` if another backend will connect at startup.
Explicit `required` settings take precedence.

The gateway keeps `/mcp/<server-id>` available for retries.
Before creating a routed MCP session, the gateway retries backend
initialization and `tools/list`. Until discovery succeeds, the route returns HTTP 503 with
`backend_unavailable`; callers should retry the `initialize` handshake. Failed discovery
attempts are coalesced per backend and rate-limited to one attempt per second.

Each connection attempt uses the server's `connectTimeout`. The global
`gateway.startupTimeout` applies to stdio process startup and does **not** extend HTTP
backend retries. Tool execution uses the per-server `toolTimeout`, or
`gateway.toolTimeout` when the server field is omitted. Gateway health and unrelated
server routes remain available while one HTTP upstream is unavailable.

The gh-aw-firewall enclave integration uses the following JSON stdin contract:

```json
{
  "mcpServers": {
    "awf-enclave": {
      "type": "http",
      "url": "http://awf-enclave-mcp:8080/mcp",
      "headers": {
        "Authorization": "Bearer ${AWF_ENCLAVE_MCP_CAPABILITY}"
      },
      "tools": ["enclave_run_script", "enclave_run_agent"],
      "connectTimeout": 120,
      "toolTimeout": 150
    }
  }
}
```

- `tools` must contain only the enclave executors enabled for the run.
- `toolTimeout` must be at least the largest enabled enclave timeout plus 30 seconds.
- JSON stdin expands `AWF_ENCLAVE_MCP_CAPABILITY` before validation. The capability must
  be present in the mcpg environment, but must not be passed to the primary agent.
- The firewall readiness endpoint is the routed mcpg URL ending in
  `/mcp/awf-enclave`. Readiness is established with `initialize`,
  `notifications/initialized`, and a complete allowlisted `tools/list`.
- This contract requires MCP Gateway specification version `1.15.0` and an mcpg build
  newer than `v0.4.8` that includes late HTTP backend registration. The gh-aw compiler
  follow-up must pin the first released image containing that change rather than
  `v0.4.8`.

- **`rate_limit_threshold`** (optional, TOML config only): Number of consecutive rate-limit errors from this backend that will trip the circuit breaker (transition CLOSED → OPEN). When OPEN, requests are immediately rejected until the breaker is eligible to transition to HALF-OPEN again; this is normally controlled by `rate_limit_cooldown`, but if the gateway knows an upstream rate-limit reset time (for example from response headers or parsed tool error text), that reset time takes precedence. **Not available in JSON stdin format.** Default: `3`.

- **`rate_limit_cooldown`** (optional, TOML config only): Default number of seconds before the circuit breaker allows a single probe request (transition OPEN → HALF-OPEN). If the gateway knows an upstream rate-limit reset time, it uses that reset time instead of this cooldown to decide when to probe again. If the probe succeeds the circuit closes; if rate-limited again it re-opens. **Not available in JSON stdin format.** Default: `60`.

- **`working_directory`** (optional, TOML format only): Working directory for the server process
  - **Note**: This field is parsed and stored but not yet implemented in the launcher; it has no runtime effect currently

## Guard Policies (`guard-policies`)

Guard policies provide access control at the MCP gateway level. A server's guard-policies must contain **either** `allow-only` **or** `write-sink`, not both.

- **`allow-only`**: Restricts which repositories a guard allows (used for GitHub MCP server)
- **`write-sink`**: Marks a server as a write-only output channel that accepts writes from agents with matching secrecy labels

> **Format note**: JSON format uses `"guard-policies"` (with hyphen), TOML uses `guard_policies` (with underscore).

### allow-only (GitHub MCP server)

Controls repository access with the following structure:
```json
"guard-policies": {
  "allow-only": {
    "repos": ["github/gh-aw-mcpg", "github/gh-aw"],
    "min-integrity": "unapproved"
  }
}
```
TOML equivalent:
```toml
[servers.github.guard_policies.allow-only]
repos = ["github/gh-aw-mcpg", "github/gh-aw"]
min-integrity = "unapproved"
```

- **`repos`**: Repository access scope
  - `"all"` - All repositories accessible by the token
  - `"public"` - Public repositories only
  - Array of patterns:
    - `"owner/repo"` - Exact repository match
    - `"owner/*"` - All repositories under owner
    - `"owner/prefix*"` - Repositories with name prefix under owner

- **`min-integrity`**: Minimum integrity level required. Integrity levels are determined by the GitHub MCP server based on the `author_association` field of GitHub objects and whether the object is reachable from the main branch:
  - `"none"` - No integrity requirements (includes objects with author_association: FIRST_TIMER, NONE)
  - `"unapproved"` - Unapproved contributor level (includes objects with author_association: CONTRIBUTOR, FIRST_TIME_CONTRIBUTOR)
  - `"approved"` - Approved contributor level (includes objects with author_association: OWNER, MEMBER, COLLABORATOR)
  - `"merged"` - Merged to main branch (any object reachable from the main branch, regardless of authorship)

- **`blocked-users`** *(optional)*: Array of GitHub usernames whose content is unconditionally blocked. Items from these users receive `blocked` integrity (below `none`) and are always denied, even when `min-integrity` is `"none"`. Cannot be overridden by `approval-labels` or `trusted-users`.
  PR files and diffs are checked against the parent PR author's GitHub login; commit reads, commit search results, and releases are checked against each item's author. When this deny-list is nonempty, these responses fail closed if the account login cannot be established (including a failed parent PR lookup). Git commit display names and email addresses are not account identities and are never used to infer a login. Consequently, minimized commit responses exposing only name/email are denied even if the actual author is not blocked; use a response with GitHub-provided account identity to permit them. Without a deny-list, existing integrity classification is unchanged.

- **`approval-labels`** *(optional)*: Array of GitHub label names that promote a content item's effective integrity to `approved` when present. Uses `max(base, approved)` so it never lowers integrity. Does not override `blocked-users`.

- **`trusted-users`** *(optional)*: Array of GitHub usernames whose content is elevated to at least `approved` integrity, including bot logins such as `github-actions[bot]`. Useful for granting specific external contributors the same treatment as repository members without lowering `min-integrity` globally. Uses `max(base, approved)` so it never lowers integrity. Does not override `blocked-users` or explicit demotion rules. Trust applies to each item's own author: trusting an issue author does not elevate comments by other authors.

- **`tool-call-limits`** *(optional)*: Map of tool names to per-session call limits enforced by the gateway. Positive values cap how many times that tool may be called in one session; `0` or an omitted entry leaves the tool unlimited.

- **Meaning**: Restricts the GitHub MCP server to only access specified repositories. Tools like `get_file_contents`, `search_code`, etc. will only work on allowed repositories. Attempts to access other repositories will be denied by the guard policy.

#### PR code review and content integrity

PR metadata access is not authorization to read the proposed code. In particular:

| Read | Content integrity |
|---|---|
| `pull_request_read` with `get_files` or `get_diff` | `none` (no revision-bound content endorsement) |
| `get_file_contents` with a non-empty `sha` | `none`, even if `ref` is also `main` |
| `get_file_contents` with a non-default `ref`, including a SHA or `refs/pull/...` | `none` |
| File reads in the existing default-branch context (no revision, or `ref` of `main`, `master`, or `HEAD`) | `merged` |

The direct-file rules also apply to `get_file_contents_ff_fields_param` and
`get_file_blame`. A SHA identifies content; it does not prove that the content was
approved or is reachable from the default branch. The guard does not currently
verify that reachability for arbitrary SHA reads.

**Reviewing arbitrary PR patches while retaining `min-integrity: approved` is
not currently supported.** There is no configuration for endorsing a specific PR
head revision. PR author membership, `trusted-users`, `approval-labels`, and an
approved PR metadata response do not authorize the diff or file patches. A
revision-bound approval mechanism would need to validate the exact content
revision (and invalidate approval after a head change), while preserving
blocked-user and refusal/demotion precedence; ordinary PR labels are not such
a mechanism.

Supported policy choices are:

- **Keep `approved`**: stop on a content-integrity denial and report the review as
  incomplete, identifying unread files/PRs. Do not fetch denied content through
  another API, raw URL, checkout, or direct file read. A successful read in an
  older gateway (including the reported v0.4.37 behavior) is not evidence of
  content approval or complete review coverage.
- **Explicitly permit untrusted input for a dedicated reviewer**: a policy owner
  may configure `{"allow-only":{"repos":["owner/repo"],"min-integrity":"none"}}`
  on an isolated review agent, with narrowly scoped tools and controlled output
  handling. This is a deliberate relaxation of that reviewer's integrity floor,
  **not** an authorization preserving the original `approved` policy. Do not
  silently apply it to a privileged agent or treat its output as approved data.
  Repository/secrecy restrictions and blocked-user checks still apply where
  author identity is available; authorless patches cannot be attributed to or
  screened by PR-author identity.

### write-sink (output servers)

Marks a server as a write-only output channel. **Write-sink is required for ALL output
servers** (e.g., `safeoutputs`) when DIFC guards are enabled on any other server. Without
it, the output server gets a noop guard that classifies operations as reads with empty
labels, causing integrity violations when the agent has integrity tags from other guards.

When an agent reads from a guarded server (e.g., GitHub with `allow-only`), it acquires
secrecy and integrity labels. The write-sink guard solves this by classifying all
operations as writes and accepting writes from agents whose secrecy labels match the
configured `accept` patterns.

Static `allow-only.repos` and `write-sink.accept` owner/repository scopes are
trimmed and ASCII-lowercased for validation and policy use, keeping source secrecy
labels aligned with accepted write-sink tags. For example,
`private:bashrusakh/DeskForge` matches `private:bashrusakh/deskforge` without
broadening the exact repository boundary. Visibility prefixes must remain
lowercase; dynamic and delegated selectors remain strict.

#### sink-visibility (CRITICAL for security)

The `sink-visibility` field declares the visibility of the output channel's target
repository. **The gh-aw compiler MUST check the safe-outputs target repository visibility
and set this field accordingly** to prevent the GitLost vulnerability class — data
exfiltration from private repos to public outputs via prompt injection.

| `sink-visibility` | Behavior | Use when |
|---|---|---|
| `"public"` | Blocks any agent with non-empty secrecy from writing | Target repo is public |
| `"private"` | Standard accept-pattern matching | Target repo is private |
| `"internal"` | Same as `"private"` | Target repo is org-internal |
| *(omitted)* | Standard accept-pattern matching (backward compatible) | Legacy configs |

When `sink-visibility` is `"public"`, the guard sets resource secrecy to EMPTY regardless
of `accept` patterns. The DIFC evaluator's write check (`agentSecrecy ⊆ resourceSecrecy`)
then fails for any agent with non-empty secrecy — because no non-empty set is a subset
of the empty set. This blocks exfiltration even if the agent was tricked into reading
private data via prompt injection.

**Example: Public repo target (blocks tainted agents):**
```json
"guard-policies": {
  "write-sink": {
    "accept": ["*"],
    "sink-visibility": "public"
  }
}
```

**Example: Private repo target (standard matching):**
```json
"guard-policies": {
  "write-sink": {
    "accept": ["private:owner/repo1", "private:owner/repo2"],
    "sink-visibility": "private"
  }
}
```

For exact repos (`repos=["owner/repo1", "owner/repo2"]`):
```json
"guard-policies": {
  "write-sink": {
    "accept": ["private:owner/repo1", "private:owner/repo2"],
    "sink-visibility": "private"
  }
}
```

For prefix wildcard repos (`repos=["owner/prefix*"]`):
```json
"guard-policies": {
  "write-sink": {
    "accept": ["private:owner/prefix*"],
    "sink-visibility": "private"
  }
}
```

For broad access (`repos="all"` or `repos="public"`) with a **public** target repo:
```json
"guard-policies": {
  "write-sink": {
    "accept": ["*"],
    "sink-visibility": "public"
  }
}
```

For broad access (`repos="all"` or `repos="public"`) with a **private** target repo:
```json
"guard-policies": {
  "write-sink": {
    "accept": ["*"],
    "sink-visibility": "private"
  }
}
```

TOML equivalents:
```toml
# Public sink (blocks tainted agents)
[servers.safeoutputs.guard_policies.write-sink]
accept = ["*"]
sink-visibility = "public"

# Private sink (standard matching)
[servers.safeoutputs.guard_policies.write-sink]
accept = ["private:owner/repo1", "private:owner/repo2"]
sink-visibility = "private"
```

- **`accept`**: Array of secrecy tags the sink accepts (exact string match against agent secrecy tags — not glob patterns)
  - `"*"` - **Wildcard**: Accept writes from agents with any secrecy (must be the sole entry). Use for `repos="all"` or `repos="public"`.
  - `"private:owner/repo"` - Matches agent secrecy tag from `repos=["owner/repo"]` (exact repo)
  - `"private:owner/prefix*"` - Matches agent secrecy tag from `repos=["owner/prefix*"]` (prefix wildcard — the `*` is a literal character in the tag)
  - `"private:owner"` - Matches agent secrecy tag from `repos=["owner/*"]` (owner wildcard — bare owner, no `/*` suffix)
  - `"public:owner/repo*"` - Matches agent secrecy tag for public repos matching a prefix
  - `"internal:owner/repo*"` - Matches agent secrecy tag for internal repos matching a prefix

- **`sink-visibility`** *(optional, strongly recommended)*: Declares the visibility of the safe-outputs target repository.
  - `"public"` — Target is a public repository. **Overrides accept patterns**: resource secrecy is set to empty, blocking any tainted agent.
  - `"private"` — Target is a private repository. Standard accept-pattern matching applies.
  - `"internal"` — Target is an org-internal repository. Same behavior as `"private"`.
  - When omitted, falls back to accept-pattern matching only (backward compatible but less secure for public targets).

- **How it works**: The write-sink classifies all operations as writes. For DIFC write checks:
  - If `sink-visibility` is `"public"`: resource secrecy = `[]` → blocks all tainted agents
  - Otherwise: resource secrecy is set to the `accept` patterns → agent secrecy ⊆ resource secrecy passes
  - Resource integrity is left empty → no integrity requirements for writes

- **When to use**: Required for **all** output servers (`safeoutputs`, etc.) when DIFC guards are enabled on any server in the configuration

### Mapping allow-only repos to write-sink accept

The write-sink `accept` entries must match the secrecy tags the GitHub guard assigns
to the agent via `label_agent`. The mapping depends on the `repos` configuration:

| `allow-only.repos` | Agent secrecy tags | `write-sink.accept` |
|---|---|---|
| `"all"` | `[]` (none) | `["*"]` (wildcard) |
| `"public"` | `[]` (none) | `["*"]` (wildcard) |
| `["owner/repo"]` | `["private:owner/repo"]` | `["private:owner/repo"]` |
| `["owner/*"]` | `["private:owner"]` | `["private:owner"]` |
| `["owner/prefix*"]` | `["private:owner/prefix*"]` | `["private:owner/prefix*"]` |
| `["O/R1", "O/R2"]` | `["private:O/R1", "private:O/R2"]` | `["private:O/R1", "private:O/R2"]` |
| `["O1/*", "O2/R"]` | `["private:O1", "private:O2/R"]` | `["private:O1", "private:O2/R"]` |

**Key rules**:
- `repos="all"` or `repos="public"` → no secrecy tags → use `accept: ["*"]` (wildcard)
- Write-sink is **required for ALL output servers** when DIFC guards are enabled (prevents noop guard integrity violations)
- `accept: ["*"]` is a special wildcard that accepts writes from agents with any secrecy; it must be the sole entry
- `repos=["owner/*"]` (owner wildcard) → bare owner tag `"private:owner"` (no `/*` suffix)
- `repos=["owner/prefix*"]` (prefix wildcard) → `"private:owner/prefix*"` (suffix preserved)
- `repos=["owner/repo"]` (exact) → `"private:owner/repo"`
- Multi-entry repos produce one tag per entry; `accept` must include all of them
- `accept` can be a superset of the agent's secrecy (extra entries are harmless)
- `min-integrity` does not affect these rules (it only changes integrity labels)

**Sink visibility (CRITICAL for gh-aw compiler)**:
- The gh-aw compiler **MUST** check the safe-outputs target repository visibility and set `sink-visibility` accordingly
- Public target repo → `sink-visibility: "public"` — blocks tainted agents regardless of `accept`
- Private target repo → `sink-visibility: "private"` — standard accept matching
- Internal target repo → `sink-visibility: "internal"` — same as private
- Without `sink-visibility: "public"`, an agent tricked into reading private data (via prompt injection) can exfiltrate it to a public repo comment (GitLost vulnerability)

**Runtime Verification (defense-in-depth)**:
- At startup, the gateway performs a runtime check against `GET /repos/{owner}/{repo}` using the `GITHUB_REPOSITORY` environment variable
- If the API reports the repo is **public** but the configured `sink-visibility` is not `"public"`, the gateway **overrides** the configured value to `"public"` and emits a warning:
  ```
  SINK VISIBILITY OVERRIDE: configured="private" but runtime check shows repo owner/repo is "public" — overriding to "public" to prevent potential data exfiltration
  ```
- This catches cases where a repo was made public **after** the workflow was compiled
- If the API check fails (network error, 404, 403), the gateway falls back to the configured value and logs a warning
- The gateway never relaxes the setting: if configured as `"public"` but the repo is actually private, it keeps `"public"` (more restrictive)


## Custom Schemas (`customSchemas`)

The `customSchemas` top-level field allows you to define custom server types beyond the built-in `"stdio"` and `"http"` types. Each custom type maps to an HTTPS schema URL that describes its configuration format.

```json
{
  "customSchemas": {
    "myCustomType": "https://example.com/schemas/my-custom-type.json"
  },
  "mcpServers": {
    "myServer": {
      "type": "myCustomType"
    }
  }
}
```

**Validation Rules for `customSchemas`:**
- Custom type names must not conflict with reserved types (`stdio`, `http`)
- Schema URLs must use `https://` (HTTP URLs are not permitted)
- If a server's `type` references a custom type not listed in `customSchemas`, validation fails with a helpful error message

## Validation Rules

- **JSON stdin format**:
  - **Stdio servers** must specify `container` (required)
  - **HTTP servers** must specify `url` (required)
  - **The `command` field is not supported** - stdio servers must use `container`
  - Variable expansion with `${VAR_NAME}` is applied globally (all fields are expanded before parsing) and fails fast on undefined variables
- **TOML format**:
  - Uses `command` and `args` fields directly (e.g., `command = "docker"`)
  - Variable expansion with `${VAR_NAME}` is only supported in `[gateway.opentelemetry]` fields (the legacy `[gateway.tracing]` section does **not** support variable expansion)
  - Server `env` values, `url`, `args`, `gateway.agent_id` / `gateway.agent_ids`, and other non-tracing fields are not expanded
  - For host environment passthrough to container `env`, use an empty string `""` value
- **Common rules** (both formats):
  - Empty/"local" type automatically normalized to "stdio"
  - All validation errors include JSONPath and helpful suggestions
  - **Mount specifications** must follow `"source:dest:mode"` format
    - `source` must be an absolute path (e.g., `/host/data`)
    - `dest` must be an absolute path (e.g., `/app/data`)
    - `mode` must be either `"ro"` or `"rw"`
    - Both source and destination paths are required (cannot be empty)

## Gateway Configuration Fields

| Field | Description | Default |
|-------|-------------|---------|
| `port` | Validated and stored for metadata purposes only. The actual listen address is always set by the `--listen` CLI flag (default `127.0.0.1:3000`). **Note:** When using JSON stdin format, `gateway.port` is required by schema validation even though TOML configs have an internal default of `3000`. | `3000` (informational only; required in JSON stdin) |
| `agentId` | Agent/session identifier used for routing and optional auth matching | (disabled) |
| `agentIds` (JSON stdin) / `agent_ids` (TOML) | Agent/session identifiers for concurrent session isolation. Configure exactly one of this field or `agentId` / `agent_id`; it must contain at least one non-blank string. Each configured identifier authenticates independently against the gateway (e.g. primary/enclave), enabling concurrent sessions that don't share a single credential. Duplicate identifiers are rejected. | (disabled) |
| `agentPolicies` (JSON stdin) / `agent_policies` (TOML) | Optional per-agent access policies keyed by agent ID. Restricts which MCP servers and tools each authenticated agent may use, and may carry a per-agent `allow-only` guard policy. **Fail-closed**: keys must match a configured `agentId`/`agentIds`; when multiple agent IDs are configured, every one must have a policy. See [Per-Agent Access Policies](#per-agent-access-policies). Omit only for a singular agent to retain backward-compatible full access. | (disabled) |
| `api_key` (TOML only) | **Deprecated** alias for `agent_id`. Accepted only in TOML configs; the JSON stdin schema rejects `apiKey` as an unknown property, so use `agentId` (or `agentIds`) there. | (disabled) |
| `domain` | Gateway domain (`"localhost"`, `"host.docker.internal"`, or `"${VAR}"`) | (unset) |
| `startupTimeout` | Seconds to wait for backend startup | `30` |
| `toolTimeout` | Maximum seconds for a single tool call, enforced as a context deadline on all backend requests (stdio and HTTP) | `60` |
| `payloadDir` | Directory for large payload files. Must be an absolute path. | `/tmp/jq-payloads` |
| `payloadPathPrefix` (JSON stdin) / `payload_path_prefix` (TOML) | Optional path prefix used when returning `payloadPath` values to clients (for example when the host payload directory is mounted at a different in-container path) | (empty - use actual filesystem path) |
| `payloadSizeThreshold` (JSON) / `payload_size_threshold` (TOML) | Size threshold in bytes; responses larger than this are stored to disk and returned as a `payloadPath` reference | `524288` (512 KB) |
| `trustedBots` (JSON) / `trusted_bots` (TOML) | Optional list of additional bot usernames to trust with "approved" integrity level. Additive to the built-in trusted bot list. When specified, must be a non-empty array with non-empty string entries (spec §4.1.3.4); omit the field entirely if not needed. Example: `["my-bot[bot]", "org-automation"]` | (disabled) |
| `forcePublicRepos` (JSON) / `force_public_repos` (TOML) | When `true` (or omitted), the gateway checks `GITHUB_REPOSITORY` and the GitHub API at startup; if the workflow repository is public, it overrides the allow-only guard policy to `repos="public"` for all servers, preventing agents from reading private repository data. Set to `false` to opt out (equivalent to `private-to-public-flows: allow` in workflow front-matter). Has no effect if `GITHUB_REPOSITORY` is unset or the token is unavailable. Overrides env var `MCP_GATEWAY_FORCE_PUBLIC_REPOS`. | `true` (enabled) |
| `sinkVisibilityExemptServers` (JSON) / `sink_visibility_exempt_servers` (TOML) | Server IDs exempt from default `sink-visibility="public"` enforcement. By default, only non-safe-outputs `write-sink` servers with omitted `sink-visibility` are defaulted to `"public"` (security-by-default). Listed servers keep their configured (or omitted) value as-is. Use `["*"]` to exempt all servers. | (none) |
| `keepaliveInterval` (JSON) / `keepalive_interval` (TOML) | Interval (seconds) between keepalive pings sent to HTTP backends. Prevents remote servers from expiring idle sessions. Set to `-1` to disable keepalive pings entirely. | `1500` (25 min) |

### Per-Agent Access Policies

When multiple agents share a single gateway (via `agentIds` / `agent_ids`), you can
scope each authenticated agent to a subset of servers and tools using per-agent
policies. This model is **fail-closed** and **secure-by-default**:

- **Identity is authenticated-only.** The agent identity used for policy, session,
  and DIFC state is derived solely from the `Authorization` header value that the
  auth middleware validated against a configured `agentId`/`agentIds`. A client
  cannot spoof another agent's identity via the `X-Agent-ID` header; malformed or
  blank credentials are rejected.
- **Deterministic validation.** Policy keys must reference a configured agent ID
  (unknown keys are rejected), duplicate agent IDs are rejected, and when more than
  one agent ID is configured **every** agent ID must have a policy or startup fails.
- **Least privilege.** An agent may only reach servers listed in its `servers`
  array. When a server appears under `tools`, only the listed tool names (or `"*"`)
  are callable; a server omitted from `tools` grants all of that server's tools.
- **Two enforcement points.** Server access is enforced at session establishment
  (routed mode) and tool visibility is filtered per agent in both unified and routed
  modes; tool calls are re-checked at the gateway's call choke point (defense in
  depth). Denied calls return an error result.
- **Shared-gateway safety.** When multiple agent IDs are configured, a single
  principal's request to `/close` does **not** terminate the shared gateway; it is
  acknowledged with `status: "ignored"` so one agent cannot disrupt another. With a
  single agent, `/close` behaves as before.
- **Redacted attribution.** Agent identifiers are never written verbatim to logs,
  traces, or error messages; a stable, non-reversible hash token (e.g.
  `agent:1a2b3c4d5e6f`) is used so activity remains attributable without exposure.

Each policy may also carry an optional `allow-only` block with the same shape as a
[guard `allow-only` policy](#allow-only-github-mcp-server). It is applied to that
agent's DIFC guard session and takes precedence over server/global guard policies
for that agent; enforcement requires an active (non-noop) guard.

A policy may also set `enclave = true` (TOML) / `"enclave": true` (JSON stdin) to
mark the identity as **enclave-scoped**. An enclave agent is authorized to disclose
only the bounded result its broker validated, but gateway logs are commonly uploaded
as workflow artifacts by a job running outside the enclave. For such sessions the
gateway therefore records **metadata only** — timestamp, direction, server, method,
tool name, byte count, payload digest, outcome, sanitized error category, and DIFC
labels — and never persists MCP request arguments or response content in
`rpc-messages.jsonl`, `mcp-gateway.log`, the per-server logs, `gateway.md`, or
telemetry attributes. DIFC filter/denial entries for these sessions have their
item-identifying fields (description, URL, author, number, SHA) replaced by stable
tokens. Every such token (including the payload digest) is an HMAC keyed with a
secret generated per gateway process and never written to an artifact, so equal
values stay correlatable within one run while a reader of the exported logs cannot
recover a value by hashing candidate guesses. Delegated executor sessions are always
treated as enclave-scoped. Raw
payload logging can be restored for local debugging only with the privileged
[`MCP_GATEWAY_UNSAFE_RAW_ENCLAVE_PAYLOAD_LOGS`](ENVIRONMENT_VARIABLES.md) opt-in,
which must never be enabled in a workflow that exports its logs.

Omitting `agent_policies` entirely leaves a singular agent with full access
(backward compatible). With multiple `agent_ids`, every identity must have a
policy; startup otherwise fails closed.

**TOML example:**

```toml
[gateway]
agent_ids = ["primary-agent", "enclave-agent"]

# primary-agent: full github access, plus fetch (all tools)
[gateway.agent_policies.primary-agent]
servers = ["github", "fetch"]

[gateway.agent_policies.primary-agent.tools]
fetch = ["*"]

# enclave-agent: read-only slice of github, with a per-agent allow-only policy.
# enclave = true keeps its MCP payloads out of every exported log and summary.
[gateway.agent_policies.enclave-agent]
servers = ["github"]
enclave = true

[gateway.agent_policies.enclave-agent.tools]
github = ["search_code", "get_file_contents"]

[gateway.agent_policies.enclave-agent.allow-only]
repos = "public"
min-integrity = "none"
```

**JSON stdin example:**

```json
{
  "gateway": {
    "port": 3000,
    "domain": "localhost",
    "agentIds": ["primary-agent", "enclave-agent"],
    "agentPolicies": {
      "primary-agent": {
        "servers": ["github", "fetch"],
        "tools": { "fetch": ["*"] }
      },
      "enclave-agent": {
        "servers": ["github"],
        "tools": { "github": ["search_code", "get_file_contents"] },
        "allow-only": { "repos": "public", "min-integrity": "none" },
        "enclave": true
      }
    }
  }
}
```


### OpenTelemetry / Tracing

The gateway supports OpenTelemetry tracing via a nested configuration block. For JSON stdin, use `gateway.opentelemetry` only. For TOML, use `[gateway.opentelemetry]` (preferred, per spec §4.1.3.6) or the legacy TOML-only `[gateway.tracing]` key. When both TOML sections are present, `opentelemetry` takes precedence.

| Field | Description | Default |
|-------|-------------|---------|
| `endpoint` | OTLP/HTTP collector URL. With the `opentelemetry` key, this field is required, must be non-empty, and MUST use `https://` (spec §4.1.3.6). With legacy `tracing`, an empty value disables tracing (noop tracer, zero overhead), and `http://` endpoints may be used. | (disabled) |
| `signal_path` (TOML only) | Overrides the OTLP trace path appended to the collector endpoint URL. JSON stdin does not support `signalPath`. | `/v1/traces` |
| `headers` (TOML only) | Comma-separated `key=value` HTTP headers for export requests. Supports `${VAR}` expansion. Example: `"Authorization=Bearer ${OTEL_TOKEN}"` | (none) |
| `traceId` (JSON) / `trace_id` (TOML) | Parent trace ID (32-char lowercase hex, W3C format) to link gateway spans into a pre-existing trace. Supports `${VAR}` expansion. | (none) |
| `spanId` (JSON) / `span_id` (TOML) | Parent span ID (16-char lowercase hex, W3C format). Ignored without `traceId`. Supports `${VAR}` expansion. | (none) |
| `serviceName` (JSON) / `service_name` (TOML) | The `service.name` resource attribute reported in traces. | `mcp-gateway` |
| `sample_rate` (TOML only) | Fraction of new root traces sampled and exported (0.0–1.0). Child spans inherit their local or remote parent's sampling decision, including incoming `traceparent` flags, even at rate `0.0` or `1.0`. Also available via CLI `--otlp-sample-rate`. Gateway extension, not in spec §4.1.3.6. | `1.0` |
| `exporter_timeout` (TOML only) | OTLP HTTP exporter per-request timeout in seconds. Valid values: positive integers. Unset, `0`, or negative values fall back to the default timeout. Gateway extension, not in spec §4.1.3.6. | `10` |

**TOML example:**

```toml
[gateway.opentelemetry]
endpoint = "https://otel-collector.example.com"
service_name = "mcp-gateway"
trace_id = "4bf92f3577b34da6a3ce929d0e0e4736"
span_id = "00f067aa0ba902b7"
headers = "Authorization=Bearer ${OTEL_TOKEN}"
exporter_timeout = 10
```

**JSON stdin example:**

```json
{
  "gateway": {
    "opentelemetry": {
      "endpoint": "https://otel-collector.example.com",
      "serviceName": "mcp-gateway",
      "traceId": "4bf92f3577b34da6a3ce929d0e0e4736",
      "spanId": "00f067aa0ba902b7"
    }
  }
}
```

> **Note:** The `headers` and `exporter_timeout` fields are **not supported** in JSON stdin `gateway.opentelemetry` (per spec §4.1.3.6). To pass OTLP export headers when using JSON stdin config, use the `OTEL_EXPORTER_OTLP_HEADERS` environment variable.

**TOML-only / CLI-only options** (not available in JSON stdin):

| Option | TOML | CLI Flag | Env Var | Default |
|--------|------|----------|---------|---------|
| Sequential launch | `sequential_launch` | `--sequential-launch` | — | `false` |
| Guards mode | `guards_mode` | `--guards-mode` | `MCP_GATEWAY_GUARDS_MODE` | `strict` |

**Environment Variable Features**:
- **Passthrough**: Set value to empty string (`""`) to pass through from host
- **Expansion**: Use `${VAR_NAME}` syntax for dynamic substitution (fails if undefined)
