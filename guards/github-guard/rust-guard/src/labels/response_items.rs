//! Item-based response labeling (legacy format)
//!
//! This module generates item-based labels by cloning JSON data.
//! This is the **legacy** format that's more memory intensive.
//!
//! **Performance Note**: This module clones JSON data by design.
//! For production use with large datasets, prefer `label_response_paths`
//! which uses zero-copy JSON Pointers (RFC 6901).
//!
//! Use path-based labeling (`label_response_paths`) when possible for better
//! performance with large result sets.

use super::apply_tool_labels;
use super::constants::{
    desc_prefix, desc_pull_request, field_names, method_values, scope_names, tool_names,
    UNKNOWN_LABEL_FALLBACK,
};
use super::extract_mcp_response;
use super::helpers::*;
use crate::{LabeledItem, ResourceLabels, SharedLabels};
use serde_json::Value;
use std::borrow::Cow;

/// Extract a slice of response items, supporting REST, search, and GraphQL shapes.
fn extract_items_slice<'a>(response: &'a Value, list_field: &str) -> &'a [Value] {
    if let Some(arr) = response.as_array() {
        arr.as_slice()
    } else if let Some(arr) = response.get("items").and_then(|v| v.as_array()) {
        arr.as_slice()
    } else if let Some(arr) = response.get(list_field).and_then(|v| v.as_array()) {
        arr.as_slice()
    } else if let Some(nodes) = extract_graphql_nodes(response) {
        nodes.as_slice()
    } else if let Some(obj) = extract_graphql_single_object(response) {
        std::slice::from_ref(obj)
    } else if response.is_object()
        && !is_graphql_wrapper(response)
        && !is_search_result_wrapper(response)
        && !is_mcp_text_wrapper(response)
    {
        std::slice::from_ref(response)
    } else {
        &[]
    }
}

/// Extract the base and head repository full names from a pull request item.
fn base_head_repo_names(item: &Value) -> (Option<&str>, Option<&str>) {
    let base = item
        .get("base")
        .and_then(|b| b.get("repo"))
        .and_then(|r| r.get(field_names::FULL_NAME))
        .and_then(|v| v.as_str());
    let head = item
        .get("head")
        .and_then(|h| h.get("repo"))
        .and_then(|r| r.get(field_names::FULL_NAME))
        .and_then(|v| v.as_str());
    (base, head)
}

