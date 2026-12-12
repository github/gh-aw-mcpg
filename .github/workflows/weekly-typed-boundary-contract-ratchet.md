---
name: Weekly Typed-Boundary and Contract Ratchet
description: Finds bounded dynamic representations in Go and Rust core logic and replaces one with a typed boundary
on:
  schedule: weekly on thursday
  workflow_dispatch:
  permissions:
    pull-requests: read
    contents: read
  steps:
    - name: Guard architecture-drift draft PR portfolio
      id: portfolio_draft_guard
      env:
        GH_TOKEN: ${{ secrets.GITHUB_TOKEN }}
        REPOSITORY: ${{ github.repository }}
      run: |
        set -euo pipefail
        mkdir -p /tmp/gh-aw/agent
        gh pr list --repo "$REPOSITORY" --state open --draft --json number,title,body --limit 1000 \
          > /tmp/gh-aw/agent/arch-drift-draft-prs.json
        jq -e 'type == "array" and length < 1000' /tmp/gh-aw/agent/arch-drift-draft-prs.json >/dev/null
        if jq -e '
          any(.[];
            (.body // "") as $body |
            any(["weekly-small-utility-consolidator",
                 "weekly-package-boundary-extractor",
                 "weekly-table-driven-registry-refactorer",
                 "weekly-typed-boundary-contract-ratchet"][];
              . as $id | $body | contains("<!-- gh-aw-workflow-id: " + $id + " -->")
            )
          )
        ' /tmp/gh-aw/agent/arch-drift-draft-prs.json >/dev/null; then
          echo "An architecture-drift portfolio draft PR is already open."
          exit 1
        fi

if: needs.pre_activation.outputs.portfolio_draft_guard_result == 'success'
concurrency:
  group: architecture-drift-portfolio-${{ github.repository }}
  cancel-in-progress: false
  queue: max
permissions:
  contents: read
  issues: read
  pull-requests: read
  copilot-requests: write
imports:
  - uses: shared/arch-drift-common.md
    with:
      family: typed
      title_prefix: "[typed-boundary] "
      allowed_files:
        - "*.go"
        - "*_test.go"
        - "internal/**/*.go"
        - "guards/github-guard/rust-guard/src/**/*.rs"
timeout-minutes: 45
strict: true
---

# Weekly Typed-Boundary and Contract Ratchet

## Task

Go and Rust already have static typing; do not add lint bots or arbitrary repository-wide budgets. Use the deterministic `typed` report to find core logic that keeps dynamic representations (`map[string]any`, empty `interface{}`, or `serde_json::Value`) after parsing, especially typed-plus-untyped fallback paths and repeated runtime casts. Inspect at most the first three candidates.

Replace at most one bounded, well-understood case with a typed boundary or explicit validated representation. Preserve wire compatibility and unknown-field, missing-versus-null, defaulting, and error semantics. Keep intentional extensibility and protocol pass-through dynamic. Never impose blanket bans or rewrite open-ended payload handling just to remove dynamic types. Add a focused behavioral or architectural regression check where it protects the contract.
