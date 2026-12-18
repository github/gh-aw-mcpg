//! Path-based response labeling
//!
//! This module generates path-based labels using RFC 6901 JSON Pointers.
//! This is the **preferred** format for response labeling as it avoids
//! cloning JSON objects and is more memory efficient.
//!
//! Returns JSON paths like `/items/0`, `/items/1` pointing to labeled objects
//! in the response, rather than cloning the entire data.

use super::apply_tool_labels;
use super::constants::{
    desc_default, desc_prefix, desc_pull_request, field_names, method_values, scope_names,
    tool_names, MAX_ITEMS_PER_RESPONSE, UNKNOWN_LABEL_FALLBACK,
};
use super::extract_mcp_response;
use super::helpers::*;
use serde_json::Value;
use std::borrow::Cow;

/// Result of path-based labeling
#[derive(Debug)]
pub struct PathLabelResult {
    pub labeled_paths: Vec<crate::PathLabel>,
    pub default_labels: Option<crate::ResourceLabels>,
    pub items_path: Option<&'static str>,
    pub items_paths: Option<Vec<String>>,
}

fn default_repo_for_items(arg_repo_full: String, items: &[Value]) -> String {
    if !arg_repo_full.is_empty() {
        return arg_repo_full;
    }
    items
        .first()
        .map(extract_repo_from_item)
        .unwrap_or_default()
}

fn commit_repo_visibility(
    repo_for_labels: &str,
    default_repo: &str,
    default_repo_private: Option<bool>,
    lookup: impl FnOnce(&str) -> Option<bool>,
) -> Option<bool> {
    if repo_for_labels.eq_ignore_ascii_case(default_repo) {
        default_repo_private
    } else {
        lookup(repo_for_labels)
    }
}

fn dispatched_method(tool_args: &Value) -> &str {
    get_str_or(tool_args, field_names::METHOD, "")
}

fn repo_default_labels(
    description: &str,
    secrecy: crate::SharedLabels,
    integrity: impl Into<crate::SharedLabels>,
) -> crate::ResourceLabels {
    crate::ResourceLabels {
        description: description.to_string(),
        secrecy,
        integrity: integrity.into(),
    }
}

/// Labels every response item and the collection with shared repository labels.
fn pull_request_items_result(
    tool_name: &str,
    description: &str,
    actual_response: &Value,
    secrecy: crate::SharedLabels,
    integrity: crate::SharedLabels,
) -> PathLabelResult {
    let (items, items_path) = extract_items_array(actual_response);
    let labeled_paths = items
        .map(|items| {
            limit_items_with_log(items, tool_name)
                .iter()
                .enumerate()
                .map(|(index, _)| crate::PathLabel {
                    path: make_item_path(items_path, index),
                    labels: repo_default_labels(description, secrecy.clone(), integrity.clone()),
                })
                .collect()
        })
        .unwrap_or_default();
    PathLabelResult {
        labeled_paths,
        default_labels: Some(repo_default_labels(description, secrecy, integrity)),
        items_path: (!items_path.is_empty()).then_some(items_path),
        items_paths: None,
    }
}

fn label_author_items(
    tool_name: &str,
    tool_args: &Value,
    actual_response: &Value,
    description: &str,
    ctx: &PolicyContext,
) -> Option<PathLabelResult> {
    if tool_name == tool_names::PULL_REQUEST_READ
        && dispatched_method(tool_args) == method_values::GET_REVIEW_COMMENTS
    {
        if let Some(threads) = actual_response
            .get("review_threads")
            .and_then(Value::as_array)
        {
            let (repo_full, secrecy) = repo_full_with_secrecy(tool_args, ctx);
            let mut labeled_paths = Vec::new();
            let mut items_paths = Vec::new();
            for (thread_index, thread) in threads.iter().enumerate() {
                // Unknown thread shapes must still fall back to the coarse decision.
                let comments = thread.get("comments")?.as_array()?;
                let path = format!("/review_threads/{thread_index}/comments");
                items_paths.push(path.clone());
                let remaining = MAX_ITEMS_PER_RESPONSE.saturating_sub(labeled_paths.len());
                for (index, item) in limit_items_with_log(comments, tool_name)
                    .iter()
                    .take(remaining)
                    .enumerate()
                {
                    let mut label = author_item_label(item, &repo_full, description, &secrecy, ctx);
                    label.path = format!("{path}/{index}");
                    labeled_paths.push(label);
                }
            }
            return Some(PathLabelResult {
                labeled_paths,
                default_labels: Some(repo_default_labels(
                    description,
                    secrecy,
                    none_integrity(&repo_full, ctx),
                )),
                items_path: None,
                items_paths: Some(items_paths),
            });
        }
    }
    let (items, items_path) = extract_items_array(actual_response);
    let items = items?;
    let (repo_full, secrecy) = repo_full_with_secrecy(tool_args, ctx);
    let limited_items = limit_items_with_log(items, tool_name);
    let labeled_paths = limited_items
        .iter()
        .enumerate()
        .map(|(index, item)| {
            let mut label = author_item_label(item, &repo_full, description, &secrecy, ctx);
            label.path = make_item_path(items_path, index);
            label
        })
        .collect();

    Some(PathLabelResult {
        labeled_paths,
        default_labels: Some(repo_default_labels(
            description,
            secrecy,
            none_integrity(&repo_full, ctx),
        )),
        items_path: (!items_path.is_empty()).then_some(items_path),
        items_paths: None,
    })
}

fn author_item_label(
    item: &Value,
    repo_full: &str,
    description: &str,
    secrecy: &crate::SharedLabels,
    ctx: &PolicyContext,
) -> crate::PathLabel {
    let id = item
        .get(field_names::ID)
        .and_then(|value| {
            value
                .as_i64()
                .map(|number| number.to_string())
                .or_else(|| value.as_str().map(str::to_string))
        })
        .unwrap_or_else(|| UNKNOWN_LABEL_FALLBACK.to_string());
    crate::PathLabel {
        path: String::new(),
        labels: crate::ResourceLabels {
            description: format!("{description}:{repo_full}#{id}"),
            secrecy: secrecy.clone(),
            integrity: user_authored_integrity(item, repo_full, description, &id, ctx).into(),
        },
    }
}

fn label_graphql_pull_request(
    tool_args: &Value,
    response: &Value,
    ctx: &PolicyContext,
) -> Option<PathLabelResult> {
    let parent_path = "/data/repository/pullRequest";
    let parent = response.pointer(parent_path)?.as_object()?;
    let parent_value = response.pointer(parent_path)?;
    let (repo_full, secrecy) = repo_full_with_secrecy(tool_args, ctx);
    let number = extract_resource_number(parent_value, "pr", &repo_full);
    let private = repo_visibility_private_for_repo_id(&repo_full).unwrap_or(false);
    let mut parent_labels = crate::ResourceLabels {
        description: format!("{}{}#{}", desc_prefix::PR, repo_full, number),
        secrecy: secrecy.clone(),
        integrity: pr_integrity(
            parent_value,
            &repo_full,
            private,
            is_forked_pr(parent_value),
            ctx,
        )
        .into(),
    };
    let mut labeled_paths = Vec::new();
    let mut items_paths = Vec::new();
    let mut valid = true;
    for field in ["reviews", "comments"] {
        if let Some(connection) = parent.get(field).filter(|value| !value.is_null()) {
            let connection_valid = label_graphql_author_connection(
                connection,
                &format!("{parent_path}/{field}"),
                &repo_full,
                &secrecy,
                ctx,
                &mut labeled_paths,
                &mut items_paths,
            );
            valid &= connection_valid;
        }
    }
    if let Some(threads) = parent.get("reviewThreads").filter(|value| !value.is_null()) {
        let mut found = false;
        valid &= graphql_connection_shape_valid(threads);
        for (key, node_key) in [("nodes", ""), ("edges", "/node")] {
            if let Some(nodes) = threads.get(key).and_then(Value::as_array) {
                found = true;
                for (index, thread) in nodes.iter().enumerate() {
                    let thread_path =
                        format!("{parent_path}/reviewThreads/{key}/{index}{node_key}");
                    let thread = if node_key.is_empty() {
                        thread
                    } else {
                        match thread.get("node") {
                            Some(node) if node.is_object() => node,
                            _ => {
                                valid = false;
                                continue;
                            }
                        }
                    };
                    let Some(fields) = thread.as_object() else {
                        valid = false;
                        continue;
                    };
                    for (field, value) in fields {
                        if field != "comments" && (value.is_object() || value.is_array()) {
                            let field = field.replace('~', "~0").replace('/', "~1");
                            labeled_paths.push(crate::PathLabel {
                                path: format!("{thread_path}/{field}"),
                                labels: repo_default_labels(
                                    "unclassified-graphql-resource",
                                    secrecy.clone(),
                                    blocked_integrity(&repo_full, ctx),
                                ),
                            });
                        }
                    }
                    if let Some(comments) = thread.get("comments").filter(|value| !value.is_null())
                    {
                        valid &= label_graphql_author_connection(
                            comments,
                            &format!(
                                "{parent_path}/reviewThreads/{key}/{index}{node_key}/comments"
                            ),
                            &repo_full,
                            &secrecy,
                            ctx,
                            &mut labeled_paths,
                            &mut items_paths,
                        );
                    }
                }
            }
        }
        valid &= found || graphql_connection_metadata_only(threads);
    }
    // Unknown nested shapes must not fall through to a coarser PR label.
    if !valid {
        parent_labels.integrity = blocked_integrity(&repo_full, ctx).into();
    }
    for (field, value) in parent {
        if !value.is_object() && !value.is_array() {
            continue;
        }
        let metadata_fields: &[&str] = match field.as_str() {
            "reviews" | "comments" | "reviewThreads" => continue,
            "author" => &["login", "id", "__typename"],
            "headRepository" | "baseRepository" | "repository" => &[
                "nameWithOwner",
                "name",
                "id",
                "url",
                "isPrivate",
                "__typename",
            ],
            "labels" => &[
                "nodes",
                "edges",
                "node",
                "cursor",
                "pageInfo",
                "hasNextPage",
                "hasPreviousPage",
                "startCursor",
                "endCursor",
                "totalCount",
                "name",
                "id",
                "color",
                "description",
                "__typename",
            ],
            "commits" => &[
                "nodes",
                "edges",
                "node",
                "cursor",
                "pageInfo",
                "hasNextPage",
                "hasPreviousPage",
                "startCursor",
                "endCursor",
                "totalCount",
                "commit",
                "oid",
                "committedDate",
                "__typename",
            ],
            _ => &[],
        };
        if metadata_fields.is_empty() || !graphql_metadata_only(value, metadata_fields) {
            let field = field.replace('~', "~0").replace('/', "~1");
            labeled_paths.push(crate::PathLabel {
                path: format!("{parent_path}/{field}"),
                labels: repo_default_labels(
                    "unclassified-graphql-resource",
                    secrecy.clone(),
                    blocked_integrity(&repo_full, ctx),
                ),
            });
        }
    }
    labeled_paths.push(crate::PathLabel {
        path: parent_path.to_string(),
        labels: parent_labels,
    });
    // This route only authorizes the PR subtree, not other GraphQL roots/resources.
    for (path, allowed) in [("/data", "repository"), ("/data/repository", "pullRequest")] {
        if let Some(fields) = response.pointer(path).and_then(Value::as_object) {
            for key in fields.keys().filter(|key| key.as_str() != allowed) {
                let key = key.replace('~', "~0").replace('/', "~1");
                labeled_paths.push(crate::PathLabel {
                    path: format!("{path}/{key}"),
                    labels: repo_default_labels(
                        "unclassified-graphql-resource",
                        secrecy.clone(),
                        blocked_integrity(&repo_full, ctx),
                    ),
                });
            }
        }
    }
    Some(PathLabelResult {
        labeled_paths,
        default_labels: Some(repo_default_labels(
            desc_pull_request::CONTENT,
            secrecy,
            blocked_integrity(&repo_full, ctx),
        )),
        items_path: None,
        items_paths: Some(items_paths),
    })
}

fn graphql_connection_shape_valid(connection: &Value) -> bool {
    let Some(fields) = connection.as_object() else {
        return false;
    };
    fields.iter().all(|(key, value)| match key.as_str() {
        "nodes" | "edges" => value.is_array(),
        "totalCount" => value.as_u64().is_some(),
        "pageInfo" => graphql_page_info_valid(value),
        "__typename" => value.as_str().is_some(),
        _ => false,
    })
}

fn graphql_page_info_valid(page_info: &Value) -> bool {
    let Some(fields) = page_info.as_object() else {
        return false;
    };
    fields.iter().all(|(key, value)| match key.as_str() {
        "hasNextPage" | "hasPreviousPage" => value.is_boolean(),
        "startCursor" | "endCursor" => value.is_null() || value.as_str().is_some(),
        "__typename" => value.as_str().is_some(),
        _ => false,
    })
}

