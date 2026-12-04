# jqschema Middleware

This middleware package implements the jqschema functionality from the gh-aw shared agentic workflow as a tool call middleware for the MCP Gateway.

## Features

- **Automatic JSON Schema Inference**: Uses the jq schema transformation logic to automatically infer the structure and types of JSON responses
- **Payload Storage**: Stores complete response payloads in `/tmp/gh-awmg/tools-calls/{randomID}/payload.json`
- **Response Rewriting**: Returns a transformed response containing:
  - First `PayloadPreviewSize` (500) characters of the payload (for quick preview)
  - Inferred JSON schema showing structure and types
  - Query ID for tracking
  - File path to complete payload
  - Metadata (original size, truncation status)

## How It Works

The middleware wraps tool handlers and intercepts their responses:

1. **Random ID Generation**: Each tool call gets a unique random ID (32 hex characters)
2. **Original Handler Execution**: The original tool handler is called normally
3. **Payload Storage**: The complete response is saved to disk
4. **Schema Inference**: The jq schema transformation is applied to extract types and structure
5. **Response Rewriting**: A new response is returned with preview + schema

## Usage

The middleware is automatically applied to all backend MCP server tools (except `sys___*` tools).

### Example Response

**Original response:**
```json
{
  "total_count": 1000,
  "items": [
    {
      "login": "user1",
      "id": 123,
      "verified": true
    },
    {
      "login": "user2",
      "id": 456,
      "verified": false
    }
  ]
}
```

**Transformed response:**
```json
{
  "agentInstructions": "The payload was too large for an MCP response. The complete original response data is saved as a JSON file at payloadPath. The file contains valid JSON that can be parsed directly. The payloadSchema shows the structure and types of fields in the full response, but not the actual values. To access the full data with all values, read and parse the JSON file at payloadPath.",
  "payloadPath": "/tmp/gh-awmg/tools-calls/a1b2c3d4e5f6.../payload.json",
  "payloadPreview": "{\"total_count\":1000,\"items\":[{\"login\":\"user1\",\"id\":123,\"verified\":true}...",
  "payloadSchema": {
    "total_count": "number",
    "items": [
      {
        "login": "string",
        "id": "number",
        "verified": "boolean"
      }
    ]
  },
  "originalSize": 234
}
```

**Understanding the response:**
- `payloadPath`: Points to a JSON file containing the **complete original response data**
- `payloadSchema`: Shows the **structure and types** (e.g., "string", "number", "boolean") but NOT the actual values
- `payloadPreview`: First `PayloadPreviewSize` (500) characters of the JSON for quick reference
- `originalSize`: Size of the full response in bytes

**Reading the payload.json file:**
The file at `payloadPath` contains the original response data in valid JSON format. You can read it using standard tools:
```bash
# Using cat and jq
cat /tmp/gh-awmg/tools-calls/a1b2c3d4e5f6.../payload.json | jq .

# Using Node.js
const data = JSON.parse(fs.readFileSync(payloadPath, 'utf8'));

# Using Python
import json
with open(payload_path) as f:
    data = json.load(f)
```

## Implementation Details

### Schema Walk: Native Go Implementation

The middleware implements `walk_schema` as a native Go function (`inferSchema`) registered
via `gojq.WithFunction`. This means all recursive traversal runs directly in Go instead of
going through the jq interpreter, giving better performance on deeply-nested payloads.

The transformation replaces every leaf value with its jq type name:

| Go type                | Schema value |
|------------------------|--------------|
| `nil`                  | `"null"`     |
| `bool`                 | `"boolean"`  |
| `float64`, `int`, `json.Number` | `"number"` |
| `string`               | `"string"`   |
| `map[string]interface{}` | recursed object |
| `[]interface{}`        | recursed array (first element only, or `[]`) |

The jq filter invokes the native function with a single call:

```jq
walk_schema
```

This replaces the previous pure-jq recursive `def walk_schema: ...` definition. Behaviour
is identical but the hot recursive path is now compiled Go rather than jq bytecode.

### Go Implementation

The middleware is implemented using [gojq](https://github.com/itchyny/gojq), a pure Go
implementation of jq, eliminating the need to spawn external processes. The
`walk_schema` function is bound to the native `inferSchema` Go function via
`gojq.WithFunction` at compile time.

For defense in depth, jq compilation uses secure options that disable `$ENV`
(`gojq.WithEnvironLoader(func() []string { return nil })`), so untrusted filters
cannot read process environment variables. Tool response filters use static configured
jq expressions compiled through `CompileToolResponseFilter`. Per-call variables such as `$serverID` and
`$sessionID` are not provided. Do not interpolate untrusted values into jq source;
process response data through jq's input (`.`) instead.

Tool response filters **fail open**: evaluation errors, no output (including `halt`),
or multiple outputs log a warning and leave the original, unfiltered response in
the normal payload-processing pipeline. Startup validation only checks compilation.
Filters are response shaping, not an access-control or security-redaction boundary.

## Configuration

The middleware can be controlled via the `ShouldApplyMiddleware` function:

```go
func ShouldApplyMiddleware(toolName string) bool {
    // Currently excludes sys tools
    return !strings.HasPrefix(toolName, "sys___")
}
```

### Future Enhancements

**Selective Middleware Mounting**: A configuration system could be added to:
- Enable/disable middleware per backend server
- Configure which tools get middleware applied
- Set custom truncation limits (currently `PayloadPreviewSize = 500`)
- Configure storage locations
- Add multiple middleware types with ordering

Example future config structure:
```toml
[middleware.jqschema]
enabled = true
preview_size = 500
storage_path = "/tmp/gh-awmg/tools-calls"
exclude_tools = ["sys___*"]
include_backends = ["github", "tavily"]
```

## Testing

The middleware includes comprehensive tests:

- **Unit tests**: Test individual functions (random ID generation, schema transformation, payload storage)
- **Integration tests**: Test complete middleware flow with mock handlers
- **Edge cases**: Test error handling, large payloads, truncation behavior

Run tests:
```bash
make test-unit
# or
go test ./internal/middleware/...
```

## Directory Structure

Payloads are stored in:
```
/tmp/gh-awmg/tools-calls/
  ├── {randomID1}/
  │   └── payload.json
  ├── {randomID2}/
  │   └── payload.json
  └── ...
```

## Benefits

1. **Reduced Token Usage**: Preview + schema is much smaller than full responses
2. **Better Understanding**: Schema shows structure without verbose data
3. **Audit Trail**: Complete payloads are saved for later inspection
4. **Debugging**: Query IDs enable tracking and correlation
5. **Performance**: Pure Go implementation (no external process spawning)

## References

- Original jqschema utility: [gh-aw/.github/workflows/shared/jqschema.md](https://github.com/github/gh-aw/blob/main/.github/workflows/shared/jqschema.md)
- gojq library: [github.com/itchyny/gojq](https://github.com/itchyny/gojq)