/// Label individual items in a response (fine-grained labeling)
/// This returns labeled items using the legacy format that works with MCP wrappers
/// Format: `{"items": [{"data": <item>, "labels": {...}}, ...]}`
pub fn label_response_items(
    tool_name: &str,
    tool_args: &Value,
    response: &Value,
    ctx: &PolicyContext,
) -> Vec<LabeledItem> {
    let mut labeled_items = vec![];

    // Skip labeling for error responses (e.g. 404 Not Found).
    // Resource-level labels from tool_rules handle these cases.
    if response.get(field_names::IS_ERROR).and_then(Value::as_bool) == Some(true) {
        crate::log_info("label_response_items: skipping error response (isError=true)");
        return labeled_items;
    }

    // MCP responses are wrapped in {"content":[{"type":"text","text":"..."}]}
    // Extract the actual response from content[0].text if needed
    let actual_response = extract_mcp_response(response);

    match tool_name {
        tool_names::LIST_DISCUSSIONS
        | tool_names::GET_DISCUSSION
        | tool_names::GET_DISCUSSION_COMMENTS => {
            let items = extract_items_slice(&actual_response, "discussions");
            let (repo_full, secrecy) = repo_full_with_secrecy(tool_args, ctx);
            for item in limit_items_with_log(items, tool_name) {
                let id = item
                    .get(field_names::ID)
                    .and_then(|value| {
                        value
                            .as_i64()
                            .map(|number| number.to_string())
                            .or_else(|| value.as_str().map(str::to_string))
                    })
                    .unwrap_or_else(|| UNKNOWN_LABEL_FALLBACK.to_string());
                labeled_items.push(LabeledItem {
                    data: item.clone(),
                    labels: ResourceLabels {
                        description: format!("discussion:{repo_full}#{id}"),
                        secrecy: secrecy.clone(),
                        integrity: user_authored_integrity(
                            item,
                            &repo_full,
                            "discussion",
                            &id,
                            ctx,
                        )
                        .into(),
                    },
                });
            }
        }

        tool_names::ISSUE_ARTIFACT_READ | tool_names::ISSUE_ARTIFACT_WRITE => {
            let (repo_full, secrecy) = repo_full_with_secrecy(tool_args, ctx);
            let integrity: SharedLabels =
                if repo_visibility_private_for_repo_id(&repo_full) == Some(true) {
                    writer_integrity(&repo_full, ctx)
                } else {
                    vec![]
                }
                .into();
            let items = extract_items_slice(&actual_response, "artifacts");
            for item in limit_items_with_log(items, tool_name) {
                labeled_items.push(LabeledItem {
                    data: item.clone(),
                    labels: ResourceLabels {
                        description: format!("issue-artifact:{repo_full}"),
                        secrecy: secrecy.clone(),
                        integrity: integrity.clone(),
                    },
                });
            }
        }

        tool_names::PULL_REQUEST_ARTIFACT_READ | tool_names::PULL_REQUEST_ARTIFACT_WRITE => {
            let (repo_full, secrecy) = repo_full_with_secrecy(tool_args, ctx);
            let items = extract_items_slice(&actual_response, "artifacts");
            for item in limit_items_with_log(items, tool_name) {
                labeled_items.push(LabeledItem {
                    data: item.clone(),
                    labels: ResourceLabels {
                        description: format!("pr-artifact:{repo_full}"),
                        secrecy: secrecy.clone(),
                        integrity: pull_request_artifact_integrity(item, &repo_full, ctx).into(),
                    },
                });
            }
        }

        // === Security alerts - always private, code scanning is writer-level ===
        tool_names::LIST_SECRET_SCANNING_ALERTS
        | tool_names::GET_SECRET_SCANNING_ALERT
        | tool_names::LIST_CODE_SCANNING_ALERTS
        | tool_names::GET_CODE_SCANNING_ALERT
        | tool_names::LIST_DEPENDABOT_ALERTS
        | tool_names::GET_DEPENDABOT_ALERT
        | tool_names::UPDATE_CODE_SCANNING_ALERT
        | tool_names::UPDATE_DEPENDABOT_ALERT
        | tool_names::UPDATE_SECRET_SCANNING_ALERT => {
            let (arg_owner, arg_repo, arg_repo_full) =
                extract_repo_scope_with_query_fallback(tool_args);
            let items = extract_items_slice(&actual_response, "alerts");
            let items_to_process = limit_items_with_log(items, tool_name);

            for item in items_to_process {
                let item_repo = extract_repo_from_item(item);
                let repo_full = if arg_repo_full.is_empty() {
                    item_repo
                } else {
                    arg_repo_full.clone()
                };
                let (owner, repo) = if arg_owner.is_empty() || arg_repo.is_empty() {
                    split_repo_id(&repo_full).unwrap_or(("", ""))
                } else {
                    (arg_owner.as_str(), arg_repo.as_str())
                };
                let number = extract_resource_number(item, "alert", &repo_full);

                labeled_items.push(LabeledItem {
                    data: item.clone(),
                    labels: ResourceLabels {
                        description: format!("security-alert:{repo_full}#{number}"),
                        secrecy: policy_private_scope_label(owner, repo, &repo_full, ctx).into(),
                        integrity: if matches!(
                            tool_name,
                            tool_names::LIST_CODE_SCANNING_ALERTS
                                | tool_names::GET_CODE_SCANNING_ALERT
                                | tool_names::UPDATE_CODE_SCANNING_ALERT
                        ) {
                            writer_integrity(&repo_full, ctx)
                        } else {
                            reader_integrity(&repo_full, ctx)
                        }
                        .into(),
                    },
                });
            }
        }

        // === Repository Search - label private repos with approved-level integrity ===
        tool_names::SEARCH_REPOSITORIES => {
            // Response has items array with repositories
            // Each item has a "private" boolean field from the GitHub API
            if let Some(items) = actual_response.get("items").and_then(|v| v.as_array()) {
                crate::log_info(&format!(
                    "label_response: search_repositories found {} items",
                    items.len()
                ));

                // Limit items to prevent WASM memory exhaustion
                let items_to_process = limit_items_with_log(items, tool_names::SEARCH_REPOSITORIES);

                let mut private_count = 0;
                for (i, item) in items_to_process.iter().enumerate() {
                    let is_private = get_bool_or(item, field_names::PRIVATE, false);
                    let full_name =
                        get_str_or(item, field_names::FULL_NAME, UNKNOWN_LABEL_FALLBACK);

                    // Repository metadata has approved-level integrity (endorsed by maintainers)
                    let integrity = writer_integrity(full_name, ctx);

                    if is_private {
                        private_count += 1;
                        crate::log_info(&format!("  [{i}] {full_name} is PRIVATE"));
                        let secrecy = private_repo_secrecy_label(full_name, ctx);
                        labeled_items.push(LabeledItem {
                            data: item.clone(),
                            labels: ResourceLabels {
                                description: format!("{}{}", desc_prefix::REPO, full_name),
                                secrecy: secrecy.into(),
                                integrity: integrity.into(),
                            },
                        });
                    } else {
                        // Public repos - explicitly label as public (empty secrecy)
                        labeled_items.push(LabeledItem {
                            data: item.clone(),
                            labels: ResourceLabels {
                                description: format!("{}{}", desc_prefix::REPO, full_name),
                                secrecy: vec![].into(),
                                integrity: integrity.into(),
                            },
                        });
                    }
                }
                crate::log_info(&format!(
                    "label_response: {} private repos, {} public repos",
                    private_count,
                    items_to_process.len() - private_count
                ));
            } else {
                crate::log_info("label_response: search_repositories - no items array found");
            }
        }

        // === Pull Requests - label by merged state ===
        tool_names::LIST_PULL_REQUESTS
        | tool_names::LIST_PULL_REQUESTS_FF_FIELDS_PARAM
        | tool_names::SEARCH_PULL_REQUESTS
        | tool_names::SEARCH_PULL_REQUESTS_FF_FIELDS_PARAM
        | tool_names::PULL_REQUEST_READ
        | tool_names::GET_PULL_REQUEST => {
            let method = get_str_or(tool_args, field_names::METHOD, "");
            if tool_name == tool_names::PULL_REQUEST_READ
                && matches!(
                    method,
                    method_values::GET_COMMENTS
                        | method_values::GET_REVIEWS
                        | method_values::GET_REVIEW_COMMENTS
                )
            {
                let items = extract_items_slice(&actual_response, "items");
                let (repo_full, secrecy) = repo_full_with_secrecy(tool_args, ctx);
                for item in limit_items_with_log(items, tool_name) {
                    let id = get_str_or(item, field_names::ID, UNKNOWN_LABEL_FALLBACK);
                    labeled_items.push(LabeledItem {
                        data: item.clone(),
                        labels: ResourceLabels {
                            description: format!("{method}:{repo_full}#{id}"),
                            secrecy: secrecy.clone(),
                            integrity: user_authored_integrity(item, &repo_full, method, id, ctx)
                                .into(),
                        },
                    });
                }
            } else if tool_name == tool_names::PULL_REQUEST_READ
                && method == method_values::GET_COMMITS
            {
                let items = extract_items_slice(&actual_response, "items");
                let (repo_full, secrecy) = repo_full_with_secrecy(tool_args, ctx);
                let repo_private = repo_visibility_private_for_repo_id(&repo_full);
                for item in limit_items_with_log(items, tool_name) {
                    let sha = get_str_or(item, field_names::SHA, UNKNOWN_LABEL_FALLBACK);
                    labeled_items.push(LabeledItem {
                        data: item.clone(),
                        labels: ResourceLabels {
                            description: format!(
                                "{}{}@{}",
                                desc_prefix::COMMIT,
                                repo_full,
                                short_sha(sha)
                            ),
                            secrecy: secrecy.clone(),
                            integrity: commit_integrity_with_visibility(
                                item,
                                &repo_full,
                                repo_private,
                                false,
                                ctx,
                            )
                            .into(),
                        },
                    });
                }
            } else if tool_name == tool_names::PULL_REQUEST_READ
                && matches!(method, method_values::GET_FILES | method_values::GET_DIFF)
            {
                let (repo_full, secrecy) = repo_full_with_secrecy(tool_args, ctx);
                let integrity: SharedLabels =
                    pull_request_content_integrity(tool_args, &repo_full, ctx).into();
                let (items, _) = extract_items_array(&actual_response);
                let items = items
                    .map(Vec::as_slice)
                    .unwrap_or_else(|| std::slice::from_ref(actual_response.as_ref()));
                for item in limit_items_with_log(items, tool_name) {
                    labeled_items.push(LabeledItem {
                        data: item.clone(),
                        labels: ResourceLabels {
                            description: desc_pull_request::CONTENT.to_string(),
                            secrecy: secrecy.clone(),
                            integrity: integrity.clone(),
                        },
                    });
                }
            } else if is_non_get_read_sub_method(tool_name, tool_names::PULL_REQUEST_READ, method) {
                // Path labeling supplies conservative defaults for the remaining
                // dispatched methods.
            } else {
                let items = extract_items_slice(&actual_response, "pull_requests");

                if !items.is_empty() {
                    let items_to_process =
                        limit_items_with_log(items, tool_names::LIST_PULL_REQUESTS);
                    let (arg_owner, arg_repo, arg_repo_full) =
                        extract_repo_scope_with_query_fallback(tool_args);
                    let default_repo_private = repo_private_fallback(&arg_owner, &arg_repo);
                    // All tools in this match arm use shared repo secrecy except search_pull_requests,
                    // which uses per-item secrecy derived from each PR's repository.
                    let secrecy = if is_search_pr_variant(tool_name) {
                        vec![]
                    } else {
                        repo_visibility_secrecy(&arg_owner, &arg_repo, &arg_repo_full, ctx)
                    };
                    let secrecy_shared: SharedLabels = secrecy.into();

                    for item in items_to_process {
                        let number = extract_resource_number(item, "pr", &arg_repo_full);

                        // Get repo info from the PR's base or head, with fallback to
                        // extract_repo_from_item (parses repository_url, html_url, etc.)
                        let (base_repo, head_repo) = base_head_repo_names(item);
                        let base_head_repo = base_repo.or(head_repo).unwrap_or("");
                        let item_repo_fallback = if base_head_repo.is_empty() {
                            extract_repo_from_item(item)
                        } else {
                            String::new()
                        };
                        let repo_full_name = if !base_head_repo.is_empty() {
                            base_head_repo
                        } else if !item_repo_fallback.is_empty() {
                            &item_repo_fallback
                        } else {
                            &arg_repo_full
                        };
                        let repo_private = repo_visibility_private_for_repo_id(repo_full_name)
                            .unwrap_or(default_repo_private);

                        // `is_forked_pr` treats an empty (but present) full_name as
                        // "unknown" (None). For list items we still want to compare
                        // empty full_name values directly (e.g. both empty → same repo,
                        // one empty → mismatched), so fall back to a permissive
                        // comparison instead of leaving fork status undetermined.
                        let is_forked = is_forked_pr(item).or_else(|| {
                            pr_side_full_name(item, "base")
                                .zip(pr_side_full_name(item, "head"))
                                .map(|(base, head)| !base.eq_ignore_ascii_case(head))
                        });

                        let integrity =
                            pr_integrity(item, repo_full_name, repo_private, is_forked, ctx);

                        labeled_items.push(LabeledItem {
                            data: item.clone(),
                            labels: ResourceLabels {
                                description: format!(
                                    "{}{}#{}",
                                    desc_prefix::PR,
                                    repo_full_name,
                                    number
                                ),
                                secrecy: if is_search_pr_variant(tool_name) {
                                    repo_visibility_secrecy_for_repo_id(repo_full_name, ctx).into()
                                } else {
                                    secrecy_shared.clone()
                                },
                                integrity: integrity.into(),
                            },
                        });
                    }
                }
            } // end else (non-sub-method)
        }

        // === Issues - label by author status ===
        tool_names::LIST_ISSUES
        | tool_names::LIST_ISSUES_FF_FIELDS_PARAM
        | tool_names::SEARCH_ISSUES
        | tool_names::SEARCH_ISSUES_FF_FIELDS_PARAM
        | tool_names::GET_ISSUE
        | tool_names::ISSUE_READ => {
            // For issue_read sub-methods that return non-issue objects (e.g.
            // get_sub_issues, get_labels), skip per-item labeling.
            // Resource-level labels from tool_rules provide correct issue-scoped integrity.
            let method = get_str_or(tool_args, field_names::METHOD, "");
            if skip_issue_read_per_item_labeling(tool_name, method) {
                // Fall through — use resource-level labels from tool_rules
            } else {
                let issue_response = if tool_name == tool_names::ISSUE_READ && method == "get" {
                    actual_response
                        .get("issue")
                        .filter(|issue| issue.is_object())
                        .unwrap_or(&actual_response)
                } else {
                    &actual_response
                };
                let items = extract_items_slice(issue_response, "issues");

                // Limit items to prevent WASM memory exhaustion
                let items_limited = limit_items_with_log(items, tool_names::LIST_ISSUES);

                // Get owner/repo from tool_args for contributor verification
                let (arg_owner, arg_repo, default_repo_full_name) =
                    extract_repo_scope_with_query_fallback(tool_args);
                let default_repo_private = repo_private_fallback(&arg_owner, &arg_repo);
                // All tools in this match arm use shared repo secrecy except search_issues,
                // which uses per-item secrecy derived from each issue's repository.
                let secrecy = if is_search_issue_variant(tool_name) {
                    vec![]
                } else {
                    repo_visibility_secrecy(&arg_owner, &arg_repo, &default_repo_full_name, ctx)
                };
                let secrecy_shared: SharedLabels = secrecy.into();

                for item in items_limited {
                    let item_repo = extract_repo_from_item(item);
                    let repo_full_name: Cow<'_, str> = if item_repo.is_empty() {
                        Cow::Borrowed(default_repo_full_name.as_str())
                    } else {
                        Cow::Owned(item_repo)
                    };

                    let repo_private = repo_visibility_private_for_repo_id(&repo_full_name)
                        .unwrap_or(default_repo_private);
                    let number = extract_resource_number(item, "issue", &repo_full_name);
                    let integrity = issue_integrity(item, &repo_full_name, repo_private, ctx);

                    labeled_items.push(LabeledItem {
                        data: item.clone(),
                        labels: ResourceLabels {
                            description: format!(
                                "{}{}#{}",
                                desc_prefix::ISSUE,
                                repo_full_name,
                                number
                            ),
                            secrecy: if is_search_issue_variant(tool_name) {
                                repo_visibility_secrecy_for_repo_id(&repo_full_name, ctx).into()
                            } else {
                                secrecy_shared.clone()
                            },
                            integrity: integrity.into(),
                        },
                    });
                }
            } // end else (non-sub-method)
        }

        // === File Contents - repo-scoped secrecy ===
        tool_names::GET_FILE_CONTENTS
        | tool_names::GET_FILE_BLAME
        | tool_names::GET_FILE_CONTENTS_FF_FIELDS_PARAM => {
            let all_items = collect_items_simple(&actual_response);

            let items_limited =
                limit_items_with_log(all_items.as_slice(), tool_names::GET_FILE_CONTENTS);
            let repo_full_name = extract_repo_id(tool_args);
            let (secrecy, file_integrity, _) = apply_tool_labels(
                tool_name,
                tool_args,
                &repo_full_name,
                vec![],
                vec![],
                String::new(),
                ctx,
            );
            let secrecy_shared: SharedLabels = secrecy.into();
            let file_integrity_shared: SharedLabels = file_integrity.into();

            let has_resource_text = actual_response
                .get("content")
                .and_then(Value::as_array)
                .is_some_and(|content| {
                    content.iter().any(|item| {
                        item.get("resource")
                            .and_then(|resource| resource.get(field_names::TEXT))
                            .and_then(Value::as_str)
                            .is_some()
                    })
                });
            if items_limited.is_empty() && has_resource_text {
                labeled_items.push(LabeledItem {
                    data: actual_response.as_ref().clone(),
                    labels: ResourceLabels {
                        description: format!("file:{repo_full_name}"),
                        secrecy: secrecy_shared.clone(),
                        integrity: file_integrity_shared.clone(),
                    },
                });
            }

            for &item in items_limited {
                labeled_items.push(LabeledItem {
                    data: item.clone(),
                    labels: ResourceLabels {
                        description: format!("file:{repo_full_name}"),
                        secrecy: secrecy_shared.clone(),
                        integrity: file_integrity_shared.clone(),
                    },
                });
            }
        }

        tool_names::SEARCH_COMMITS => {
            let (_, _, repo_full) = extract_repo_scope_with_query_fallback(tool_args);
            let (items, _) = extract_items_array(&actual_response);
            if let Some(items) = items {
                for item in limit_items_with_log(items, tool_name) {
                    let item_repo = extract_repo_from_item(item);
                    let repo = if item_repo.is_empty() {
                        &repo_full
                    } else {
                        &item_repo
                    };
                    labeled_items.push(LabeledItem {
                        data: item.clone(),
                        labels: ResourceLabels {
                            description: format!(
                                "commit:{repo}@{}",
                                short_sha(get_str_or(item, field_names::SHA, ""))
                            ),
                            secrecy: repo_visibility_secrecy_for_repo_id(repo, ctx).into(),
                            integrity: if author_denied(extract_author_login(item), ctx) {
                                blocked_integrity(repo, ctx)
                            } else {
                                writer_integrity(repo, ctx)
                            }
                            .into(),
                        },
                    });
                }
            }
        }

        // === Commits - label by branch (default branch = merged) ===
        tool_names::LIST_COMMITS
        | tool_names::LIST_COMMITS_FF_FIELDS_PARAM
        | tool_names::GET_COMMIT => {
            let all_items = collect_items_simple(&actual_response);

            // Limit items to prevent WASM memory exhaustion
            let items_limited =
                limit_items_with_log(all_items.as_slice(), tool_names::LIST_COMMITS);

            // Get owner/repo from tool_args
            let (arg_owner, arg_repo, repo_full_name) = extract_repo_info(tool_args);
            let arg_branch = get_str_or(tool_args, field_names::SHA, "");
            let secrecy = repo_visibility_secrecy(&arg_owner, &arg_repo, &repo_full_name, ctx);
            let repo_private = repo_visibility_private_for_repo_id(&repo_full_name);
            let is_default_branch = is_default_branch_commit_context(tool_name, arg_branch);
            let secrecy_shared: SharedLabels = secrecy.into();

            for item in items_limited.iter().copied() {
                let sha = get_str_or(item, field_names::SHA, "");
                let short_sha = short_sha(sha);

                let integrity = commit_integrity_with_visibility(
                    item,
                    &repo_full_name,
                    repo_private,
                    is_default_branch,
                    ctx,
                );

                labeled_items.push(LabeledItem {
                    data: item.clone(),
                    labels: ResourceLabels {
                        description: format!(
                            "{}{}@{}",
                            desc_prefix::COMMIT,
                            repo_full_name,
                            short_sha
                        ),
                        secrecy: secrecy_shared.clone(),
                        integrity: integrity.into(),
                    },
                });
            }
        }

        // === Gists - label by visibility ===
        tool_names::LIST_GISTS | tool_names::GET_GIST => {
            let all_items = collect_items_simple(&actual_response);

            // Limit items to prevent WASM memory exhaustion
            let items_limited = limit_items_with_log(all_items.as_slice(), tool_names::LIST_GISTS);

            let gist_integrity = reader_integrity(scope_names::USER, ctx);
            let gist_integrity_shared: SharedLabels = gist_integrity.into();
            for item in items_limited.iter().copied() {
                let secrecy = gist_secrecy_for_item(item);
                let id = get_str_or(item, field_names::ID, UNKNOWN_LABEL_FALLBACK);

                // Gists have contributor-level integrity (user content)
                labeled_items.push(LabeledItem {
                    data: item.clone(),
                    labels: ResourceLabels {
                        description: format!("{}{}", desc_prefix::GIST, id),
                        secrecy: secrecy.into(),
                        integrity: gist_integrity_shared.clone(),
                    },
                });
            }
        }

        // === Notifications - all are private ===
        tool_names::LIST_NOTIFICATIONS | tool_names::GET_NOTIFICATION_DETAILS => {
            let items = actual_response.as_array();

            if let Some(items) = items {
                let notif_secrecy = private_user_label();
                let notif_integrity = none_integrity("", ctx);
                let notif_secrecy_shared: SharedLabels = notif_secrecy.into();
                let notif_integrity_shared: SharedLabels = notif_integrity.into();
                for item in items {
                    let id = get_str_or(item, field_names::ID, UNKNOWN_LABEL_FALLBACK);
                    labeled_items.push(LabeledItem {
                        data: item.clone(),
                        labels: ResourceLabels {
                            description: format!("{}{}", desc_prefix::NOTIFICATION, id),
                            secrecy: notif_secrecy_shared.clone(),
                            integrity: notif_integrity_shared.clone(),
                        },
                    });
                }
            }
        }

        // === Releases - merged-level integrity (endorsed) ===
        tool_names::LIST_RELEASES
        | tool_names::LIST_RELEASES_FF_FIELDS_PARAM
        | tool_names::GET_LATEST_RELEASE
        | tool_names::GET_RELEASE_BY_TAG => {
            let all_items = collect_items_simple(&actual_response);

            // Limit items to prevent WASM memory exhaustion
            let items_limited =
                limit_items_with_log(all_items.as_slice(), tool_names::LIST_RELEASES);

            let (arg_owner, arg_repo, repo_full_name) = extract_repo_info(tool_args);
            let secrecy = repo_visibility_secrecy(&arg_owner, &arg_repo, &repo_full_name, ctx);

            let secrecy_shared: SharedLabels = secrecy.into();
            for item in items_limited.iter().copied() {
                let tag = get_str_or(item, field_names::TAG_NAME, UNKNOWN_LABEL_FALLBACK);

                // Releases have merged-level integrity (endorsed by maintainers)
                labeled_items.push(LabeledItem {
                    data: item.clone(),
                    labels: ResourceLabels {
                        description: format!("{}{}@{}", desc_prefix::RELEASE, repo_full_name, tag),
                        secrecy: secrecy_shared.clone(),
                        integrity: release_integrity(item, &repo_full_name, ctx).into(),
                    },
                });
            }
        }

        _ => {}
    }

    labeled_items
}