fn graphql_connection_metadata_only(connection: &Value) -> bool {
    graphql_connection_shape_valid(connection)
        && connection.as_object().is_some_and(|fields| {
            !fields.is_empty()
                && fields
                    .keys()
                    .all(|key| matches!(key.as_str(), "totalCount" | "pageInfo" | "__typename"))
        })
}

fn graphql_metadata_only(value: &Value, allowed_fields: &[&str]) -> bool {
    match value {
        Value::Object(fields) => fields.iter().all(|(key, value)| {
            allowed_fields.contains(&key.as_str()) && graphql_metadata_only(value, allowed_fields)
        }),
        Value::Array(items) => items
            .iter()
            .all(|item| graphql_metadata_only(item, allowed_fields)),
        _ => true,
    }
}

fn label_graphql_author_connection(
    connection: &Value,
    path: &str,
    repo_full: &str,
    secrecy: &crate::SharedLabels,
    ctx: &PolicyContext,
    labeled_paths: &mut Vec<crate::PathLabel>,
    items_paths: &mut Vec<String>,
) -> bool {
    let mut found = false;
    let shape_valid = graphql_connection_shape_valid(connection);
    for key in ["nodes", "edges"] {
        if let Some(items) = connection.get(key).and_then(Value::as_array) {
            found = true;
            let path = format!("{path}/{key}");
            items_paths.push(path.clone());
            let remaining = MAX_ITEMS_PER_RESPONSE.saturating_sub(labeled_paths.len() + 1);
            for (index, item) in items.iter().take(remaining).enumerate() {
                let author_item = if key == "edges" {
                    match item.get("node").filter(|node| node.is_object()) {
                        Some(node) => node,
                        None => return false,
                    }
                } else {
                    item
                };
                if !author_item.is_object() {
                    return false;
                }
                let own_author = own_author_fields(author_item);
                let mut label = author_item_label(&own_author, repo_full, "review", secrecy, ctx);
                label.path = format!("{path}/{index}");
                labeled_paths.push(label);
                if let Some(fields) = author_item.as_object() {
                    for (field, value) in fields {
                        if !value.is_object() && !value.is_array() {
                            continue;
                        }
                        let allowed_fields: &[&str] = match field.as_str() {
                            "author" => &["login", "id", "__typename"],
                            "commit" => &["oid", "committedDate", "__typename"],
                            _ => &[],
                        };
                        if allowed_fields.is_empty()
                            || !graphql_metadata_only(value, allowed_fields)
                        {
                            let node_key = if key == "edges" { "/node" } else { "" };
                            let field = field.replace('~', "~0").replace('/', "~1");
                            labeled_paths.push(crate::PathLabel {
                                path: format!("{path}/{index}{node_key}/{field}"),
                                labels: repo_default_labels(
                                    "unclassified-graphql-resource",
                                    secrecy.clone(),
                                    blocked_integrity(repo_full, ctx),
                                ),
                            });
                        }
                    }
                }
            }
        }
    }
    shape_valid && (found || graphql_connection_metadata_only(connection))
}

fn own_author_fields(item: &Value) -> Value {
    let mut fields = serde_json::Map::new();
    for field in ["id", "author", "authorAssociation", "author_association"] {
        if let Some(value) = item.get(field) {
            fields.insert(field.to_string(), value.clone());
        }
    }
    Value::Object(fields)
}

struct RepoItemsContext<'a> {
    limited_items: &'a [Value],
    items_path: &'static str,
    default_repo: String,
    default_secrecy_shared: crate::SharedLabels,
    default_repo_private: bool,
}

impl RepoItemsContext<'_> {
    /// Build the `PathLabelResult` tail shared by the PR and issue item arms.
    fn to_path_result(
        &self,
        labeled_paths: Vec<crate::PathLabel>,
        description: &str,
        ctx: &PolicyContext,
    ) -> PathLabelResult {
        PathLabelResult {
            labeled_paths,
            default_labels: Some(crate::ResourceLabels {
                description: description.to_string(),
                secrecy: self.default_secrecy_shared.clone(),
                integrity: if self.default_repo_private {
                    writer_integrity(&self.default_repo, ctx)
                } else {
                    none_integrity(&self.default_repo, ctx)
                }
                .into(),
            }),
            items_path: (!self.items_path.is_empty()).then_some(self.items_path),
            items_paths: None,
        }
    }
}

/// Resolve shared repository collection context for issue/PR-style responses.
///
/// `tool_name` identifies the currently executing tool. `search_tool_name` is the
/// search variant used to determine whether to defer to per-item repository secrecy
/// labels (`search_*`) or use a single collection-level secrecy baseline.
fn resolve_repo_item_context<'a>(
    tool_name: &str,
    tool_args: &Value,
    actual_response: &'a Value,
    search_tool_name: &str,
    log_label: &str,
    ctx: &PolicyContext,
) -> Option<RepoItemsContext<'a>> {
    let (items, items_path) = extract_items_array(actual_response);
    let items = items?;

    // Empty search results are server metadata — let lib.rs handle
    // them with properly-scoped writer_integrity via the metadata fallback.
    if items.is_empty() && is_search_result_wrapper(actual_response) {
        return None;
    }

    // Try tool_args first, fall back to extracting from first item
    let (arg_owner, arg_repo, arg_repo_full) = extract_repo_scope_with_query_fallback(tool_args);
    let default_repo_private = repo_private_fallback(&arg_owner, &arg_repo);
    let default_repo = default_repo_for_items(arg_repo_full, items);
    let default_secrecy_shared: crate::SharedLabels = if tool_name != search_tool_name {
        repo_visibility_secrecy(&arg_owner, &arg_repo, &default_repo, ctx)
    } else {
        vec![]
    }
    .into();

    Some(RepoItemsContext {
        limited_items: limit_items_with_log(items, log_label),
        items_path,
        default_repo,
        default_secrecy_shared,
        default_repo_private,
    })
}

fn pull_request_artifact_response_paths(
    tool_name: &str,
    tool_args: &Value,
    actual_response: &Value,
    ctx: &PolicyContext,
) -> Option<PathLabelResult> {
    let (repo_full, secrecy) = repo_full_with_secrecy(tool_args, ctx);
    let description = format!("pr-artifact:{repo_full}");
    let default_integrity = if ctx.blocked_users.is_empty() {
        none_integrity(&repo_full, ctx)
    } else {
        blocked_integrity(&repo_full, ctx)
    };
    let default_labels = repo_default_labels(&description, secrecy.clone(), default_integrity);
    let method = dispatched_method(tool_args);

    if tool_name == tool_names::PULL_REQUEST_ARTIFACT_READ {
        let (items, items_path) = if let Some(items) = actual_response
            .pointer("/list/artifacts")
            .and_then(Value::as_array)
        {
            (items, "/list/artifacts")
        } else if let Some(items) = actual_response.get("artifacts").and_then(Value::as_array) {
            (items, "/artifacts")
        } else {
            (actual_response.as_array()?, "")
        };
        let labeled_paths = limit_items_with_log(items, tool_name)
            .iter()
            .enumerate()
            .map(|(index, item)| crate::PathLabel {
                path: make_item_path(items_path, index),
                labels: crate::ResourceLabels {
                    description: description.clone(),
                    secrecy: secrecy.clone(),
                    integrity: pull_request_artifact_integrity(item, &repo_full, ctx).into(),
                },
            })
            .collect();
        return Some(if items_path.is_empty() {
            PathLabelResult {
                labeled_paths,
                default_labels: Some(default_labels),
                items_path: Some(""),
                items_paths: None,
            }
        } else {
            PathLabelResult {
                labeled_paths,
                default_labels: Some(default_labels),
                items_path: None,
                items_paths: Some(vec![items_path.to_string()]),
            }
        });
    }

    let (field, path) = match method {
        "upsert" => ("artifact", "/artifact"),
        "delete" => ("deleted", "/deleted"),
        _ => return None,
    };
    let item = actual_response.get(field)?;
    Some(PathLabelResult {
        labeled_paths: vec![crate::PathLabel {
            path: path.to_string(),
            labels: crate::ResourceLabels {
                description,
                secrecy,
                integrity: if field == "artifact" {
                    pull_request_artifact_integrity(item, &repo_full, ctx).into()
                } else {
                    none_integrity(&repo_full, ctx).into()
                },
            },
        }],
        default_labels: Some(default_labels),
        items_path: None,
        items_paths: Some(vec![]),
    })
}

