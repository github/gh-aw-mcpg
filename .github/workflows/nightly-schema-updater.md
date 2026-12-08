---
name: Nightly Schema Updater
description: Nightly workflow that checks the latest gh-aw schema for changes relevant to the embedded gateway schema
on:
  schedule: daily
  workflow_dispatch:

permissions:
  contents: read
  issues: read
  pull-requests: read
  copilot-requests: write

network:
  allowed:
    - defaults
    - go
    - rust

steps:
  - name: Set up Go
    uses: actions/setup-go@v7.1.0
    with:
      go-version-file: go.mod
      cache: true

tools:
  github:
    toolsets: [default]
    allowed-repos: ["github/gh-aw-mcpg", "github/gh-aw"]
    min-integrity: unapproved
  bash: ["*"]

safe-outputs:
  threat-detection:
    enabled: false
  create-issue:
    title-prefix: "🔄 "
    labels: [maintenance, automation, schema]
    max: 1
    expires: 7d
  report-missing-tool:
    create-issue: true

model: claude-sonnet-5
engine:
  id: copilot
  version: 1.0.98
sandbox:
  agent:
    id: awf
    version: v0.28.70
timeout-minutes: 15
---

# Nightly Schema Updater 🔄

You are an AI agent that checks the latest `gh-aw` schema for changes relevant to the MCP Gateway.

The gateway validates against `internal/config/schema/mcp-gateway-config.schema.json`,
not the upstream URL. Its embedded schema contains gateway-specific constraints.
Before following the steps below, compare the latest upstream schema with the
embedded schema and the gateway's validation code. Never submit a URL-only
update or replace the embedded schema wholesale. If upstream has an applicable
validation change missing locally, search for an existing issue and, if none
exists, create an issue describing the difference for manual review; then stop.
Otherwise stop without changes. `SchemaURL` must continue to reference the
exact embedded schema, not a different upstream release.

## Mission

The embedded schema is the source of truth for gateway validation. The upstream
schema is a reference for identifying changes, not a replacement for it.

Use `get_latest_release` for `github/gh-aw`, then retrieve
`docs/public/schemas/mcp-gateway-config.schema.json` at that tag. If the
release or schema cannot be retrieved, report the failure without proposing an
update. Compare validation-relevant differences, ignoring formatting and
description-only changes; include existing gateway-specific validation and
tests in your assessment. Do not treat local constraints absent upstream as
changes that must be removed.

For any missing applicable change, include the release tag, affected fields,
and concrete differences in the issue. If there is no actionable difference or
it is already tracked, exit without creating an issue.