#[cfg(test)]
mod tests {
    use super::super::constants::label_constants;
    use super::*;
    use crate::labels::helpers::PolicyContext;
    use serde_json::json;

    fn default_ctx() -> PolicyContext {
        PolicyContext::default()
    }

    #[test]
    fn issue_artifact_update_response_uses_conservative_integrity() {
        let ctx = default_ctx();
        let args = json!({
            "owner": "octocat",
            "repo": "issue-artifact-labels",
            "method": "update",
            "issue_number": 42,
            "name": "artifact"
        });
        let response = json!({"name": "artifact", "body": "existing artifact content"});

        for private in [false, true] {
            let repo_id = "octocat/issue-artifact-labels";
            let _visibility =
                super::super::backend::cache_repo_visibility_for_tests(repo_id, private);
            let items =
                label_response_items(tool_names::ISSUE_ARTIFACT_WRITE, &args, &response, &ctx);

            assert_eq!(items.len(), 1);
            let integrity: Vec<String> = items[0].labels.integrity.iter().cloned().collect();
            let expected = if private {
                writer_integrity(repo_id, &ctx)
            } else {
                vec![]
            };
            assert_eq!(integrity, expected, "private={private}");
        }
    }

    #[test]
    fn issue_artifact_items_share_integrity_labels() {
        let ctx = default_ctx();
        let repo_id = "octocat/shared-artifact-labels";
        let args = json!({"owner": "octocat", "repo": "shared-artifact-labels"});
        let response = json!({"artifacts": [{"name": "first"}, {"name": "second"}]});

        for private in [false, true] {
            let _visibility =
                super::super::backend::cache_repo_visibility_for_tests(repo_id, private);
            let expected = if private {
                writer_integrity(repo_id, &ctx)
            } else {
                vec![]
            };
            for tool in [
                tool_names::ISSUE_ARTIFACT_READ,
                tool_names::ISSUE_ARTIFACT_WRITE,
            ] {
                let items = label_response_items(tool, &args, &response, &ctx);

                assert_eq!(items.len(), 2);
                for item in &items {
                    assert_eq!(
                        item.labels.integrity, expected,
                        "tool={tool}, private={private}"
                    );
                }
                assert!(std::sync::Arc::ptr_eq(
                    &items[0].labels.integrity.0,
                    &items[1].labels.integrity.0,
                ));
            }
        }
    }

