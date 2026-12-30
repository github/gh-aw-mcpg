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
      family: registry
      title_prefix: "[table-registry] "
      allowed_files:
        - "*.go"
        - "*_test.go"
        - "internal/**/*.go"
        - "guards/github-guard/rust-guard/src/**/*.rs"
timeout-minutes: 45
safe-outputs:
  github-token: ${{ secrets.GITHUB_TOKEN }}
  create-pull-request:
    title-prefix: "[table-registry] "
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

# Weekly Table-Driven / Registry Refactorer

## Task

Use the deterministic `registry` report to find repetition in handler registration, dispatch, configuration parsing, capability wiring, and policy selection. Examine no more than the first three candidates and confirm their branches have the same behavior and compatible inputs before changing code.

Convert at most one genuinely repetitive fan-out point into a small declarative table, registry, or appropriate enum-based dispatch. Preserve ordering, first-match/short-circuit behavior, async and concurrency behavior, error propagation, and fail-closed defaults. Keep materially distinct branches explicit; do not introduce a generic plugin framework. Call `noop` when repetition is not real, is already table-driven, or a table would obscure meaningful differences.

## Overlap and verification

First rule out unsuitable candidates locally. If none merit a change, explain why in `noop`; no live check is needed for that decision. Otherwise, before editing, perform the shared overlap checks using the read-only procedure below instead of the shared `gh search` examples. Avoid rendering incomplete records with `gh search` or `gh issue/pr view`. Use the configured proxy and read-only REST requests. Run this for each search term and scope: candidate key then topic with `scope=is:open`, then topic with `scope="is:closed closed:>=$(date -u -d '180 days ago' +%F)"`. Use literal terms without search qualifiers.

```bash
set -o pipefail
gh api --method GET search/issues --paginate --slurp -F per_page=100 \
  -f q="repo:$GITHUB_REPOSITORY $scope \"$term\"" |
  jq -e '
    (map(.items | length) | add) as $count |
    if length > 0 and all(.[]; .incomplete_results == false and (.items | type == "array"))
    and (all(.[]; .total_count == $count) or all(.[]; .total_count == (.items | length)))
    then [.[].items[]] else error("incomplete overlap search") end |
    if (unique_by(.number) | length) == $count
    and all(.[];
      (.number | type == "number" and . > 0 and . == floor)
      and (.title | type == "string" and test("\\S")))
    then {coverage: "unverified", items: map({number,title,pull_request})}
    else error("invalid overlap records") end'
```

The validator checks only the returned records, not coverage. The proxy can replace `total_count` with a page-local count, set `incomplete_results` to false even when upstream was incomplete, and filter out every match. Therefore **every** successful search remains `coverage: "unverified"`, including empty and apparently complete results. Do not infer upstream completeness or absence of filtering from these fields, pagination, a successful command, or the absence of a filtering warning. Returned matches can identify overlap, but cannot establish no overlap.

To establish no overlap, require independent, trustworthy evidence for the exact requests and all pages that upstream search was complete and no relevant records were filtered or altered; otherwise recover with paginated `gh api --method GET "repos/$GITHUB_REPOSITORY/issues"` (includes PRs), using `-f state=open` or `-f state=closed -f since="$(date -u -d '180 days ago' +%FT00:00:00Z)"` and checking `closed_at`. Validate positive numbers and nonblank titles before inspecting matches locally. Include bodies and comments in the comparison. Read comments and PR reviews via paginated GETs under the same repository (`issues/$number/comments`, `pulls/$number/reviews`, `pulls/$number/comments`). Recovery also requires independent evidence that the issue listings and every required detail, comment, and review read covered all pages without filtering or alteration of relevant records. Proxy response contents alone are not that evidence. Do not bypass the configured proxy or obtain credentials to create such evidence. If any coverage cannot be confirmed, stop before editing and use `report_incomplete` with the failed check.

For a justified change, confirm an independently approved live GitHub check is available before editing. If unavailable, use `report_incomplete` without creating a PR. Never dispatch it or obtain credentials yourself. Set `AWMG_SKIP_CREDENTIAL_TESTS=1` for local tests including `tty_stub`; skips do not verify live behavior. Require passing live evidence for the exact patch before publication.
