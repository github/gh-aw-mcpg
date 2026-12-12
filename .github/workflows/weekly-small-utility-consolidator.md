---
name: Weekly Small-Utility Consolidator
description: Ranks small Go and Rust helper clusters and consolidates only verified shared behavior
on:
  schedule: weekly on monday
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
        gh pr list --repo "$REPOSITORY" --state open --draft --json number,body,author,headRefName,headRepository,headRepositoryOwner,isCrossRepository --limit 1000 \
          > /tmp/gh-aw/agent/arch-drift-draft-prs.json
        jq -e 'type == "array" and length < 1000 and all(.[];
          (.author.login | type == "string") and (.headRefName | type == "string")
          and (.headRepository.name | type == "string") and (.headRepositoryOwner.login | type == "string")
          and (.isCrossRepository | type == "boolean"))' /tmp/gh-aw/agent/arch-drift-draft-prs.json >/dev/null
        if jq -e --arg repo "$REPOSITORY" '
          any(.[];
            select(.author.login == "github-actions[bot]" and .isCrossRepository == false
              and ((.headRepositoryOwner.login + "/" + .headRepository.name) | ascii_downcase) == ($repo | ascii_downcase)
              and (.headRefName | startswith("arch-drift/"))) |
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
      family: utility
      title_prefix: "[small-utility] "
      allowed_files:
        - "*.go"
        - "*_test.go"
        - "internal/**/*.go"
        - "guards/github-guard/rust-guard/src/**/*.rs"
timeout-minutes: 45
safe-outputs:
  github-token: ${{ secrets.GITHUB_TOKEN }}
  create-pull-request:
    title-prefix: "[small-utility] "
    labels: [refactoring, code-quality, automated-analysis]
    draft: true
    branch-prefix: "arch-drift/"
    max: 1
    max-patch-files: 12
    allowed-files: ["*.go", "*_test.go", "internal/**/*.go", "guards/github-guard/rust-guard/src/**/*.rs"]
    base-branch: ${{ github.event.repository.default_branch }}
  concurrency-group: arch-drift-publish-${{ github.repository }}
strict: true
---

# Weekly Small-Utility Consolidator

## Task

Use the deterministic `utility` report to find short, independently reinvented helpers, including helpers too small for copy-paste detectors. Compare normalized function names, ordered parameter/result signatures, and structural AST/token similarity. For the first three candidates only, inspect implementations, callers, and tests; distinguish intentional differences from semantic drift.

Consolidate at most one cluster, and only when its behavior is genuinely shared. Reuse an existing helper where suitable. Preserve error behavior, ownership, concurrency, and security semantics. Do not deduplicate merely similar syntax, names, or signatures. If every candidate is intentional, already unified, or not worth changing, call `noop`.