    #[test]
    fn pull_request_artifact_responses_preserve_untrusted_content() {
        let ctx = default_ctx();
        let repo_id = "octocat/pr-artifact-responses";
        let artifact = json!({
            "id": 1,
            "number": 1,
            "name": "report",
            "name_key": "cmVwb3J0",
            "body": "untrusted artifact content",
            "creator": {"login": "repo-maintainer"},
            "author_association": "OWNER"
        });
        for private in [false, true] {
            let _visibility =
                super::super::backend::cache_repo_visibility_for_tests(repo_id, private);
            let expected_secrecy = if private {
                policy_private_scope_label("octocat", "pr-artifact-responses", repo_id, &ctx)
            } else {
                vec![]
            };
            for (tool, method, response) in [
                (
                    tool_names::PULL_REQUEST_ARTIFACT_READ,
                    "list",
                    json!({"list": {"artifacts": [artifact.clone()], "page": 1, "perPage": 30}}),
                ),
                (
                    tool_names::PULL_REQUEST_ARTIFACT_WRITE,
                    "upsert",
                    json!({"artifact": artifact.clone()}),
                ),
                (
                    tool_names::PULL_REQUEST_ARTIFACT_WRITE,
                    "delete",
                    json!({"deleted": {"pull_number": 42, "name": "report", "message": "artifact deleted"}}),
                ),
            ] {
                let args = json!({
                    "owner": "octocat",
                    "repo": "pr-artifact-responses",
                    "pull_number": 42,
                    "method": method
                });
                for wrapped in [false, true] {
                    let result = if wrapped {
                        json!({"content": [{"type": "text", "text": response.to_string()}]})
                    } else {
                        response.clone()
                    };
                    let items = label_response_items(tool, &args, &result, &ctx);
                    assert_eq!(items.len(), 1, "{tool}/{method}, wrapped={wrapped}");
                    assert_eq!(items[0].data, response, "{tool}/{method}");
                    assert_eq!(items[0].labels.secrecy, expected_secrecy, "{tool}/{method}");
                    assert_eq!(
                        items[0].labels.integrity,
                        none_integrity(repo_id, &ctx),
                        "{tool}/{method}, private={private}"
                    );
                    assert_eq!(
                        items[0].labels.description,
                        format!("pr-artifact:{repo_id}"),
                        "{tool}/{method}"
                    );
                }
            }
        }
    }

