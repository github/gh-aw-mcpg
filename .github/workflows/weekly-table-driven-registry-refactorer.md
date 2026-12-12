---
name: Weekly Table-Driven Registry Refactorer
description: Finds repetitive Go and Rust dispatch and registration fan-out for one safe declarative refactor
on:
  schedule: weekly on wednesday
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
      family: registry
      title_prefix: "[table-registry] "
      allowed_files:
        - "*.go"
        - "*_test.go"
        - "internal/**/*.go"
        - "guards/github-guard/rust-guard/src/**/*.rs"
timeout-minutes: 45
strict: true
---

# Weekly Table-Driven / Registry Refactorer

## Task

Use the deterministic `registry` report to find repetition in handler registration, dispatch, configuration parsing, capability wiring, and policy selection. Examine no more than the first three candidates and confirm their branches have the same behavior and compatible inputs before changing code.

Convert at most one genuinely repetitive fan-out point into a small declarative table, registry, or appropriate enum-based dispatch. Preserve ordering, first-match/short-circuit behavior, async and concurrency behavior, error propagation, and fail-closed defaults. Keep materially distinct branches explicit; do not introduce a generic plugin framework. Call `noop` when repetition is not real, is already table-driven, or a table would obscure meaningful differences.