/// Generate path-based labels for collection responses (preferred format per GUARD_RESPONSE_LABELING.md)
/// Returns None if the response is not a collection or should use resource labels
/// Returns Some(PathLabelResult) with JSON Pointer paths for collection items
pub fn label_response_paths(
    tool_name: &str,
    tool_args: &Value,
    response: &Value,
    ctx: &PolicyContext,
) -> Option<PathLabelResult> {
    // Skip labeling for error responses (e.g. 404 Not Found).
    // Resource-level labels from tool_rules handle these cases.
    if response.get(field_names::IS_ERROR).and_then(Value::as_bool) == Some(true) {
        crate::log_info("label_response_paths: skipping error response (isError=true)");
        return None;
    }

    // MCP responses are wrapped in {"content":[{"type":"text","text":"..."}]}
    let actual_response = extract_mcp_response(response);

    match tool_name {
        tool_names::PULL_REQUEST_ARTIFACT_READ | tool_names::PULL_REQUEST_ARTIFACT_WRITE => {
            return pull_request_artifact_response_paths(
                tool_name,
                tool_args,
                &actual_response,
                ctx,
            );
        }

        tool_names::LIST_DISCUSSIONS
        | tool_names::GET_DISCUSSION
        | tool_names::GET_DISCUSSION_COMMENTS => {
            if let Some(result) =
                label_author_items(tool_name, tool_args, &actual_response, "discussion", ctx)
            {
                return Some(result);
            }
        }

        // === Security alert lists - always private, code scanning is writer-level ===
        tool_names::LIST_SECRET_SCANNING_ALERTS
        | tool_names::LIST_CODE_SCANNING_ALERTS
        | tool_names::LIST_DEPENDABOT_ALERTS => {
            let (items, items_path) = extract_items_array(&actual_response);
            if let Some(items) = items {
                let (owner, repo, repo_full) = extract_repo_scope_with_query_fallback(tool_args);
                let secrecy: crate::SharedLabels =
                    policy_private_scope_label(&owner, &repo, &repo_full, ctx).into();
                let integrity: crate::SharedLabels =
                    if tool_name == tool_names::LIST_CODE_SCANNING_ALERTS {
                        writer_integrity(&repo_full, ctx)
                    } else {
                        reader_integrity(&repo_full, ctx)
                    }
                    .into();
                let items_to_process = limit_items_with_log(items, tool_name);
                let labeled_paths = items_to_process
                    .iter()
                    .enumerate()
                    .map(|(index, item)| {
                        let number = extract_resource_number(item, "alert", &repo_full);
                        crate::PathLabel {
                            path: make_item_path(items_path, index),
                            labels: crate::ResourceLabels {
                                description: format!("security-alert:{repo_full}#{number}"),
                                secrecy: secrecy.clone(),
                                integrity: integrity.clone(),
                            },
                        }
                    })
                    .collect();

                return Some(PathLabelResult {
                    labeled_paths,
                    default_labels: Some(crate::ResourceLabels {
                        description: "security-alert".to_string(),
                        secrecy,
                        integrity,
                    }),
                    items_path: (!items_path.is_empty()).then_some(items_path),
                    items_paths: None,
                });
            }
        }

        // === Repository Search - label by private/public ===
        tool_names::SEARCH_REPOSITORIES => {
            let (items_opt, items_key) =
                if let Some(arr) = actual_response.get("items").and_then(|v| v.as_array()) {
                    (Some(arr), "items")
                } else if let Some(arr) = actual_response
                    .get("repositories")
                    .and_then(|v| v.as_array())
                {
                    (Some(arr), "repositories")
                } else {
                    (None, "items")
                };
            if let Some(items) = items_opt {
                // Empty search results are server metadata — let lib.rs fallback handle
                if items.is_empty() && is_search_result_wrapper(&actual_response) {
                    return None;
                }
                crate::log_info(&format!(
                    "label_response_paths: search_repositories found {} items",
                    items.len()
                ));

                let limited_items = limit_items_with_log(items, tool_names::SEARCH_REPOSITORIES);
                let mut labeled_paths = Vec::with_capacity(limited_items.len());

                for (i, item) in limited_items.iter().enumerate() {
                    let is_private = get_bool_or(item, field_names::PRIVATE, false);
                    let full_name =
                        get_str_or(item, field_names::FULL_NAME, UNKNOWN_LABEL_FALLBACK);
                    let integrity = writer_integrity(full_name, ctx);

                    let secrecy = if is_private {
                        private_repo_secrecy_label(full_name, ctx)
                    } else {
                        vec![]
                    };

                    labeled_paths.push(crate::PathLabel {
                        path: format!("/{items_key}/{i}"),
                        labels: crate::ResourceLabels {
                            description: format!("{}{}", desc_prefix::REPO, full_name),
                            secrecy: secrecy.into(),
                            integrity: integrity.into(),
                        },
                    });
                }

                return Some(PathLabelResult {
                    labeled_paths,
                    default_labels: Some(crate::ResourceLabels {
                        description: desc_default::REPOSITORY.to_string(),
                        secrecy: vec![].into(),
                        integrity: none_integrity("", ctx).into(),
                    }),
                    items_path: Some(match items_key {
                        "repositories" => "/repositories",
                        _ => "/items",
                    }),
                    items_paths: None,
                });
            }
        }

        // === Pull Requests - label by merged state ===
        tool_names::LIST_PULL_REQUESTS
        | tool_names::LIST_PULL_REQUESTS_FF_FIELDS_PARAM
        | tool_names::SEARCH_PULL_REQUESTS
        | tool_names::SEARCH_PULL_REQUESTS_FF_FIELDS_PARAM
        | tool_names::PULL_REQUEST_READ
        | tool_names::GET_PULL_REQUEST => {
            let method = dispatched_method(tool_args);
            if tool_name == tool_names::PULL_REQUEST_READ && matches!(method, "" | "get") {
                if let Some(result) = label_graphql_pull_request(tool_args, &actual_response, ctx) {
                    return Some(result);
                }
            }
            if tool_name == tool_names::PULL_REQUEST_READ
                && matches!(
                    method,
                    method_values::GET_COMMENTS
                        | method_values::GET_REVIEWS
                        | method_values::GET_REVIEW_COMMENTS
                )
            {
                return label_author_items(tool_name, tool_args, &actual_response, method, ctx);
            } else if tool_name == tool_names::PULL_REQUEST_READ
                && method == method_values::GET_COMMITS
            {
                let (items, items_path) = extract_items_array(&actual_response);
                if let Some(items) = items {
                    let (repo_full, secrecy) = repo_full_with_secrecy(tool_args, ctx);
                    let repo_private = repo_visibility_private_for_repo_id(&repo_full);
                    let limited_items = limit_items_with_log(items, tool_name);
                    let labeled_paths = limited_items
                        .iter()
                        .enumerate()
                        .map(|(index, item)| {
                            let sha = get_str_or(item, field_names::SHA, UNKNOWN_LABEL_FALLBACK);
                            crate::PathLabel {
                                path: make_item_path(items_path, index),
                                labels: crate::ResourceLabels {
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
                            }
                        })
                        .collect();
                    return Some(PathLabelResult {
                        labeled_paths,
                        default_labels: Some(repo_default_labels(
                            desc_default::COMMIT,
                            secrecy,
                            if ctx.blocked_users.is_empty() {
                                none_integrity(&repo_full, ctx)
                            } else {
                                blocked_integrity(&repo_full, ctx)
                            },
                        )),
                        items_path: (!items_path.is_empty()).then_some(items_path),
                        items_paths: None,
                    });
                }
            } else if tool_name == tool_names::PULL_REQUEST_READ
                && matches!(method, method_values::GET_FILES | method_values::GET_DIFF)
            {
                let (repo_full, secrecy) = repo_full_with_secrecy(tool_args, ctx);
                let integrity: crate::SharedLabels =
                    pull_request_content_integrity(tool_args, &repo_full, ctx).into();
                return Some(pull_request_items_result(
                    tool_name,
                    desc_pull_request::CONTENT,
                    &actual_response,
                    secrecy,
                    integrity,
                ));
            } else if tool_name == tool_names::PULL_REQUEST_READ
                && matches!(
                    method,
                    method_values::GET_CHECK_RUNS | method_values::GET_STATUS
                )
            {
                let (repo_full, secrecy) = repo_full_with_secrecy(tool_args, ctx);
                let integrity: crate::SharedLabels = writer_integrity(&repo_full, ctx).into();
                return Some(pull_request_items_result(
                    tool_name,
                    desc_pull_request::STATUS,
                    &actual_response,
                    secrecy,
                    integrity,
                ));
            } else if let Some(repo_item_ctx) = resolve_repo_item_context(
                tool_name,
                tool_args,
                &actual_response,
                tool_names::SEARCH_PULL_REQUESTS,
                tool_names::LIST_PULL_REQUESTS,
                ctx,
            ) {
                let mut labeled_paths = Vec::with_capacity(repo_item_ctx.limited_items.len());

                for (i, item) in repo_item_ctx.limited_items.iter().enumerate() {
                    // Extract repo from each item (may differ for search results)
                    let item_repo = extract_repo_from_item(item);
                    let repo_for_labels = if item_repo.is_empty() {
                        &repo_item_ctx.default_repo
                    } else {
                        &item_repo
                    };

                    let is_forked = is_forked_pr(item);

                    let item_repo_private = repo_visibility_private_for_repo_id(repo_for_labels)
                        .unwrap_or(repo_item_ctx.default_repo_private);

                    let pr_number = extract_resource_number(item, "pr", repo_for_labels);
                    let integrity =
                        pr_integrity(item, repo_for_labels, item_repo_private, is_forked, ctx);
                    let path = make_item_path(repo_item_ctx.items_path, i);

                    labeled_paths.push(crate::PathLabel {
                        path,
                        labels: crate::ResourceLabels {
                            description: format!(
                                "{}{}#{}",
                                desc_prefix::PR,
                                repo_for_labels,
                                pr_number
                            ),
                            secrecy: if is_search_pr_variant(tool_name) {
                                repo_visibility_secrecy_for_repo_id(repo_for_labels, ctx).into()
                            } else {
                                repo_item_ctx.default_secrecy_shared.clone()
                            },
                            integrity: integrity.into(),
                        },
                    });
                }

                return Some(repo_item_ctx.to_path_result(
                    labeled_paths,
                    desc_default::PULL_REQUEST,
                    ctx,
                ));
            }
        }

        // === Issues - label by author contributor status ===
        tool_names::LIST_ISSUES
        | tool_names::LIST_ISSUES_FF_FIELDS_PARAM
        | tool_names::SEARCH_ISSUES
        | tool_names::SEARCH_ISSUES_FF_FIELDS_PARAM
        | tool_names::ISSUE_READ
        | tool_names::GET_ISSUE => {
            // Skip per-item labeling for issue_read sub-methods (get_sub_issues,
            // get_labels). Resource-level labels from tool_rules apply.
            let method = dispatched_method(tool_args);
            if tool_name == tool_names::ISSUE_READ && method == method_values::GET_LABELS {
                let (repo_full, secrecy) = repo_full_with_secrecy(tool_args, ctx);
                let (items, items_path) = actual_response
                    .get("labels")
                    .and_then(Value::as_array)
                    .map_or_else(
                        || extract_items_array(&actual_response),
                        |items| (Some(items), "/labels"),
                    );
                let items = items?;
                let labeled_paths = limit_items_with_log(items, tool_name)
                    .iter()
                    .enumerate()
                    .map(|(index, _)| crate::PathLabel {
                        path: make_item_path(items_path, index),
                        labels: repo_default_labels(
                            "label",
                            secrecy.clone(),
                            writer_integrity(&repo_full, ctx),
                        ),
                    })
                    .collect();
                return Some(PathLabelResult {
                    labeled_paths,
                    default_labels: Some(repo_default_labels(
                        "label",
                        secrecy,
                        writer_integrity(&repo_full, ctx),
                    )),
                    items_path: (!items_path.is_empty()).then_some(items_path),
                    items_paths: None,
                });
            } else if skip_issue_read_per_item_labeling(tool_name, method) {
                // Fall through — use resource-level labels
            } else if let Some(repo_item_ctx) = resolve_repo_item_context(
                tool_name,
                tool_args,
                &actual_response,
                tool_names::SEARCH_ISSUES,
                tool_names::LIST_ISSUES,
                ctx,
            ) {
                let mut labeled_paths = Vec::with_capacity(repo_item_ctx.limited_items.len());

                for (i, item) in repo_item_ctx.limited_items.iter().enumerate() {
                    // Extract repo from each item (may differ for search results)
                    let item_repo = extract_repo_from_item(item);
                    let repo_for_labels = if item_repo.is_empty() {
                        &repo_item_ctx.default_repo
                    } else {
                        &item_repo
                    };

                    let item_repo_private = repo_visibility_private_for_repo_id(repo_for_labels)
                        .unwrap_or(repo_item_ctx.default_repo_private);

                    let issue_number = extract_resource_number(item, "issue", repo_for_labels);
                    let integrity = issue_integrity(item, repo_for_labels, item_repo_private, ctx);
                    let path = make_item_path(repo_item_ctx.items_path, i);

                    labeled_paths.push(crate::PathLabel {
                        path,
                        labels: crate::ResourceLabels {
                            description: format!(
                                "{}{}#{}",
                                desc_prefix::ISSUE,
                                repo_for_labels,
                                issue_number
                            ),
                            secrecy: if is_search_issue_variant(tool_name) {
                                repo_visibility_secrecy_for_repo_id(repo_for_labels, ctx).into()
                            } else {
                                repo_item_ctx.default_secrecy_shared.clone()
                            },
                            integrity: integrity.into(),
                        },
                    });
                }

                return Some(repo_item_ctx.to_path_result(labeled_paths, desc_default::ISSUE, ctx));
            }
        }

        tool_names::SEARCH_COMMITS => {
            let (items, items_path) = extract_items_array(&actual_response);
            if is_search_result_wrapper(&actual_response)
                && actual_response.get("total_count").and_then(Value::as_u64) == Some(0)
                && items.as_ref().is_none_or(|items| items.is_empty())
            {
                return None;
            }
            let (_, _, repo_full) = extract_repo_scope_with_query_fallback(tool_args);
            let mut labeled_paths = Vec::new();
            if let Some(items) = items {
                for (index, item) in limit_items_with_log(items, tool_name).iter().enumerate() {
                    let item_repo = extract_repo_from_item(item);
                    let repo = if item_repo.is_empty() {
                        &repo_full
                    } else {
                        &item_repo
                    };
                    labeled_paths.push(crate::PathLabel {
                        path: make_item_path(items_path, index),
                        labels: repo_default_labels(
                            &format!(
                                "commit:{repo}@{}",
                                short_sha(get_str_or(item, field_names::SHA, ""))
                            ),
                            repo_visibility_secrecy_for_repo_id(repo, ctx).into(),
                            if author_denied(extract_author_login(item), ctx) {
                                blocked_integrity(repo, ctx)
                            } else {
                                writer_integrity(repo, ctx)
                            },
                        ),
                    });
                }
            }
            return Some(PathLabelResult {
                labeled_paths,
                default_labels: Some(repo_default_labels(
                    desc_default::COMMIT,
                    repo_visibility_secrecy_for_repo_id(&repo_full, ctx).into(),
                    if ctx.blocked_users.is_empty() {
                        writer_integrity(&repo_full, ctx)
                    } else {
                        blocked_integrity(&repo_full, ctx)
                    },
                )),
                items_path: (!items_path.is_empty()).then_some(items_path),
                items_paths: None,
            });
        }

        // === Commits - label by branch ===
        tool_names::LIST_COMMITS | tool_names::LIST_COMMITS_FF_FIELDS_PARAM => {
            let items = actual_response.as_array();

            if let Some(items) = items {
                // Try tool_args first, fall back to extracting from first item
                let (arg_owner, arg_repo, arg_repo_full) = extract_repo_info(tool_args);
                let sha = get_str_or(tool_args, field_names::SHA, "");
                let default_repo = default_repo_for_items(arg_repo_full, items);
                let default_secrecy: crate::SharedLabels =
                    repo_visibility_secrecy(&arg_owner, &arg_repo, &default_repo, ctx).into();
                let default_repo_private = repo_visibility_private_for_repo_id(&default_repo);
                // Commits on default branch (main/master) get merged-level integrity
                let is_default_branch = is_default_branch_ref(sha);
                let limited_items = limit_items_with_log(items, tool_names::LIST_COMMITS);
                let mut labeled_paths = Vec::with_capacity(limited_items.len());

                for (i, item) in limited_items.iter().enumerate() {
                    // Extract repo from each item
                    let item_repo = extract_repo_from_item(item);
                    let repo_for_labels = if item_repo.is_empty() {
                        &default_repo
                    } else {
                        &item_repo
                    };

                    let commit_sha = get_str_or(item, field_names::SHA, UNKNOWN_LABEL_FALLBACK);
                    let short_sha = short_sha(commit_sha);
                    let item_repo_private = commit_repo_visibility(
                        repo_for_labels,
                        &default_repo,
                        default_repo_private,
                        repo_visibility_private_for_repo_id,
                    );

                    let integrity = commit_integrity_with_visibility(
                        item,
                        repo_for_labels,
                        item_repo_private,
                        is_default_branch,
                        ctx,
                    );

                    labeled_paths.push(crate::PathLabel {
                        path: format!("/{i}"),
                        labels: crate::ResourceLabels {
                            description: format!(
                                "{}{}@{}",
                                desc_prefix::COMMIT,
                                repo_for_labels,
                                short_sha
                            ),
                            secrecy: default_secrecy.clone(),
                            integrity: integrity.into(),
                        },
                    });
                }

                return Some(PathLabelResult {
                    labeled_paths,
                    default_labels: Some(crate::ResourceLabels {
                        description: desc_default::COMMIT.to_string(),
                        secrecy: default_secrecy,
                        integrity: if !ctx.blocked_users.is_empty() {
                            blocked_integrity(&default_repo, ctx)
                        } else if is_default_branch {
                            merged_integrity(&default_repo, ctx)
                        } else if default_repo_private == Some(true) {
                            writer_integrity(&default_repo, ctx)
                        } else {
                            vec![]
                        }
                        .into(),
                    }),
                    items_path: None, // Root array
                    items_paths: None,
                });
            }
        }

        // === File Contents - repo-scoped secrecy ===
        tool_names::GET_FILE_CONTENTS
        | tool_names::GET_FILE_BLAME
        | tool_names::GET_FILE_CONTENTS_FF_FIELDS_PARAM => {
            let arg_repo_full = extract_repo_id(tool_args);
            let (secrecy, file_integrity, _) = apply_tool_labels(
                tool_name,
                tool_args,
                &arg_repo_full,
                vec![],
                vec![],
                String::new(),
                ctx,
            );
            // Convert to SharedLabels (Arc<Vec<_>>) first — O(1) Arc clones in the loop.
            let secrecy_shared: crate::SharedLabels = secrecy.into();
            let file_integrity_shared: crate::SharedLabels = file_integrity.into();

            if let Some(items) = actual_response.as_array() {
                let limited_items = limit_items_with_log(items, tool_names::GET_FILE_CONTENTS);
                let mut labeled_paths = Vec::with_capacity(limited_items.len());

                for (i, _item) in limited_items.iter().enumerate() {
                    labeled_paths.push(crate::PathLabel {
                        path: format!("/{i}"),
                        labels: crate::ResourceLabels {
                            description: format!("file:{arg_repo_full}"),
                            secrecy: secrecy_shared.clone(),
                            integrity: file_integrity_shared.clone(),
                        },
                    });
                }

                return Some(PathLabelResult {
                    labeled_paths,
                    default_labels: Some(crate::ResourceLabels {
                        description: desc_default::FILE_CONTENTS.to_string(),
                        secrecy: secrecy_shared,
                        integrity: file_integrity_shared,
                    }),
                    items_path: None,
                    items_paths: None,
                });
            }
        }

        // === Releases - merged-level integrity ===
        tool_names::LIST_RELEASES | tool_names::LIST_RELEASES_FF_FIELDS_PARAM => {
            let items = actual_response.as_array();

            if let Some(items) = items {
                // Try tool_args first, fall back to extracting from first item
                let (arg_owner, arg_repo, arg_repo_full) = extract_repo_info(tool_args);
                let default_repo = default_repo_for_items(arg_repo_full, items);
                let default_secrecy =
                    repo_visibility_secrecy(&arg_owner, &arg_repo, &default_repo, ctx);
                // Convert to SharedLabels (Arc<Vec<_>>) first — O(1) Arc clones in the loop.
                let default_secrecy_shared: crate::SharedLabels = default_secrecy.into();
                let default_merged_shared: crate::SharedLabels =
                    merged_integrity(&default_repo, ctx).into();

                let limited_items = limit_items_with_log(items, tool_names::LIST_RELEASES);
                let mut labeled_paths = Vec::with_capacity(limited_items.len());

                for (i, item) in limited_items.iter().enumerate() {
                    // Extract repo from each item
                    let item_repo = extract_repo_from_item(item);
                    let repo_for_labels = if item_repo.is_empty() {
                        &default_repo
                    } else {
                        &item_repo
                    };

                    let tag = get_str_or(item, field_names::TAG_NAME, UNKNOWN_LABEL_FALLBACK);
                    let integrity: crate::SharedLabels =
                        release_integrity(item, repo_for_labels, ctx).into();

                    labeled_paths.push(crate::PathLabel {
                        path: format!("/{i}"),
                        labels: crate::ResourceLabels {
                            description: format!(
                                "{}{}@{}",
                                desc_prefix::RELEASE,
                                repo_for_labels,
                                tag
                            ),
                            secrecy: default_secrecy_shared.clone(),
                            integrity,
                        },
                    });
                }

                return Some(PathLabelResult {
                    labeled_paths,
                    default_labels: Some(crate::ResourceLabels {
                        description: desc_default::RELEASE.to_string(),
                        secrecy: default_secrecy_shared,
                        integrity: if ctx.blocked_users.is_empty() {
                            default_merged_shared
                        } else {
                            blocked_integrity(&default_repo, ctx).into()
                        },
                    }),
                    items_path: None, // Root array
                    items_paths: None,
                });
            }
        }

        // === Notifications - private ===
        tool_names::LIST_NOTIFICATIONS => {
            let items = actual_response.as_array();

            if let Some(items) = items {
                let limited_items = limit_items_with_log(items, tool_names::LIST_NOTIFICATIONS);
                let mut labeled_paths = Vec::with_capacity(limited_items.len());
                // Hoist loop-invariant labels: Arc::clone is free.
                let notif_secrecy: crate::SharedLabels = private_user_label().into();
                let empty_integrity: crate::SharedLabels = vec![].into();

                for (i, item) in limited_items.iter().enumerate() {
                    let id = get_str_or(item, field_names::ID, UNKNOWN_LABEL_FALLBACK);

                    labeled_paths.push(crate::PathLabel {
                        path: format!("/{i}"),
                        labels: crate::ResourceLabels {
                            description: format!("{}{}", desc_prefix::NOTIFICATION, id),
                            secrecy: notif_secrecy.clone(),
                            integrity: empty_integrity.clone(),
                        },
                    });
                }

                return Some(PathLabelResult {
                    labeled_paths,
                    default_labels: Some(crate::ResourceLabels {
                        description: desc_default::NOTIFICATION.to_string(),
                        secrecy: notif_secrecy,
                        integrity: empty_integrity,
                    }),
                    items_path: None, // Root array
                    items_paths: None,
                });
            }
        }

        // === Gists - contributor-level ===
        tool_names::LIST_GISTS => {
            let items = actual_response.as_array();

            if let Some(items) = items {
                let limited_items = limit_items_with_log(items, tool_names::LIST_GISTS);
                let mut labeled_paths = Vec::with_capacity(limited_items.len());
                // Hoist loop-invariant labels: Arc::clone is free.
                let gist_integrity: crate::SharedLabels =
                    reader_integrity(scope_names::USER, ctx).into();
                let public_gist_secrecy: crate::SharedLabels = vec![].into();

                for (i, item) in limited_items.iter().enumerate() {
                    let secrecy: crate::SharedLabels = gist_secrecy_for_item(item).into();
                    let id = get_str_or(item, field_names::ID, UNKNOWN_LABEL_FALLBACK);

                    labeled_paths.push(crate::PathLabel {
                        path: format!("/{i}"),
                        labels: crate::ResourceLabels {
                            description: format!("{}{}", desc_prefix::GIST, id),
                            secrecy,
                            integrity: gist_integrity.clone(),
                        },
                    });
                }

                return Some(PathLabelResult {
                    labeled_paths,
                    default_labels: Some(crate::ResourceLabels {
                        description: desc_default::GIST.to_string(),
                        secrecy: public_gist_secrecy,
                        integrity: gist_integrity,
                    }),
                    items_path: None, // Root array
                    items_paths: None,
                });
            }
        }

        // === GitHub Project Items - heterogeneous ISSUE / PULL_REQUEST / DRAFT_ISSUE ===
        // projects_list is the new canonical name (replaces list_project_items)
        tool_names::LIST_PROJECT_ITEMS | tool_names::PROJECTS_LIST => {
            let arg_owner = get_str_or(tool_args, field_names::OWNER, "");
            let (items, items_path) = extract_items_array(&actual_response);

            if let Some(items) = items {
                let limited_items = limit_items_with_log(items, tool_names::LIST_PROJECT_ITEMS);
                let mut labeled_paths = Vec::with_capacity(limited_items.len());

                for (i, item) in limited_items.iter().enumerate() {
                    let item_type = get_str_or(item, field_names::TYPE, "");

                    let (secrecy, integrity) = if matches!(item_type, "ISSUE" | "PULL_REQUEST") {
                        // Issues and PRs carry a `content` sub-object with
                        // `repository_url` (for repo scope) and
                        // `author_association` (for integrity level).
                        let content = item.get("content").unwrap_or(item);
                        let item_repo = extract_repo_from_item(content);
                        let secrecy = if item_repo.is_empty() {
                            // Fail secure: if we cannot determine the repo for this
                            // item, treat it as private within the owner scope rather
                            // than defaulting to public.
                            policy_private_scope_label(arg_owner, "", "", ctx)
                        } else {
                            repo_visibility_secrecy_for_repo_id(&item_repo, ctx)
                        };
                        let association = get_author_association(content);
                        let integrity_scope = if item_repo.is_empty() {
                            arg_owner
                        } else {
                            &item_repo
                        };
                        let integrity =
                            author_association_floor_from_str(integrity_scope, association, ctx);
                        (secrecy, integrity)
                    } else {
                        // DRAFT_ISSUE or unrecognised type: no underlying repo context.
                        // Use org-scoped approved integrity (adding items to a project
                        // requires org membership, regardless of the creator's identity).
                        let integrity = writer_integrity(arg_owner, ctx);
                        (vec![], integrity)
                    };

                    labeled_paths.push(crate::PathLabel {
                        path: make_item_path(items_path, i),
                        labels: crate::ResourceLabels {
                            description: {
                                let type_lower: Cow<'_, str> = match item_type {
                                    "ISSUE" => Cow::Borrowed("issue"),
                                    "PULL_REQUEST" => Cow::Borrowed("pull_request"),
                                    "DRAFT_ISSUE" => Cow::Borrowed("draft_issue"),
                                    other => Cow::Owned(other.to_lowercase()),
                                };
                                format!("project-item:{type_lower}")
                            },
                            secrecy: secrecy.into(),
                            integrity: integrity.into(),
                        },
                    });
                }

                return Some(PathLabelResult {
                    labeled_paths,
                    default_labels: Some(crate::ResourceLabels {
                        description: "project-item".to_string(),
                        secrecy: vec![].into(),
                        integrity: writer_integrity(arg_owner, ctx).into(),
                    }),
                    items_path: (!items_path.is_empty()).then_some(items_path),
                    items_paths: None,
                });
            }
        }

        _ => {}
    }

    // Not a collection or not supported - return None to use resource labels
    None
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::labels::constants::label_constants;
    use serde_json::{json, Value};

    fn ctx() -> PolicyContext {
        PolicyContext::default()
    }

    #[test]
    fn repo_items_path_result_preserves_labels_and_paths() {
        let policy = ctx();
        let repo = "octocat/hello-world";
        for description in [desc_default::PULL_REQUEST, desc_default::ISSUE] {
            for default_repo_private in [false, true] {
                for (items_path, expected_path) in [("", None), ("/items", Some("/items"))] {
                    let repo_item_ctx = RepoItemsContext {
                        limited_items: &[],
                        items_path,
                        default_repo: repo.to_string(),
                        default_secrecy_shared: vec!["private-repo".to_string()].into(),
                        default_repo_private,
                    };
                    let item_labels = repo_default_labels(
                        "item",
                        vec!["item-secrecy".to_string()].into(),
                        reader_integrity(repo, &policy),
                    );
                    let result = repo_item_ctx.to_path_result(
                        vec![crate::PathLabel {
                            path: make_item_path(items_path, 0),
                            labels: item_labels.clone(),
                        }],
                        description,
                        &policy,
                    );

                    assert_eq!(result.labeled_paths.len(), 1);
                    assert_eq!(result.labeled_paths[0].path, format!("{items_path}/0"));
                    assert_eq!(
                        result.labeled_paths[0].labels.description,
                        item_labels.description
                    );
                    assert_eq!(result.labeled_paths[0].labels.secrecy, item_labels.secrecy);
                    assert_eq!(
                        result.labeled_paths[0].labels.integrity,
                        item_labels.integrity
                    );
                    let defaults = result.default_labels.unwrap();
                    assert_eq!(defaults.description, description);
                    assert_eq!(defaults.secrecy, repo_item_ctx.default_secrecy_shared);
                    assert_eq!(
                        defaults.integrity,
                        if default_repo_private {
                            writer_integrity(repo, &policy)
                        } else {
                            none_integrity(repo, &policy)
                        }
                    );
                    assert_eq!(result.items_path, expected_path);
                    assert!(result.items_paths.is_none());
                }
            }
        }
    }

    #[test]
    fn pull_request_artifact_paths_for_root_and_nested_arrays() {
        let args = json!({"owner": "octocat", "repo": "pr-artifacts", "method": "list"});
        for (response, expected) in [
            (json!([{}, {}]), "/1"),
            (json!({"artifacts": [{}, {}]}), "/artifacts/1"),
        ] {
            let result = label_response_paths(
                tool_names::PULL_REQUEST_ARTIFACT_READ,
                &args,
                &response,
                &PolicyContext::default(),
            )
            .unwrap();
            assert_eq!(result.labeled_paths[1].path, expected);
        }
    }

    #[test]
    fn pull_request_artifact_paths_preserve_envelopes_and_deny_blocked_creators() {
        let args = json!({
            "owner": "octocat",
            "repo": "pr-artifacts",
            "pull_number": 42,
            "method": "list"
        });
        let artifact = json!({
            "id": 1,
            "body": "untrusted",
            "creator": {"login": "blocked-user"}
        });
        let response = json!({
            "list": {
                "artifacts": [artifact.clone(), {"id": 2, "body": "missing creator"}],
                "page": 1
            }
        });
        let policy = PolicyContext {
            blocked_users: vec!["blocked-user".to_string()],
            ..Default::default()
        };
        for wrapped in [false, true] {
            let response_value = if wrapped {
                json!({"content": [{"type": "text", "text": response.to_string()}]})
            } else {
                response.clone()
            };
            let result = label_response_paths(
                tool_names::PULL_REQUEST_ARTIFACT_READ,
                &args,
                &response_value,
                &policy,
            )
            .unwrap();

            assert_eq!(result.items_path, None);
            assert_eq!(result.items_paths.as_ref().unwrap()[0], "/list/artifacts");
            assert_eq!(result.labeled_paths[0].path, "/list/artifacts/0");
            assert_eq!(
                result.labeled_paths[0].labels.integrity,
                blocked_integrity("octocat/pr-artifacts", &policy)
            );
            assert_eq!(
                result.labeled_paths[1].labels.integrity,
                blocked_integrity("octocat/pr-artifacts", &policy)
            );
            assert_eq!(
                result.default_labels.as_ref().unwrap().integrity,
                blocked_integrity("octocat/pr-artifacts", &policy)
            );
        }
    }

    #[test]
    fn pull_request_artifact_write_paths_label_nested_results() {
        let policy = ctx();
        for (method, field) in [("upsert", "artifact"), ("delete", "deleted")] {
            let args = json!({
                "owner": "octocat",
                "repo": "pr-artifacts",
                "pull_number": 42,
                "method": method
            });
            let response = json!({
                (field): {
                    "id": 1,
                    "body": "untrusted",
                    "creator": {"login": "maintainer"}
                },
                "message": "result"
            });
            for wrapped in [false, true] {
                let response_value = if wrapped {
                    json!({"content": [{"type": "text", "text": response.to_string()}]})
                } else {
                    response.clone()
                };
                let result = label_response_paths(
                    tool_names::PULL_REQUEST_ARTIFACT_WRITE,
                    &args,
                    &response_value,
                    &policy,
                )
                .unwrap();
                assert_eq!(result.items_path, None, "{method}, wrapped={wrapped}");
                assert!(
                    result.items_paths.unwrap().is_empty(),
                    "{method}, wrapped={wrapped}"
                );
                assert_eq!(result.labeled_paths.len(), 1, "{method}, wrapped={wrapped}");
                assert_eq!(
                    result.labeled_paths[0].path,
                    format!("/{field}"),
                    "{method}, wrapped={wrapped}"
                );
                assert_eq!(
                    result.labeled_paths[0].labels.integrity,
                    none_integrity("octocat/pr-artifacts", &policy),
                    "{method}, wrapped={wrapped}"
                );
            }
        }
    }

    #[test]
    fn graphql_composite_pr_labels_parent_and_nested_authors_independently() {
        let response: Value = serde_json::from_str(include_str!(
            "../../../../../internal/proxy/testdata/graphql_pr_reviews.json"
        ))
        .unwrap();
        let args = json!({"owner": "testorg", "repo": "testrepo"});
        let policy = ctx();
        let result =
            label_response_paths(tool_names::PULL_REQUEST_READ, &args, &response, &policy).unwrap();
        assert!(result.items_path.is_none());
        assert_eq!(
            result.items_paths.unwrap(),
            vec![
                "/data/repository/pullRequest/reviews/nodes",
                "/data/repository/pullRequest/reviewThreads/nodes/0/comments/nodes",
            ]
        );
        let parent = result.labeled_paths.last().unwrap();
        assert_eq!(parent.path, "/data/repository/pullRequest");
        assert_eq!(parent.labels.description, "pr:testorg/testrepo#42");
        assert_eq!(
            parent.labels.integrity,
            writer_integrity("testorg/testrepo", &policy)
        );
        assert_eq!(
            result.labeled_paths[0].labels.integrity,
            reader_integrity("testorg/testrepo", &policy),
        );
        assert_eq!(
            result.labeled_paths[1].labels.integrity,
            writer_integrity("testorg/testrepo", &policy),
        );
        assert_eq!(
            result.default_labels.unwrap().integrity,
            blocked_integrity("testorg/testrepo", &policy),
        );
    }

    #[test]
    fn graphql_composite_pr_accepts_metadata_only_connections() {
        let args = json!({"owner": "testorg", "repo": "testrepo"});
        let response = json!({"data":{"repository":{"pullRequest":{
            "number": 42,
            "authorAssociation": "MEMBER",
            "reviews": {"totalCount": 0},
            "reviewThreads": {"pageInfo": {
                "hasNextPage": false,
                "hasPreviousPage": false,
                "startCursor": null,
                "endCursor": null
            }}
        }}}});

        let result =
            label_response_paths(tool_names::PULL_REQUEST_READ, &args, &response, &ctx()).unwrap();

        assert!(result.items_paths.unwrap().is_empty());
        assert_eq!(
            result.labeled_paths.last().unwrap().labels.integrity,
            writer_integrity("testorg/testrepo", &ctx())
        );
    }

    #[test]
    fn graphql_composite_pr_overflow_defaults_to_blocked_integrity() {
        let args = json!({"owner": "testorg", "repo": "testrepo"});
        let reviews = vec![
            json!({"author": {"login": "member"}, "authorAssociation": "MEMBER"});
            MAX_ITEMS_PER_RESPONSE - 1
        ];
        let comments = json!([{
            "author": {"login": "blocked"},
            "authorAssociation": "MEMBER",
            "replyTo": {"body": "must not survive overflow"}
        }]);
        let response = json!({"data":{"repository":{"pullRequest":{
            "number": 42,
            "authorAssociation": "MEMBER",
            "reviews": {"nodes": reviews},
            "comments": {"nodes": comments}
        }}}});
        let mut policy = ctx();
        policy.blocked_users = vec!["blocked".to_string()];

        let result =
            label_response_paths(tool_names::PULL_REQUEST_READ, &args, &response, &policy).unwrap();

        assert!(!result
            .labeled_paths
            .iter()
            .any(|label| { label.path == "/data/repository/pullRequest/comments/nodes/0" }));
        assert_eq!(
            result.default_labels.unwrap().integrity,
            blocked_integrity("testorg/testrepo", &policy)
        );
    }

    #[test]
    fn graphql_review_author_does_not_fall_back_to_commit_author() {
        let args = json!({"owner": "testorg", "repo": "testrepo"});
        let response = json!({"data":{"repository":{"pullRequest":{
            "number": 42,
            "authorAssociation": "MEMBER",
            "reviews": {"nodes": [{
                "id": "review-1",
                "author": null,
                "authorAssociation": "CONTRIBUTOR",
                "commit": {"author": {"user": {"login": "trusted-bot"}}}
            }]}
        }}}});
        let policy = PolicyContext {
            trusted_bots: vec!["trusted-bot".to_string()],
            ..Default::default()
        };

        let result =
            label_response_paths(tool_names::PULL_REQUEST_READ, &args, &response, &policy).unwrap();

        assert_eq!(
            result.labeled_paths[0].labels.integrity,
            reader_integrity("testorg/testrepo", &policy)
        );
    }

    #[test]
    fn graphql_composite_pr_merged_parent_gets_merged_integrity() {
        let args = json!({"owner": "testorg", "repo": "testrepo"});
        let response = json!({"data":{"repository":{"pullRequest":{
            "number": 42,
            "authorAssociation": "CONTRIBUTOR",
            "merged": true,
            "state": "MERGED",
            "title": "Merged pull request"
        }}}});

        let result =
            label_response_paths(tool_names::PULL_REQUEST_READ, &args, &response, &ctx()).unwrap();

        assert_eq!(
            result.labeled_paths.last().unwrap().labels.integrity,
            merged_integrity("testorg/testrepo", &ctx())
        );
    }

    #[test]
    fn graphql_composite_pr_unknown_connections_fail_closed() {
        let args = json!({"owner": "testorg", "repo": "testrepo"});
        let policy = ctx();
        for connection in [json!({"unexpected": "content"}), json!({"nodes": {}})] {
            let response = json!({"data":{"repository":{"pullRequest":{
                "number": 42, "authorAssociation": "MEMBER", "reviews": connection
            }}}});
            let result =
                label_response_paths(tool_names::PULL_REQUEST_READ, &args, &response, &policy)
                    .unwrap();
            assert_eq!(
                result.labeled_paths.last().unwrap().labels.integrity,
                blocked_integrity("testorg/testrepo", &policy)
            );
        }
    }

    #[test]
    fn security_alert_paths_share_labels_with_defaults() {
        let tool_args = json!({"owner": "octocat", "repo": "hello-world"});
        let ctx = ctx();

        for tool_name in [
            tool_names::LIST_SECRET_SCANNING_ALERTS,
            tool_names::LIST_CODE_SCANNING_ALERTS,
            tool_names::LIST_DEPENDABOT_ALERTS,
        ] {
            for items_path in ["", "/items", "/alerts"] {
                for alerts in [json!([]), json!([{"number": 1}, {"number": 2}])] {
                    let response = match items_path {
                        "/items" => json!({"items": alerts}),
                        "/alerts" => json!({"alerts": alerts}),
                        _ => alerts.clone(),
                    };
                    let result = label_response_paths(tool_name, &tool_args, &response, &ctx)
                        .expect("security alerts should produce path labels");
                    let defaults = result.default_labels.expect("alerts should have defaults");

                    assert_eq!(
                        result.items_path,
                        (!items_path.is_empty()).then_some(items_path)
                    );
                    assert_eq!(result.labeled_paths.len(), alerts.as_array().unwrap().len());
                    assert_eq!(
                        serde_json::to_value(&defaults).unwrap(),
                        json!({
                            "description": "security-alert",
                            "secrecy": policy_private_scope_label(
                                "octocat", "hello-world", "octocat/hello-world", &ctx
                            ),
                            "integrity": if tool_name == tool_names::LIST_CODE_SCANNING_ALERTS {
                                writer_integrity("octocat/hello-world", &ctx)
                            } else {
                                reader_integrity("octocat/hello-world", &ctx)
                            },
                        })
                    );

                    for (index, entry) in result.labeled_paths.iter().enumerate() {
                        assert_eq!(entry.path, format!("{items_path}/{index}"));
                        assert_eq!(
                            entry.labels.description,
                            format!("security-alert:octocat/hello-world#{}", index + 1)
                        );
                        assert_eq!(entry.labels.secrecy, defaults.secrecy);
                        assert_eq!(entry.labels.integrity, defaults.integrity);
                        assert!(std::sync::Arc::ptr_eq(
                            &entry.labels.secrecy.0,
                            &defaults.secrecy.0,
                        ));
                        assert!(std::sync::Arc::ptr_eq(
                            &entry.labels.integrity.0,
                            &defaults.integrity.0,
                        ));
                    }
                }
            }
        }
    }

    fn assert_alias_path_labels_match(
        canonical: &str,
        alias: &str,
        tool_args: &Value,
        response: &Value,
    ) {
        let canonical_result = label_response_paths(canonical, tool_args, response, &ctx())
            .expect("canonical tool should produce path labels");
        let alias_result = label_response_paths(alias, tool_args, response, &ctx())
            .expect("alias tool should produce path labels");

        assert_eq!(alias_result.items_path, canonical_result.items_path);
        assert_eq!(
            alias_result.labeled_paths.len(),
            canonical_result.labeled_paths.len()
        );

        for (alias_item, canonical_item) in alias_result
            .labeled_paths
            .iter()
            .zip(canonical_result.labeled_paths.iter())
        {
            assert_eq!(alias_item.path, canonical_item.path);
            assert_eq!(
                alias_item.labels.description,
                canonical_item.labels.description
            );
            assert_eq!(alias_item.labels.secrecy, canonical_item.labels.secrecy);
            assert_eq!(alias_item.labels.integrity, canonical_item.labels.integrity);
        }

        assert_eq!(
            alias_result
                .default_labels
                .as_ref()
                .map(|labels| &labels.description),
            canonical_result
                .default_labels
                .as_ref()
                .map(|labels| &labels.description)
        );
        assert_eq!(
            alias_result
                .default_labels
                .as_ref()
                .map(|labels| &labels.secrecy),
            canonical_result
                .default_labels
                .as_ref()
                .map(|labels| &labels.secrecy)
        );
        assert_eq!(
            alias_result
                .default_labels
                .as_ref()
                .map(|labels| &labels.integrity),
            canonical_result
                .default_labels
                .as_ref()
                .map(|labels| &labels.integrity)
        );
    }

    #[test]
    fn search_repositories_private_gets_secrecy_public_gets_empty() {
        let tool_args = json!({});
        let response = json!({
            "content": [{
                "type": "text",
                "text": serde_json::to_string(&json!({
                    "items": [
                        {"full_name": "octocat/private-repo", "private": true},
                        {"full_name": "octocat/public-repo", "private": false}
                    ]
                }))
                .expect("response should serialize")
            }]
        });

        let result = label_response_paths("search_repositories", &tool_args, &response, &ctx())
            .expect("should produce path labels");

        assert_eq!(result.labeled_paths.len(), 2);

        let private_entry = &result.labeled_paths[0];
        let public_entry = &result.labeled_paths[1];

        assert!(
            !private_entry.labels.secrecy.is_empty(),
            "private repo should have non-empty secrecy"
        );
        assert!(
            public_entry.labels.secrecy.is_empty(),
            "public repo should have empty secrecy"
        );
    }

    #[test]
    fn list_pull_requests_merged_pr_gets_merged_integrity() {
        let tool_args = json!({"owner": "octocat", "repo": "hello-world"});
        let pr = json!({
            "number": 1,
            "merged_at": "2024-01-01T00:00:00Z",
            "base": {"repo": {"full_name": "octocat/hello-world"}},
            "head": {"repo": {"full_name": "octocat/hello-world"}}
        });
        let response = json!({
            "content": [{
                "type": "text",
                "text": serde_json::to_string(&json!([pr])).expect("response should serialize")
            }]
        });

        let result = label_response_paths("list_pull_requests", &tool_args, &response, &ctx())
            .expect("should produce path labels");
        assert_eq!(result.labeled_paths.len(), 1);

        let entry = &result.labeled_paths[0];
        let merged_label = format!("{}octocat/hello-world", label_constants::MERGED_PREFIX);
        assert!(
            entry.labels.integrity.contains(&merged_label),
            "merged PR should have merged integrity; got {:?}",
            entry.labels.integrity
        );
    }

    #[test]
    fn list_pull_requests_item_secrecy_matches_default_labels() {
        let tool_args = json!({"owner": "octocat", "repo": "hello-world"});
        let response = json!({
            "content": [{
                "type": "text",
                "text": serde_json::to_string(&json!([{
                    "number": 1,
                    "base": {"repo": {"full_name": "octocat/hello-world"}},
                    "head": {"repo": {"full_name": "octocat/hello-world"}}
                }]))
                .expect("response should serialize")
            }]
        });

        let result = label_response_paths("list_pull_requests", &tool_args, &response, &ctx())
            .expect("should produce path labels");
        let default_labels = result
            .default_labels
            .as_ref()
            .expect("default_labels should be present");

        assert_eq!(result.labeled_paths.len(), 1);
        assert_eq!(
            result.labeled_paths[0].labels.secrecy,
            default_labels.secrecy
        );
    }

    #[test]
    fn search_issues_uses_repo_qualifier_from_query_scope() {
        let tool_args = json!({"query": "is:issue repo:octocat/hello-world bug"});
        let response = json!({
            "content": [{
                "type": "text",
                "text": serde_json::to_string(&json!({
                    "items": [{"number": 42}]
                }))
                .expect("response should serialize")
            }]
        });

        let result = label_response_paths("search_issues", &tool_args, &response, &ctx())
            .expect("search_issues should produce path labels");

        assert_eq!(result.labeled_paths.len(), 1);
        assert_eq!(
            result.labeled_paths[0].labels.description,
            "issue:octocat/hello-world#42"
        );
    }

    #[test]
    fn list_issues_item_secrecy_matches_default_labels() {
        let tool_args = json!({"owner": "octocat", "repo": "hello-world"});
        let response = json!({
            "content": [{
                "type": "text",
                "text": serde_json::to_string(&json!([{
                    "number": 42,
                    "repository_url": "https://api.github.com/repos/octocat/hello-world"
                }]))
                .expect("response should serialize")
            }]
        });

        let result = label_response_paths("list_issues", &tool_args, &response, &ctx())
            .expect("should produce path labels");
        let default_labels = result
            .default_labels
            .as_ref()
            .expect("default_labels should be present");

        assert_eq!(result.labeled_paths.len(), 1);
        assert_eq!(
            result.labeled_paths[0].labels.secrecy,
            default_labels.secrecy
        );
    }

    #[test]
    fn list_gists_public_gist_gets_empty_secrecy() {
        let tool_args = json!({});
        let response = json!([
            {"id": "abc123", "public": true},
            {"id": "def456", "public": true}
        ]);

        let result = label_response_paths("list_gists", &tool_args, &response, &ctx())
            .expect("list_gists should produce path labels");

        assert_eq!(result.labeled_paths.len(), 2);
        assert_eq!(result.labeled_paths[0].labels.description, "gist:abc123");
        assert!(
            result.labeled_paths[0].labels.secrecy.is_empty(),
            "public gist should have empty secrecy"
        );
    }

    #[test]
    fn list_gists_private_gist_gets_private_user_label() {
        let tool_args = json!({});
        let response = json!([{"id": "secret1", "public": false}]);

        let result = label_response_paths("list_gists", &tool_args, &response, &ctx())
            .expect("list_gists should produce path labels");

        assert_eq!(result.labeled_paths.len(), 1);
        assert_eq!(
            result.labeled_paths[0].labels.secrecy.as_ref(),
            private_user_label().as_slice(),
            "private gist should carry private_user_label()"
        );
    }

    #[test]
    fn list_notifications_items_get_private_user_secrecy_and_empty_integrity() {
        let tool_args = json!({});
        let response = json!([{"id": "n1"}, {"id": "n2"}]);

        let result = label_response_paths("list_notifications", &tool_args, &response, &ctx())
            .expect("list_notifications should produce path labels");

        assert_eq!(result.labeled_paths.len(), 2);
        assert_eq!(
            result.labeled_paths[0].labels.secrecy.as_ref(),
            private_user_label().as_slice(),
            "notifications should carry private_user secrecy"
        );
        assert!(
            result.labeled_paths[0].labels.integrity.is_empty(),
            "notifications should have empty integrity"
        );
    }

    #[test]
    fn unknown_tool_returns_none() {
        let result = label_response_paths("unknown_tool", &json!({}), &json!({}), &ctx());
        assert!(
            result.is_none(),
            "unknown tool should produce no path labels"
        );
    }

    // === list_commits tests ===
    // The sha field drives is_default_branch → merged-level integrity, which is a
    // security-relevant decision. A regression here (e.g. treating all commits as
    // default-branch) would over-elevate integrity labels. Both tests are self-contained
    // and require no backend mocking.

    #[test]
    fn list_commits_reuses_unknown_default_repo_visibility() {
        assert_eq!(
            commit_repo_visibility("octocat/hello-world", "octocat/hello-world", None, |_| {
                panic!("same-repository visibility should not trigger another lookup")
            }),
            None
        );
        assert_eq!(
            commit_repo_visibility(
                "OCTOCAT/HELLO-WORLD",
                "octocat/hello-world",
                Some(true),
                |_| panic!("same-repository visibility should reuse the cached result")
            ),
            Some(true)
        );
        assert_eq!(
            commit_repo_visibility(
                "octocat/other-repo",
                "octocat/hello-world",
                None,
                |repo_id| {
                    assert_eq!(repo_id, "octocat/other-repo");
                    Some(false)
                }
            ),
            Some(false)
        );
    }

    #[test]
    fn list_commits_default_branch_gets_merged_integrity() {
        let tool_args = json!({"owner": "octocat", "repo": "hello-world", "sha": "main"});
        let commit = json!({
            "sha": "abc1234def5678",
            "commit": {"message": "fix: a bug"},
            "author": {"login": "octocat"},
            "author_association": "OWNER"
        });
        let response = json!({
            "content": [{
                "type": "text",
                "text": serde_json::to_string(&json!([commit])).expect("response should serialize")
            }]
        });

        let result = label_response_paths("list_commits", &tool_args, &response, &ctx())
            .expect("list_commits should produce path labels");

        assert_eq!(result.labeled_paths.len(), 1);
        assert_eq!(result.labeled_paths[0].path, "/0");
        assert!(
            result.items_path.is_none(),
            "list_commits root array should have items_path = None, got {:?}",
            result.items_path
        );

        // Default branch (main) → default_labels integrity must include a merged: label
        let default_integrity = &result
            .default_labels
            .as_ref()
            .expect("default_labels should be set")
            .integrity;
        let merged_label = format!("{}octocat/hello-world", label_constants::MERGED_PREFIX);
        assert!(
            default_integrity.contains(&merged_label),
            "default-branch default_labels should have merged-level integrity; got {default_integrity:?}"
        );
    }

    #[test]
    fn list_commits_feature_branch_public_repo_has_no_merged_integrity() {
        let tool_args =
            json!({"owner": "octocat", "repo": "hello-world", "sha": "feature/my-branch"});
        let commit = json!({
            "sha": "deadbeef12345678",
            "commit": {"message": "wip: in progress"},
            "author_association": "CONTRIBUTOR"
        });
        let response = json!({
            "content": [{
                "type": "text",
                "text": serde_json::to_string(&json!([commit])).expect("response should serialize")
            }]
        });

        let result = label_response_paths("list_commits", &tool_args, &response, &ctx())
            .expect("list_commits should produce path labels");

        assert_eq!(result.labeled_paths.len(), 1);
        assert!(
            result.items_path.is_none(),
            "list_commits root array should have items_path = None"
        );

        // Non-default branch of public repo (is_repo_private returns None → false in
        // test cfg) → default_labels integrity must NOT contain any merged: label.
        let default_integrity = &result
            .default_labels
            .as_ref()
            .expect("default_labels should be set")
            .integrity;
        assert!(
            !default_integrity
                .iter()
                .any(|l| l.starts_with(label_constants::MERGED_PREFIX)),
            "feature-branch commit on public repo should NOT have merged-level integrity; got {default_integrity:?}"
        );
    }

    #[test]
    fn list_project_items_missing_repo_fails_secure_and_forwards_items_path() {
        let tool_args = json!({"owner": "octocat"});
        let response = json!({
            "items": [{
                "type": "ISSUE",
                "content": {
                    "author_association": "CONTRIBUTOR"
                }
            }]
        });

        let result = label_response_paths("list_project_items", &tool_args, &response, &ctx())
            .expect("list_project_items should produce path labels");

        assert_eq!(result.items_path, Some("/items"));
        assert_eq!(result.labeled_paths.len(), 1);

        let entry = &result.labeled_paths[0];
        assert_eq!(entry.path, "/items/0");
        assert_eq!(entry.labels.description, "project-item:issue");
        assert_eq!(
            entry.labels.secrecy,
            policy_private_scope_label("octocat", "", "", &ctx()),
            "missing repo context should fail secure"
        );
        assert_eq!(
            entry.labels.integrity,
            author_association_floor_from_str("octocat", Some("CONTRIBUTOR"), &ctx()),
            "missing repo context should fall back to owner-scoped association integrity"
        );
    }

    #[test]
    fn list_project_items_graphql_author_association_sets_expected_integrity() {
        let tool_args = json!({"owner": "octocat"});
        let response = json!({
            "items": [{
                "type": "ISSUE",
                "content": {
                    "repository_url": "https://api.github.com/repos/octocat/hello-world",
                    "authorAssociation": "MEMBER"
                }
            }]
        });

        let result = label_response_paths("list_project_items", &tool_args, &response, &ctx())
            .expect("list_project_items should produce path labels");

        assert_eq!(result.labeled_paths.len(), 1);
        let entry = &result.labeled_paths[0];
        assert_eq!(entry.path, "/items/0");
        assert_eq!(entry.labels.description, "project-item:issue");
        assert_eq!(
            entry.labels.integrity,
            author_association_floor_from_str("octocat/hello-world", Some("MEMBER"), &ctx()),
            "camelCase GraphQL authorAssociation should drive project item integrity"
        );
    }

    #[test]
    fn list_project_items_draft_issue_gets_writer_integrity_and_empty_secrecy() {
        let tool_args = json!({"owner": "octocat"});
        let response = json!({
            "items": [{
                "type": "DRAFT_ISSUE",
                "title": "todo item"
            }]
        });

        let result = label_response_paths("list_project_items", &tool_args, &response, &ctx())
            .expect("list_project_items should produce path labels");

        assert_eq!(result.labeled_paths.len(), 1);
        let entry = &result.labeled_paths[0];
        assert_eq!(entry.labels.description, "project-item:draft_issue");
        assert!(
            entry.labels.secrecy.is_empty(),
            "draft issue should have empty secrecy"
        );
        assert_eq!(
            entry.labels.integrity,
            writer_integrity("octocat", &ctx()),
            "draft issue should use owner-scoped writer integrity"
        );
    }

    #[test]
    fn list_project_items_unrecognised_type_is_lowercased_in_description() {
        let tool_args = json!({"owner": "octocat"});
        let response = json!({"items": [{"type": "SOME_NEW_TYPE"}]});

        let result = label_response_paths("list_project_items", &tool_args, &response, &ctx())
            .expect("list_project_items should produce path labels");

        assert_eq!(
            result.labeled_paths[0].labels.description,
            "project-item:some_new_type"
        );
    }

    #[test]
    fn get_file_contents_default_branch_gets_merged_integrity() {
        let tool_args = json!({"owner": "octocat", "repo": "hello", "ref": "main"});
        let items = json!([{"name": "README.md", "content": "aGVsbG8="}]);
        let response = json!({
            "content": [{
                "type": "text",
                "text": serde_json::to_string(&items).expect("response should serialize")
            }]
        });

        let result = label_response_paths("get_file_contents", &tool_args, &response, &ctx())
            .expect("get_file_contents should produce path labels");

        assert_eq!(result.labeled_paths.len(), 1);
        assert_eq!(result.labeled_paths[0].path, "/0");

        // Default branch (main) → merged integrity on both the per-item entry and default_labels.
        let merged_label = format!("{}octocat/hello", label_constants::MERGED_PREFIX);
        let item_integrity = &result.labeled_paths[0].labels.integrity;
        assert!(
            item_integrity.contains(&merged_label),
            "default-branch file should have merged integrity; got {item_integrity:?}"
        );
        let default_integrity = &result
            .default_labels
            .as_ref()
            .expect("default_labels should be set")
            .integrity;
        assert!(
            default_integrity.contains(&merged_label),
            "default-branch default_labels should have merged integrity; got {default_integrity:?}"
        );
        // Public repo → empty secrecy
        assert!(
            result.labeled_paths[0].labels.secrecy.is_empty(),
            "public repo file should have empty secrecy"
        );
    }

    #[test]
    fn get_file_contents_non_default_branch_gets_none_integrity() {
        let tool_args = json!({"owner": "octocat", "repo": "hello", "ref": "feature/my-branch"});
        let items = json!([{"name": "src/main.rs", "content": "Zm4gbWFpbigpIHt9"}]);
        let response = json!({
            "content": [{
                "type": "text",
                "text": serde_json::to_string(&items).expect("response should serialize")
            }]
        });

        let result = label_response_paths("get_file_contents", &tool_args, &response, &ctx())
            .expect("get_file_contents should produce path labels");

        assert_eq!(result.labeled_paths.len(), 1);

        // A non-default branch is not evidence of trusted content provenance.
        let item_integrity = &result.labeled_paths[0].labels.integrity;
        assert!(
            !item_integrity
                .iter()
                .any(|l| l.starts_with(label_constants::MERGED_PREFIX)),
            "non-default-branch file should NOT have merged integrity; got {item_integrity:?}"
        );
        assert_eq!(*item_integrity, none_integrity("octocat/hello", &ctx()));
        let default_integrity = &result
            .default_labels
            .as_ref()
            .expect("default_labels should be set")
            .integrity;
        assert_eq!(default_integrity, item_integrity);
        assert!(
            !default_integrity
                .iter()
                .any(|l| l.starts_with(label_constants::MERGED_PREFIX)),
            "non-default-branch default_labels should NOT have merged integrity; got {default_integrity:?}"
        );
    }

    #[test]
    fn list_releases_produces_merged_integrity_per_item() {
        let tool_args = json!({"owner": "octocat", "repo": "hello"});
        let items = json!([
            {"tag_name": "v1.0.0", "name": "First release"},
            {"tag_name": "v1.1.0", "name": "Second release"}
        ]);
        let response = json!({
            "content": [{
                "type": "text",
                "text": serde_json::to_string(&items).expect("response should serialize")
            }]
        });

        let result = label_response_paths("list_releases", &tool_args, &response, &ctx())
            .expect("list_releases should produce path labels");

        assert_eq!(result.labeled_paths.len(), 2);

        // All releases → merged integrity (they represent merged/tagged code).
        let merged_label = format!("{}octocat/hello", label_constants::MERGED_PREFIX);
        for entry in &result.labeled_paths {
            assert!(
                entry.labels.integrity.contains(&merged_label),
                "release entry should have merged integrity; got {:?}",
                entry.labels.integrity
            );
            // Public repo → empty secrecy.
            assert!(
                entry.labels.secrecy.is_empty(),
                "public repo release should have empty secrecy"
            );
        }
        // default_labels should also carry merged integrity.
        let default_integrity = &result
            .default_labels
            .as_ref()
            .expect("default_labels should be set")
            .integrity;
        assert!(
            default_integrity.contains(&merged_label),
            "list_releases default_labels should have merged integrity; got {default_integrity:?}"
        );
    }

    #[test]
    fn list_releases_private_repo_gets_private_secrecy() {
        let repo_id = "octocat/private-repo";
        let _guard = crate::labels::backend::cache_repo_visibility_for_tests(repo_id, true);

        let tool_args = json!({"owner": "octocat", "repo": "private-repo"});
        let items = json!([{"tag_name": "v1.0.0", "name": "Secret release"}]);
        let response = json!({
            "content": [{
                "type": "text",
                "text": serde_json::to_string(&items).expect("response should serialize")
            }]
        });

        let result = label_response_paths("list_releases", &tool_args, &response, &ctx())
            .expect("list_releases should produce path labels");

        assert_eq!(result.labeled_paths.len(), 1);

        let private_label = format!("{}{}", label_constants::PRIVATE_PREFIX, repo_id);
        let merged_label = format!("{}{}", label_constants::MERGED_PREFIX, repo_id);

        for entry in &result.labeled_paths {
            assert!(
                entry.labels.secrecy.contains(&private_label),
                "private repo release should carry private secrecy; got {:?}",
                entry.labels.secrecy
            );
            assert!(
                entry.labels.integrity.contains(&merged_label),
                "release should have merged integrity; got {:?}",
                entry.labels.integrity
            );
        }

        let default_labels = result
            .default_labels
            .as_ref()
            .expect("default_labels should be set");
        assert!(
            default_labels.secrecy.contains(&private_label),
            "default_labels secrecy should be private; got {:?}",
            default_labels.secrecy
        );
    }

    #[test]
    fn projects_list_alias_matches_list_project_items() {
        let tool_args = json!({"owner": "octocat"});
        let response = json!({
            "items": [{
                "type": "PULL_REQUEST",
                "content": {
                    "repository_url": "https://api.github.com/repos/octocat/hello-world",
                    "author_association": "MEMBER"
                }
            }]
        });

        let list_project_items =
            label_response_paths("list_project_items", &tool_args, &response, &ctx())
                .expect("list_project_items should produce path labels");
        let projects_list = label_response_paths("projects_list", &tool_args, &response, &ctx())
            .expect("projects_list should produce path labels");

        assert_eq!(
            list_project_items.items_path, projects_list.items_path,
            "alias should preserve items_path"
        );
        assert_eq!(
            list_project_items.labeled_paths.len(),
            projects_list.labeled_paths.len(),
            "alias should produce the same number of labeled paths"
        );

        let left = &list_project_items.labeled_paths[0];
        let right = &projects_list.labeled_paths[0];
        assert_eq!(left.path, right.path);
        assert_eq!(left.labels.description, right.labels.description);
        assert_eq!(left.labels.secrecy, right.labels.secrecy);
        assert_eq!(left.labels.integrity, right.labels.integrity);
    }

    #[test]
    fn ff_aliases_match_canonical_response_path_labels() {
        let repo_args = json!({"owner": "octocat", "repo": "hello-world"});

        let issues_response = json!({
            "items": [{
                "number": 42,
                "repository_url": "https://api.github.com/repos/octocat/hello-world",
                "author_association": "CONTRIBUTOR"
            }]
        });
        assert_alias_path_labels_match(
            "list_issues",
            tool_names::LIST_ISSUES_FF_FIELDS_PARAM,
            &repo_args,
            &issues_response,
        );

        let search_issues_args = json!({"query": "repo:octocat/hello-world is:issue bug"});
        let search_issues_response = json!({
            "items": [{
                "number": 77,
                "repository_url": "https://api.github.com/repos/octocat/hello-world",
                "author_association": "MEMBER"
            }]
        });
        assert_alias_path_labels_match(
            "search_issues",
            tool_names::SEARCH_ISSUES_FF_FIELDS_PARAM,
            &search_issues_args,
            &search_issues_response,
        );

        let pr_response = json!([{
            "number": 5,
            "base": {"repo": {"full_name": "octocat/hello-world"}},
            "head": {"repo": {"full_name": "octocat/hello-world"}}
        }]);
        assert_alias_path_labels_match(
            "list_pull_requests",
            tool_names::LIST_PULL_REQUESTS_FF_FIELDS_PARAM,
            &repo_args,
            &pr_response,
        );

        let search_pr_args = json!({"query": "repo:octocat/hello-world is:pr fix"});
        let search_pr_response = json!({
            "items": [{
                "number": 6,
                "base": {"repo": {"full_name": "octocat/hello-world"}},
                "head": {"repo": {"full_name": "octocat/hello-world"}}
            }]
        });
        assert_alias_path_labels_match(
            tool_names::SEARCH_PULL_REQUESTS,
            tool_names::SEARCH_PULL_REQUESTS_FF_FIELDS_PARAM,
            &search_pr_args,
            &search_pr_response,
        );

        let commits_response = json!([{
            "sha": "abcdef1234567890",
            "author_association": "CONTRIBUTOR"
        }]);
        assert_alias_path_labels_match(
            "list_commits",
            tool_names::LIST_COMMITS_FF_FIELDS_PARAM,
            &repo_args,
            &commits_response,
        );

        let file_args = json!({"owner": "octocat", "repo": "hello-world", "ref": "main"});
        let files_response = json!([{"name": "README.md"}]);
        assert_alias_path_labels_match(
            "get_file_contents",
            tool_names::GET_FILE_CONTENTS_FF_FIELDS_PARAM,
            &file_args,
            &files_response,
        );

        let releases_response = json!([{"tag_name": "v1.0.0"}]);
        assert_alias_path_labels_match(
            "list_releases",
            tool_names::LIST_RELEASES_FF_FIELDS_PARAM,
            &repo_args,
            &releases_response,
        );
    }

    #[test]
    fn discussion_collections_use_each_item_author_across_rest_and_graphql_shapes() {
        let policy = PolicyContext {
            trusted_users: vec!["dual-listed".to_string()],
            blocked_users: vec!["dual-listed".to_string()],
            ..Default::default()
        };
        let args = json!({"owner": "octocat", "repo": "hello-world"});
        let item = json!({
            "id": "DIC_kw",
            "author": {"login": "dual-listed"},
            "authorAssociation": "OWNER"
        });

        for (tool, response, expected_path) in [
            (tool_names::LIST_DISCUSSIONS, json!([item.clone()]), "/0"),
            (
                tool_names::LIST_DISCUSSIONS,
                json!({"data": {"repository": {"discussions": {"nodes": [item.clone()]}}}}),
                "/data/repository/discussions/nodes/0",
            ),
            (
                tool_names::GET_DISCUSSION_COMMENTS,
                json!([item.clone()]),
                "/0",
            ),
            (
                tool_names::GET_DISCUSSION_COMMENTS,
                json!({"data": {"repository": {"discussion": {"comments": {"nodes": [item.clone()]}}}}}),
                "/data/repository/discussion/comments/nodes/0",
            ),
        ] {
            let result = label_response_paths(tool, &args, &response, &policy)
                .expect("discussion collection should produce path labels");
            assert_eq!(result.labeled_paths.len(), 1, "tool={tool}");
            assert_eq!(result.labeled_paths[0].path, expected_path, "tool={tool}");
            assert_eq!(
                result.labeled_paths[0].labels.integrity,
                blocked_integrity("octocat/hello-world", &policy),
                "blocked-users must win over trusted/OWNER evidence for {tool}"
            );
        }
    }

    #[test]
    fn nested_review_threads_label_each_comment_author() {
        let policy = PolicyContext {
            trusted_bots: vec!["github-actions".to_string()],
            trusted_users: vec!["blocked-owner".to_string()],
            blocked_users: vec!["blocked-owner".to_string()],
            ..Default::default()
        };
        let args = json!({
            "owner": "octocat", "repo": "hello-world", "pullNumber": 1,
            "method": "get_review_comments"
        });
        let response = json!({
            "pageInfo": {"hasNextPage": true, "endCursor": "next"},
            "totalCount": 2,
            "review_threads": [
                {
                    "id": "thread-1", "is_resolved": true, "is_outdated": true,
                    "total_count": 3,
                    "comments": [
                        {"id": 1, "author": "github-actions"},
                        {"id": 2, "author": {"login": "owner"}, "author_association": "OWNER"},
                        {"id": 3, "author": "external", "author_association": "NONE"}
                    ]
                },
                {
                    "id": "thread-2", "is_resolved": false, "is_outdated": false,
                    "comments": [{"id": 4, "author": "blocked-owner", "author_association": "OWNER"}]
                },
                {"id": "empty-thread", "comments": []}
            ]
        });
        for wrapped in [
            response.clone(),
            json!({"content": [{"type": "text", "text": response.to_string()}]}),
            json!({"structuredContent": response}),
        ] {
            let result =
                label_response_paths(tool_names::PULL_REQUEST_READ, &args, &wrapped, &policy)
                    .expect("nested review comments should be labeled");
            assert_eq!(
                result.items_paths,
                Some(vec![
                    "/review_threads/0/comments".to_string(),
                    "/review_threads/1/comments".to_string(),
                    "/review_threads/2/comments".to_string(),
                ])
            );
            assert_eq!(result.labeled_paths.len(), 4);
            for (index, expected) in [
                writer_integrity("octocat/hello-world", &policy),
                writer_integrity("octocat/hello-world", &policy),
                reader_integrity("octocat/hello-world", &policy),
                blocked_integrity("octocat/hello-world", &policy),
            ]
            .iter()
            .enumerate()
            {
                assert_eq!(&result.labeled_paths[index].labels.integrity, expected);
            }
            assert_eq!(result.labeled_paths[0].path, "/review_threads/0/comments/0");
            assert_eq!(result.labeled_paths[2].path, "/review_threads/0/comments/2");
            assert_eq!(result.labeled_paths[3].path, "/review_threads/1/comments/0");
            assert_eq!(
                result.default_labels.unwrap().integrity,
                none_integrity("octocat/hello-world", &policy)
            );
        }
    }

    #[test]
    fn nested_review_threads_keep_global_label_limit() {
        let policy = PolicyContext {
            trusted_bots: vec!["workflow-bot".to_string()],
            ..Default::default()
        };
        let comments = vec![json!({"author": "workflow-bot"}); MAX_ITEMS_PER_RESPONSE];
        let response = json!({"review_threads": [
            {"comments": comments}, {"comments": comments}
        ]});
        let args = json!({
            "owner": "octocat", "repo": "hello-world", "method": "get_review_comments"
        });
        let result = label_response_paths(tool_names::PULL_REQUEST_READ, &args, &response, &policy)
            .expect("nested comments should be labeled");
        assert_eq!(result.labeled_paths.len(), MAX_ITEMS_PER_RESPONSE);
        assert_eq!(
            result.items_paths.unwrap(),
            vec!["/review_threads/0/comments", "/review_threads/1/comments"]
        );
        assert_eq!(
            result.default_labels.unwrap().integrity,
            none_integrity("octocat/hello-world", &policy),
            "comments beyond the limit must still have conservative defaults"
        );
    }

    #[test]
    fn unknown_review_thread_shapes_have_no_path_labels() {
        let args = json!({
            "owner": "octocat", "repo": "hello-world", "pullNumber": 1,
            "method": "get_review_comments"
        });
        for response in [
            json!({"unknown_threads": []}),
            json!({"review_threads": [{"comments": null}]}),
            json!({"review_threads": [{"comments": []}, {"id": "missing-comments"}]}),
        ] {
            assert!(label_response_paths(
                tool_names::PULL_REQUEST_READ,
                &args,
                &response,
                &PolicyContext::default()
            )
            .is_none());
        }
    }

    #[test]
    fn pull_request_subresources_use_item_provenance_or_method_default() {
        let policy = PolicyContext {
            trusted_users: vec!["dual-listed".to_string()],
            blocked_users: vec!["dual-listed".to_string()],
            ..Default::default()
        };
        let repo = "octocat/hello-world";
        let user_item = json!({
            "id": 7,
            "user": {"login": "dual-listed"},
            "author_association": "OWNER"
        });
        let commit_item = json!({
            "sha": "abcdef1234567890",
            "author": {"login": "dual-listed"},
            "author_association": "OWNER"
        });

        for (method, response, expected_path) in [
            (
                "get_comments",
                json!({"data": {"repository": {"pullRequest": {"comments": {"nodes": [user_item.clone()]}}}}}),
                "/data/repository/pullRequest/comments/nodes/0",
            ),
            (
                "get_reviews",
                json!({"data": {"repository": {"pullRequest": {"reviews": {"nodes": [user_item.clone()]}}}}}),
                "/data/repository/pullRequest/reviews/nodes/0",
            ),
            (
                "get_review_comments",
                json!({"review_comments": [user_item.clone()]}),
                "/review_comments/0",
            ),
            ("get_review_comments", json!([user_item.clone()]), "/0"),
            (
                "get_review_comments",
                json!({"structuredContent": {"review_comments": [user_item.clone()]}}),
                "/review_comments/0",
            ),
        ] {
            let args = json!({
                "owner": "octocat",
                "repo": "hello-world",
                "pullNumber": 1,
                "method": method
            });
            let result =
                label_response_paths(tool_names::PULL_REQUEST_READ, &args, &response, &policy)
                    .expect("user-authored PR subresource should be labeled");
            assert_eq!(result.labeled_paths[0].path, expected_path);
            assert_eq!(
                result.labeled_paths[0].labels.integrity,
                blocked_integrity(repo, &policy),
                "method={method}"
            );
        }

        let commit_args = json!({
            "owner": "octocat",
            "repo": "hello-world",
            "pullNumber": 1,
            "method": "get_commits"
        });
        for (response, expected_path) in [
            (json!({"commits": [commit_item.clone()]}), "/commits/0"),
            (
                json!({"data": {"repository": {"pullRequest": {"commits": {"nodes": [{
                    "commit": {
                        "oid": "abcdef1234567890",
                        "author": {"user": {"login": "dual-listed"}}
                    }
                }]}}}}}),
                "/data/repository/pullRequest/commits/nodes/0",
            ),
        ] {
            let commits = label_response_paths(
                tool_names::PULL_REQUEST_READ,
                &commit_args,
                &response,
                &policy,
            )
            .expect("PR commits should be labeled");
            assert_eq!(commits.labeled_paths[0].path, expected_path);
            assert_eq!(
                commits.labeled_paths[0].labels.integrity,
                blocked_integrity(repo, &policy)
            );
        }

        for (method, response) in [
            (
                "get_files",
                json!({"files": [{"filename": "README.md", "patch": "+unsafe"}]}),
            ),
            ("get_diff", json!("diff --git a/README.md b/README.md")),
        ] {
            let args = json!({
                "owner": "octocat",
                "repo": "hello-world",
                "pullNumber": 1,
                "method": method
            });
            let result =
                label_response_paths(tool_names::PULL_REQUEST_READ, &args, &response, &policy)
                    .expect("unresolved parent authors should fail closed with blocked-users");
            assert_eq!(
                result.default_labels.expect("default labels").integrity,
                blocked_integrity(repo, &policy),
                "method={method}"
            );
        }

        for method in ["get_check_runs", "get_status"] {
            let args = json!({
                "owner": "octocat",
                "repo": "hello-world",
                "pullNumber": 1,
                "method": method
            });
            let response = if method == "get_check_runs" {
                json!({"check_runs": [{"id": 9, "status": "completed"}]})
            } else {
                json!({"statuses": [{"id": 9, "state": "success"}]})
            };
            let result =
                label_response_paths(tool_names::PULL_REQUEST_READ, &args, &response, &policy)
                    .expect("maintainer metadata should be labeled");
            assert_eq!(
                result.labeled_paths[0].labels.integrity,
                writer_integrity(repo, &policy),
                "method={method}"
            );
        }
    }

    #[test]
    fn pull_request_subresources_share_integrity_labels() {
        let repo = "octocat/shared-pr-labels";
        let _visibility = super::super::backend::cache_repo_visibility_for_tests(repo, true);
        for policy in [
            ctx(),
            PolicyContext {
                blocked_users: vec!["blocked-user".to_string()],
                ..Default::default()
            },
        ] {
            for (method, key, description) in [
                ("get_files", "files", desc_pull_request::CONTENT),
                ("get_diff", "items", desc_pull_request::CONTENT),
                ("get_check_runs", "check_runs", desc_pull_request::STATUS),
                ("get_status", "statuses", desc_pull_request::STATUS),
            ] {
                let args = json!({
                    "owner": "octocat", "repo": "shared-pr-labels",
                    "pullNumber": 1, "method": method
                });
                let expected = if description == desc_pull_request::STATUS {
                    writer_integrity(repo, &policy)
                } else if policy.blocked_users.is_empty() {
                    none_integrity(repo, &policy)
                } else {
                    blocked_integrity(repo, &policy)
                };
                for (response, items_path, count) in [
                    (json!({key: []}), Some(format!("/{key}")), 0),
                    (
                        json!({key: [{"id": 1}, {"id": 2}]}),
                        Some(format!("/{key}")),
                        2,
                    ),
                    (
                        json!({key: vec![json!({"id": 1}); MAX_ITEMS_PER_RESPONSE + 1]}),
                        Some(format!("/{key}")),
                        MAX_ITEMS_PER_RESPONSE + 1,
                    ),
                    (json!([]), None, 0),
                    (json!([{"id": 1}, {"id": 2}]), None, 2),
                    (json!("diff --git a/README.md b/README.md"), None, 0),
                    (json!({}), None, 0),
                    (Value::Null, None, 0),
                ] {
                    let result = label_response_paths(
                        tool_names::PULL_REQUEST_READ,
                        &args,
                        &response,
                        &policy,
                    )
                    .expect("PR subresource should be labeled");
                    let default = result.default_labels.expect("default labels");
                    assert_eq!(default.description, description);
                    assert_eq!(default.integrity, expected, "method={method}");
                    assert_eq!(result.items_path, items_path.as_deref());
                    assert!(result.items_paths.is_none());
                    assert_eq!(
                        result.labeled_paths.len(),
                        count.min(MAX_ITEMS_PER_RESPONSE)
                    );
                    for (index, item) in result.labeled_paths.iter().enumerate() {
                        assert_eq!(
                            item.path,
                            format!("{}/{index}", items_path.as_deref().unwrap_or(""))
                        );
                        assert_eq!(item.labels.description, default.description);
                        assert_eq!(item.labels.secrecy, default.secrecy);
                        assert_eq!(item.labels.integrity, expected, "method={method}");
                        assert!(std::sync::Arc::ptr_eq(
                            &item.labels.integrity.0,
                            &default.integrity.0,
                        ));
                    }
                }
            }
        }
    }

    #[test]
    fn issue_dispatch_preserves_comment_authors_and_metadata_distinction() {
        let policy = PolicyContext {
            blocked_users: vec!["blocked-user".to_string()],
            ..Default::default()
        };
        let repo = "octocat/hello-world";

        let comment_args = json!({
            "owner": "octocat",
            "repo": "hello-world",
            "issue_number": 1,
            "method": "get_comments"
        });
        let comments = json!({"comments": [{
            "id": 1,
            "user": {"login": "outsider"},
            "author_association": "NONE"
        }]});
        let comment_result =
            label_response_paths(tool_names::ISSUE_READ, &comment_args, &comments, &policy)
                .expect("issue comments should remain item-labeled");
        assert_eq!(
            comment_result.labeled_paths[0].labels.integrity,
            reader_integrity(repo, &policy)
        );

        let sub_issue_args = json!({
            "owner": "octocat",
            "repo": "hello-world",
            "issue_number": 1,
            "method": "get_sub_issues"
        });
        let sub_issues = json!({"data": {"repository": {"issue": {"subIssues": {"nodes": [{
            "number": 2,
            "user": {"login": "blocked-user"},
            "authorAssociation": "OWNER"
        }]}}}}});
        let sub_issue_result = label_response_paths(
            tool_names::ISSUE_READ,
            &sub_issue_args,
            &sub_issues,
            &policy,
        )
        .expect("sub-issues should use their own authors");
        assert_eq!(
            sub_issue_result.labeled_paths[0].labels.integrity,
            blocked_integrity(repo, &policy)
        );

        let label_args = json!({
            "owner": "octocat",
            "repo": "hello-world",
            "issue_number": 1,
            "method": "get_labels"
        });
        let labels = json!({"labels": [{"id": 3, "name": "bug"}]});
        let label_result =
            label_response_paths(tool_names::ISSUE_READ, &label_args, &labels, &policy)
                .expect("label metadata should be labeled");
        assert_eq!(
            label_result.labeled_paths[0].labels.integrity,
            writer_integrity(repo, &policy)
        );
    }
}