    /// Unknown tool names fall through to `_ => {}` and return an empty vec.
    #[test]
    fn unknown_tool_returns_empty() {
        let ctx = default_ctx();
        let result =
            label_response_items("no_such_tool", &json!({}), &json!({"some": "data"}), &ctx);
        assert!(result.is_empty());
    }

    /// isError=true responses are skipped immediately, regardless of tool name.
    #[test]
    fn error_response_is_skipped() {
        let ctx = default_ctx();
        let result = label_response_items(
            "search_repositories",
            &json!({}),
            &json!({"isError": true, "items": [{"full_name": "org/repo", "private": false}]}),
            &ctx,
        );
        assert!(result.is_empty());
    }

    /// A private repository in search results gets a private:owner/repo secrecy label.
    #[test]
    fn search_repositories_private_repo_gets_private_label() {
        let ctx = default_ctx();
        let response = json!({
            "items": [{"full_name": "org/secret", "private": true}]
        });
        let result = label_response_items("search_repositories", &json!({}), &response, &ctx);
        assert_eq!(result.len(), 1);
        let labels = &result[0].labels;
        let secrecy: Vec<String> = labels.secrecy.iter().cloned().collect();
        assert!(
            secrecy.iter().any(|s| s == label_constants::PRIVATE_BASE
                || s.starts_with(label_constants::PRIVATE_PREFIX)),
            "private repo should get a private secrecy label, got: {secrecy:?}"
        );
    }

