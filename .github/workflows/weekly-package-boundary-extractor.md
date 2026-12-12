---
name: Weekly Package Boundary Extractor
description: Finds cohesive Go and Rust module clusters and safely extracts or coalesces one boundary
on:
  schedule: weekly on tuesday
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
      family: boundary
      title_prefix: "[package-boundary] "
      allowed_files:
        - "*.go"
        - "*_test.go"
        - "internal/**/*.go"
        - "guards/github-guard/rust-guard/src/**/*.rs"
timeout-minutes: 45
safe-outputs:
  github-token: ${{ secrets.GITHUB_TOKEN }}
  create-pull-request:
    title-prefix: "[package-boundary] "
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

# Weekly Package Boundary Extractor / Micro-File Coalescer

## Task

Use the deterministic `boundary` report's import/module graph to find cohesive clusters inside flat Go packages and Rust modules, plus tightly coupled groups of tiny sibling files. Review no more than the first three candidates. The report measures internal versus cross-boundary dependencies and the public API surface; verify every edge before acting.

Extract one subsystem behind a narrow interface or coalesce one unnecessarily fragmented cluster, at most one operation. File size alone is never sufficient. Avoid import cycles, visibility expansion, and new god modules. Account for Go build constraints and `internal/` rules; Rust `cfg`/features, module visibility, macros, and generated code. Preserve conditional compilation and public re-exports. If the measured graph is incomplete or a boundary is not demonstrably cohesive, do not infer safety from the score.