    #[test]
    fn extract_items_slice_supports_type_specific_envelope() {
        let response = json!({
            "pull_requests": [{"number": 1}]
        });

        let items = extract_items_slice(&response, "pull_requests");

        assert_eq!(items.len(), 1);
        assert_eq!(
            items[0].get("number").and_then(serde_json::Value::as_u64),
            Some(1)
        );
    }

    #[test]
    fn discussion_singletons_use_their_own_author_for_rest_and_graphql() {
        let ctx = PolicyContext {
            trusted_users: vec!["dual-listed".to_string()],
            blocked_users: vec!["dual-listed".to_string()],
            ..Default::default()
        };
        let args = json!({"owner": "octocat", "repo": "hello-world"});
        let discussion = json!({
            "id": "D_kw",
            "author": {"login": "dual-listed"},
            "authorAssociation": "OWNER"
        });

        for response in [
            discussion.clone(),
            json!({"data": {"repository": {"discussion": discussion.clone()}}}),
        ] {
            let result = label_response_items(tool_names::GET_DISCUSSION, &args, &response, &ctx);
            assert_eq!(result.len(), 1);
            assert_eq!(
                result[0].labels.integrity,
                blocked_integrity("octocat/hello-world", &ctx)
            );
        }
    }

    #[test]
    fn extract_items_slice_promotes_single_rest_object() {
        let response = json!({
            "number": 42,
            "title": "singleton"
        });

        let items = extract_items_slice(&response, "issues");

        assert_eq!(items.len(), 1);
        assert_eq!(
            items[0].get("number").and_then(serde_json::Value::as_u64),
            Some(42)
        );
    }

    #[test]
    fn base_head_repo_names_extracts_both_repositories() {
        let item = json!({
            "base": {"repo": {"full_name": "octo/base"}},
            "head": {"repo": {"full_name": "octo/fork"}}
        });

        assert_eq!(
            base_head_repo_names(&item),
            (Some("octo/base"), Some("octo/fork"))
        );
    }

    /// Notifications are labelled as private with a `notification:{id}` description.
    #[test]
    fn list_notifications_labels_each_item_as_private() {
        let ctx = default_ctx();
        let response = json!([
            {"id": "1", "subject": {"title": "PR reviewed"}},
            {"id": "2", "subject": {"title": "Mention"}}
        ]);
        let result = label_response_items("list_notifications", &json!({}), &response, &ctx);
        assert_eq!(result.len(), 2);
        let expected_secrecy = private_user_label();
        for item in &result {
            assert_eq!(
                item.labels.secrecy, expected_secrecy,
                "notification secrecy should be private:user"
            );
        }
    }

    /// The description field is formatted as `notification:{id}` for each item.
    #[test]
    fn list_notifications_description_includes_id() {
        let ctx = default_ctx();
        let response = json!([{"id": "42"}]);
        let result = label_response_items("list_notifications", &json!({}), &response, &ctx);
        assert_eq!(result.len(), 1);
        assert_eq!(result[0].labels.description, "notification:42");
    }

    /// An empty notifications array returns an empty result set.
    #[test]
    fn get_notification_details_empty_array_returns_empty() {
        let ctx = default_ctx();
        let result = label_response_items("get_notification_details", &json!({}), &json!([]), &ctx);
        assert!(result.is_empty());
    }

    #[test]
    fn list_pull_requests_preserves_empty_full_name_fork_semantics() {
        let ctx = default_ctx();
        let tool_args = json!({
            "owner": "owner",
            "repo": "repo"
        });

        // Exactly one empty full_name must be treated as forked (Some(true)).
        let one_empty_response = json!({
            "pull_requests": [{
                "number": 1,
                "author_association": "NONE",
                "base": { "repo": { "full_name": "owner/repo" } },
                "head": { "repo": { "full_name": "" } }
            }]
        });
        let one_empty_result =
            label_response_items("list_pull_requests", &tool_args, &one_empty_response, &ctx);
        assert_eq!(one_empty_result.len(), 1);
        assert_eq!(
            one_empty_result[0].labels.integrity,
            reader_integrity("owner/repo", &ctx)
        );

        // Both empty full_name values must be treated as direct (Some(false)).
        let both_empty_response = json!({
            "pull_requests": [{
                "number": 2,
                "author_association": "NONE",
                "base": { "repo": { "full_name": "" } },
                "head": { "repo": { "full_name": "" } }
            }]
        });
        let both_empty_result =
            label_response_items("list_pull_requests", &tool_args, &both_empty_response, &ctx);
        assert_eq!(both_empty_result.len(), 1);
        assert_eq!(
            both_empty_result[0].labels.integrity,
            writer_integrity("owner/repo", &ctx)
        );
    }
}
