//! GitHub Guard for MCP Gateway - Rust Implementation
//!
//! This guard implements DIFC (Decentralized Information Flow Control) integrity
//! and secrecy labels for GitHub objects, following the github-difc specification.
//!
//! Build with:
//!   cargo build --target wasm32-wasip1 --release
//!
//! The compiled WASM will be at:
//!   target/wasm32-wasip1/release/github_guard.wasm

mod labels;
mod tools;

use labels::backend::BACKEND_BUFFER_TOO_SMALL;
use labels::constants::field_names;
use labels::constants::policy_integrity;
use labels::constants::scope_names;
use labels::constants::tool_names;
use labels::constants::ORG_FIELD_ALIASES;
use labels::helpers::governance_target_scope;
use labels::{
    blocked_integrity, extract_repo_id, extract_repo_info_from_search_query,
    get_first_non_empty_field, get_str_or, MinIntegrity, PolicyContext, PolicyScopeEntry,
    ScopeKind,
};
use serde::{Deserialize, Serialize, Serializer};
use serde_json::Value;
use std::alloc::{alloc as std_alloc, dealloc as std_dealloc, Layout};
use std::borrow::Cow;
use std::collections::HashSet;
use std::ops::Deref;
use std::slice;
use std::sync::{Arc, Mutex};

const POLICY_SCOPE_ALL: &str = "all";
const POLICY_SCOPE_PUBLIC: &str = "public";
const DIFC_MODE: &str = "filter";

/// Global policy context for WASM runtime entry points.
///
/// `label_agent` stores the parsed policy here; `label_resource` and
/// `label_response` read it. This is safe because WASM is single-threaded.
/// All internal functions take `&PolicyContext` explicitly so that tests
/// can construct their own context without touching this global.
static RUNTIME_POLICY_CONTEXT: Mutex<Option<Arc<PolicyContext>>> = Mutex::new(None);

fn get_runtime_policy_context() -> Arc<PolicyContext> {
    RUNTIME_POLICY_CONTEXT
        .lock()
        .ok()
        .and_then(|guard| guard.clone())
        .unwrap_or_default()
}

fn set_runtime_policy_context(ctx: PolicyContext) {
    if let Ok(mut guard) = RUNTIME_POLICY_CONTEXT.lock() {
        *guard = Some(Arc::new(ctx));
    }
}

// ============================================================================
// Host Imports
// ============================================================================

#[cfg(not(test))]
#[link(wasm_import_module = "env")]
extern "C" {
    /// Call the backend MCP server
    fn call_backend(
        tool_name_ptr: u32,
        tool_name_len: u32,
        args_ptr: u32,
        args_len: u32,
        result_ptr: u32,
        result_size: u32,
    ) -> i32;

    /// Log a message to the gateway
    /// Levels: 0=debug, 1=info, 2=warn, 3=error
    fn host_log(level: u32, msg_ptr: u32, msg_len: u32);
}

#[cfg(test)]
/// Test stub for call_backend - returns -1 since host backend is unavailable during testing
unsafe extern "C" fn call_backend(
    _tool_name_ptr: u32,
    _tool_name_len: u32,
    _args_ptr: u32,
    _args_len: u32,
    _result_ptr: u32,
    _result_size: u32,
) -> i32 {
    const TEST_STUB_ERROR: i32 = -1;
    TEST_STUB_ERROR // Backend unavailable in test environment
}

#[cfg(test)]
/// Test stub for host_log - no-op in tests
unsafe extern "C" fn host_log(_level: u32, _msg_ptr: u32, _msg_len: u32) {
    // No-op in tests
}

// ============================================================================
// Backend Callback Helper
// ============================================================================

/// Call a backend tool and return the result
/// This is a helper wrapper around call_backend with logging
pub fn invoke_backend(
    tool_name: &str,
    args_json: &str,
    result_buffer: &mut [u8],
) -> Result<usize, i32> {
    log_info(&format!(">>> call_backend: tool={tool_name}"));
    log_debug(&format!("    args={args_json}"));

    let tool_bytes = tool_name.as_bytes();
    let args_bytes = args_json.as_bytes();

    // SAFETY: The input slices and exclusive result buffer remain valid during the
    // synchronous host call, which reads the inputs and writes within result_size.
    let result = unsafe {
        call_backend(
            tool_bytes.as_ptr() as u32,
            tool_bytes.len() as u32,
            args_bytes.as_ptr() as u32,
            args_bytes.len() as u32,
            result_buffer.as_mut_ptr() as u32,
            result_buffer.len() as u32,
        )
    };

    if result < 0 {
        if result == BACKEND_BUFFER_TOO_SMALL {
            log_warn("<<< call_backend buffer too small; caller should retry with a larger buffer");
        } else {
            log_error(&format!("<<< call_backend FAILED with code {result}"));
        }
        Err(result)
    } else {
        log_info(&format!("<<< call_backend returned {result} bytes"));
        Ok(result as usize)
    }
}

// ============================================================================
// Logging Helpers
// ============================================================================

/// Log levels matching the gateway's expectations
#[repr(u32)]
enum LogLevel {
    Debug = 0,
    Info = 1,
    Warn = 2,
    Error = 3,
}

/// Send a log message to the gateway
fn log(level: LogLevel, msg: &str) {
    if msg.is_empty() {
        return;
    }
    let bytes = msg.as_bytes();
    // SAFETY: The host reads the valid message slice synchronously without retaining it.
    unsafe {
        host_log(level as u32, bytes.as_ptr() as u32, bytes.len() as u32);
    }
}

fn log_debug(msg: &str) {
    log(LogLevel::Debug, msg);
}

fn log_info(msg: &str) {
    log(LogLevel::Info, msg);
}

fn log_warn(msg: &str) {
    log(LogLevel::Warn, msg);
}

fn log_error(msg: &str) {
    log(LogLevel::Error, msg);
}

/// Read input bytes supplied by the WASM host, treating null or zero-length input as empty.
///
/// # Safety
/// For non-null, non-empty input, the host must supply a readable range within one
/// allocation in WASM linear memory, no longer than `isize::MAX` bytes. The buffer
/// must remain valid and unmodified for the lifetime of the returned slice.
unsafe fn read_input<'a>(input_ptr: u32, input_len: u32) -> &'a [u8] {
    if input_ptr == 0 || input_len == 0 {
        return &[];
    }
    // SAFETY: The caller guarantees a valid, immutable buffer; u8 has alignment 1.
    unsafe { slice::from_raw_parts(input_ptr as *const u8, input_len as usize) }
}

/// Copy `bytes` into the WASM linear-memory output buffer.
///
/// # Safety
/// `output_ptr` must be non-null and point to at least `bytes.len()` exclusively
/// writable bytes within one allocation in WASM linear memory, disjoint from `bytes`.
/// The caller must have already verified `bytes.len() <= output_size`.
unsafe fn write_bytes_to_output(output_ptr: u32, bytes: &[u8]) {
    // SAFETY: The caller guarantees a valid, exclusive output buffer; u8 has alignment 1.
    let dest = unsafe { slice::from_raw_parts_mut(output_ptr as *mut u8, bytes.len()) };
    dest.copy_from_slice(bytes);
}

/// Host ABI hard-failure return for the i32-returning label exports.
const FFI_ERROR: i32 = -1;

/// Write pre-serialized JSON to the output buffer.
/// Returns the number of bytes written on success, or -1 if the buffer is too small
/// or if the length cannot be safely represented in the WASM ABI types.
fn try_write_json_output(
    output_json: &str,
    output_ptr: u32,
    output_size: u32,
    fn_name: &str,
) -> i32 {
    let Ok(len) = u32::try_from(output_json.len()) else {
        log_error(&format!(
            "    FAILED: output too large ({} bytes)",
            output_json.len()
        ));
        return FFI_ERROR;
    };
    if len > output_size {
        log_error(&format!(
            "    FAILED: output buffer too small ({len} > {output_size})"
        ));
        return FFI_ERROR;
    }
    // SAFETY: The host supplies the separate writable output allocation, and the
    // size check above ensures the serialized bytes fit within it.
    unsafe { write_bytes_to_output(output_ptr, output_json.as_bytes()) };
    log_info(&format!("<<< {fn_name} returning {len} bytes"));
    match i32::try_from(len) {
        Ok(n) => n,
        Err(_) => {
            log_error(&format!("    FAILED: byte count {len} overflows i32"));
            FFI_ERROR
        }
    }
}

fn serialize_and_write<T: Serialize>(
    output: &T,
    output_ptr: u32,
    output_size: u32,
    fn_name: &str,
    on_error: i32,
) -> i32 {
    let output_json = match serde_json::to_string(output) {
        Ok(json) => json,
        Err(e) => {
            log_error(&format!("    FAILED to serialize {fn_name} output: {e}"));
            if on_error == 0 {
                log_info("<<< label_response returning 0 (serialize error)");
            }
            return on_error;
        }
    };

    log_info(&format!("    {fn_name} output_bytes={}", output_json.len()));
    let n = try_write_json_output(&output_json, output_ptr, output_size, fn_name);
    if n < 0 {
        if on_error == 0 {
            log_info("<<< label_response returning 0 (output write failed)");
        }
        on_error
    } else {
        n
    }
}

// ============================================================================
// Input/Output Types
// ============================================================================

/// Input structure for label_resource
#[derive(Debug, Deserialize)]
struct LabelResourceInput {
    tool_name: String,
    #[serde(default)]
    tool_args: Value,
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct SharedLabels(Arc<Vec<String>>);

impl Serialize for SharedLabels {
    fn serialize<S>(&self, serializer: S) -> Result<S::Ok, S::Error>
    where
        S: Serializer,
    {
        self.0.serialize(serializer)
    }
}

impl From<Vec<String>> for SharedLabels {
    fn from(labels: Vec<String>) -> Self {
        Self(Arc::new(labels))
    }
}

impl Deref for SharedLabels {
    type Target = [String];

    fn deref(&self) -> &Self::Target {
        self.0.as_slice()
    }
}

impl PartialEq<Vec<String>> for SharedLabels {
    fn eq(&self, other: &Vec<String>) -> bool {
        self.0.as_ref() == other
    }
}

impl PartialEq<SharedLabels> for Vec<String> {
    fn eq(&self, other: &SharedLabels) -> bool {
        self == other.0.as_ref()
    }
}

/// Resource labels following DIFC spec
#[derive(Debug, Serialize, Clone, Default)]
pub struct ResourceLabels {
    pub description: String,
    pub secrecy: SharedLabels,
    pub integrity: SharedLabels,
}

/// Output structure for label_resource
#[derive(Debug, Serialize)]
struct LabelResourceOutput {
    resource: ResourceLabels,
    operation: &'static str,
}

/// Input structure for label_response
/// The gateway passes: {"tool_name": "...", "tool_result": `<response data>`}
#[derive(Debug, Deserialize)]
struct LabelResponseInput {
    tool_name: String,
    #[serde(default)]
    tool_args: Value,
    #[serde(default)]
    tool_result: Value, // Gateway uses "tool_result" not "response"
}

/// Path-based label for response items (RFC 6901 JSON Pointer)
/// This is the preferred format for collections - no data copying required
#[derive(Debug, Serialize)]
pub struct PathLabel {
    pub path: String,
    pub labels: ResourceLabels,
}

/// Output structure for path-based labeling (preferred for collections)
/// Gateway auto-detects this format via "labeled_paths" key
#[derive(Debug, Serialize)]
struct PathLabeledOutput {
    labeled_paths: Vec<PathLabel>,
    #[serde(skip_serializing_if = "Option::is_none")]
    default_labels: Option<ResourceLabels>,
    #[serde(skip_serializing_if = "Option::is_none")]
    items_path: Option<&'static str>,
    #[serde(skip_serializing_if = "Option::is_none")]
    items_paths: Option<Vec<String>>,
}

/// Labeled item for legacy response format (used for singletons)
#[derive(Debug, Serialize)]
struct LabeledItem {
    data: Value,
    labels: ResourceLabels,
}

impl LabeledItem {
    fn from_result(
        input: &LabelResponseInput,
        description: String,
        secrecy: Vec<String>,
        integrity: Vec<String>,
    ) -> Self {
        Self {
            data: input.tool_result.clone(),
            labels: ResourceLabels {
                description,
                secrecy: secrecy.into(),
                integrity: integrity.into(),
            },
        }
    }
}

/// Output structure for label_response using legacy format
/// Used for singleton responses where copying is acceptable
#[derive(Debug, Serialize)]
struct LabelResponseOutput {
    items: Vec<LabeledItem>,
}

enum FallbackAction {
    ContinueProcessing,
    SkipLabeling,
}

/// Applies metadata/singleton fallback labeling when no fine-grained items exist.
/// Returns [`FallbackAction::SkipLabeling`] when the caller should return `0`
/// and use coarse resource labels, or [`FallbackAction::ContinueProcessing`]
/// when normal output generation should continue.
fn apply_singleton_fallback_if_needed(
    input: &LabelResponseInput,
    ctx: &PolicyContext,
    labeled_items: &mut Vec<LabeledItem>,
) -> FallbackAction {
    if !labeled_items.is_empty() {
        return FallbackAction::ContinueProcessing;
    }

    // Apply conservative resource labels to the entire response.
    // This preserves the backend shape and avoids metadata integrity promotion.
    if matches!(
        input.tool_name.as_str(),
        tool_names::LIST_REPOSITORY_SECURITY_ADVISORIES
            | tool_names::LIST_ORG_REPOSITORY_SECURITY_ADVISORIES
            | tool_names::LIST_GLOBAL_SECURITY_ADVISORIES
            | tool_names::GET_GLOBAL_SECURITY_ADVISORY
            | tool_names::LIST_CODE_QUALITY_FINDINGS
            | tool_names::LIST_AUTOMATION_GROUPS
            | tool_names::GET_AUTOMATION_GROUP
            | tool_names::GET_COPILOT_TASK_STATUS
    ) {
        return FallbackAction::SkipLabeling;
    }

    // Extract repo info from tool args (same logic as label_resource)
    let repo_id = extract_repo_id(&input.tool_args);
    let baseline_scope = infer_scope_for_baseline(&input.tool_name, &input.tool_args, &repo_id);

    // Server-generated metadata (pagination errors, empty search results) contains
    // no repository data — pass through with approved integrity so the agent can
    // see instructional messages and empty-result confirmations.
    let actual_response = labels::extract_mcp_response(&input.tool_result);

    if matches!(
        input.tool_name.as_str(),
        tool_names::UPDATE_CODE_SCANNING_ALERT
            | tool_names::UPDATE_DEPENDABOT_ALERT
            | tool_names::UPDATE_SECRET_SCANNING_ALERT
    ) {
        let (owner, repo) = repo_id.split_once('/').unwrap_or(("", ""));
        let secrecy = labels::policy_private_scope_label(owner, repo, &repo_id, ctx);
        let integrity = if input.tool_name == tool_names::UPDATE_CODE_SCANNING_ALERT {
            labels::writer_integrity(&repo_id, ctx)
        } else {
            labels::reader_integrity(&repo_id, ctx)
        };
        let number = labels::extract_resource_number(&actual_response, "alert", &repo_id);
        labeled_items.push(LabeledItem::from_result(
            input,
            format!("security-alert:{repo_id}#{number}"),
            secrecy,
            integrity,
        ));
        return FallbackAction::ContinueProcessing;
    }

    // Log bytes are content even when their shape resembles a server message
    // or an empty search result; the wrapper does not establish endorsement.
    let is_server_metadata = input.tool_name != labels::constants::tool_names::GET_JOB_LOGS
        && (labels::is_mcp_text_wrapper(&actual_response)
            || (labels::is_search_result_wrapper(&actual_response)
                && labels::search_result_total_count(&actual_response) == Some(0)));

    if is_server_metadata {
        let scope = if baseline_scope.is_empty() {
            scope_names::GITHUB
        } else {
            &baseline_scope
        };
        let (secrecy, _, _) = labels::apply_tool_labels(
            &input.tool_name,
            &input.tool_args,
            &repo_id,
            vec![],
            vec![],
            String::new(),
            ctx,
        );
        // Use writer_integrity which goes through normalize_scope to match
        // the policy scope token (e.g., "github" for owner-scoped policies).
        let integrity = labels::writer_integrity(scope, ctx);
        let desc = format!("metadata:{}", input.tool_name);

        log_info(&format!(
            "    server metadata (text message or empty search), integrity={integrity:?}"
        ));

        labeled_items.push(LabeledItem::from_result(input, desc, secrecy, integrity));
        return FallbackAction::ContinueProcessing;
    }

    if actual_response.is_array() {
        log_info("    no fine-grained items for top-level array response, skipping fallback label");
        return FallbackAction::SkipLabeling;
    }

    log_info("    no fine-grained items, creating fallback single-item label");

    // Use apply_tool_labels to get proper labels for this tool
    let desc = format!("resource:{}", input.tool_name);
    let (secrecy, integrity, final_desc) = labels::apply_tool_labels(
        &input.tool_name,
        &input.tool_args,
        &repo_id,
        vec![], // default secrecy
        vec![], // default integrity
        desc,
        ctx,
    );

    let integrity = labels::ensure_integrity_baseline(&baseline_scope, &integrity, ctx);

    log_info(&format!(
        "    fallback labels: secrecy={secrecy:?}, integrity={integrity:?}"
    ));

    labeled_items.push(LabeledItem::from_result(
        input, final_desc, secrecy, integrity,
    ));

    FallbackAction::ContinueProcessing
}

fn infer_scope_for_baseline<'a>(
    tool_name: &str,
    tool_args: &Value,
    repo_id: &'a str,
) -> Cow<'a, str> {
    match tool_name {
        tool_names::GET_COPILOT_TASK_STATUS
        | tool_names::DISMISS_NOTIFICATION
        | tool_names::MARK_ALL_NOTIFICATIONS_READ
        | tool_names::MANAGE_NOTIFICATION_SUBSCRIPTION
        | tool_names::MANAGE_REPOSITORY_NOTIFICATION_SUBSCRIPTION
        | tool_names::STAR_REPOSITORY
        | tool_names::UNSTAR_REPOSITORY
        | tool_names::CREATE_CODESPACE
        | tool_names::UPDATE_CODESPACE
        | tool_names::DELETE_CODESPACE
        | tool_names::STOP_CODESPACE => Cow::Borrowed(scope_names::USER),
        tool_names::CREATE_REPOSITORY | tool_names::FORK_REPOSITORY => {
            Cow::Borrowed(scope_names::GITHUB)
        }
        tool_names::LIST_ORG_REPOSITORY_SECURITY_ADVISORIES => {
            let org = get_first_non_empty_field(tool_args, ORG_FIELD_ALIASES);
            if org.is_empty() {
                Cow::Borrowed(repo_id)
            } else {
                Cow::Owned(org.to_ascii_lowercase())
            }
        }
        tool_names::SET_SECRET
        | tool_names::DELETE_SECRET
        | tool_names::SET_VARIABLE
        | tool_names::DELETE_VARIABLE
        | tool_names::GITHUB_API_WRITE => {
            if !repo_id.is_empty() {
                return Cow::Borrowed(repo_id);
            }
            let org = get_first_non_empty_field(tool_args, ORG_FIELD_ALIASES);
            if !org.is_empty() {
                Cow::Owned(org.to_string())
            } else {
                let owner = get_str_or(tool_args, field_names::OWNER, "");
                let repo = get_str_or(tool_args, field_names::REPO, "");
                if !owner.is_empty() && repo.is_empty() {
                    Cow::Owned(owner.to_string())
                } else if matches!(
                    tool_name,
                    tool_names::SET_SECRET | tool_names::DELETE_SECRET
                ) {
                    Cow::Borrowed(scope_names::USER)
                } else {
                    Cow::Borrowed("")
                }
            }
        }
        tool_names::REPOSITORY_RULESET_READ
        | tool_names::CUSTOM_PROPERTIES_READ
        | tool_names::CUSTOM_PROPERTIES_WRITE
        | tool_names::CREATE_REPOSITORY_RULESET => {
            let scope = governance_target_scope(tool_args);
            if scope.is_empty() {
                Cow::Borrowed(repo_id)
            } else {
                Cow::Owned(scope.to_string())
            }
        }
        tool_names::SEARCH_CODE
        | tool_names::SEARCH_CODE_FF_FIELDS_PARAM
        | tool_names::SEARCH_ISSUES
        | tool_names::SEARCH_ISSUES_FF_FIELDS_PARAM
        | tool_names::SEARCH_PULL_REQUESTS
        | tool_names::SEARCH_PULL_REQUESTS_FF_FIELDS_PARAM
        | tool_names::SEARCH_COMMITS => {
            if !repo_id.is_empty() {
                return Cow::Borrowed(repo_id);
            }
            let query = tool_args
                .get("query")
                .and_then(|v| v.as_str())
                .unwrap_or("");
            let (_, _, repo_from_query) = extract_repo_info_from_search_query(query);
            Cow::Owned(repo_from_query)
        }
        _ if !repo_id.is_empty() => Cow::Borrowed(repo_id),
        _ => Cow::Borrowed(""),
    }
}

fn build_label_resource_output(
    input: &LabelResourceInput,
    ctx: &PolicyContext,
) -> LabelResourceOutput {
    // Extract owner/repo for scoped tags
    let repo_id = extract_repo_id(&input.tool_args);

    // Build initial labels
    let desc = format!("resource:{}", input.tool_name);
    let secrecy: Vec<String> = vec![];
    let mut integrity: Vec<String> = vec![];
    let mut operation = "read";

    // Classify operation with scoped integrity tags
    if tools::is_write_operation(&input.tool_name) {
        operation = "write";
        if !repo_id.is_empty() {
            integrity = if tools::is_merge_operation(&input.tool_name)
                || tools::is_delete_operation(&input.tool_name)
            {
                labels::writer_integrity(&repo_id, ctx)
            } else {
                labels::reader_integrity(&repo_id, ctx)
            };
        }
    }

    if tools::is_read_write_operation(&input.tool_name) {
        operation = "read-write";
        // Writer-level baseline
        if !repo_id.is_empty() {
            integrity = labels::writer_integrity(&repo_id, ctx);
        }
    }

    // Apply tool-specific labels
    let (final_secrecy, final_integrity, final_desc) = labels::apply_tool_labels(
        &input.tool_name,
        &input.tool_args,
        &repo_id,
        secrecy,
        integrity,
        desc,
        ctx,
    );

    let baseline_scope = infer_scope_for_baseline(&input.tool_name, &input.tool_args, &repo_id);
    let baseline_scope = if input.tool_name == tool_names::LIST_ORG_REPOSITORY_SECURITY_ADVISORIES
        && !get_first_non_empty_field(&input.tool_args, ORG_FIELD_ALIASES).is_empty()
    {
        labels::org_advisory_integrity_scope(&baseline_scope, ctx)
    } else {
        Cow::Borrowed(baseline_scope.as_ref())
    };
    let final_integrity = labels::ensure_integrity_baseline(&baseline_scope, &final_integrity, ctx);

    // Blocked tools and generic API writes: override integrity to blocked_integrity so the
    // DIFC evaluator always denies them.  This must happen after ensure_integrity_baseline
    // because that helper would otherwise raise blocked-level tags to none-level.
    let final_integrity = if tools::is_blocked_tool(&input.tool_name)
        || input.tool_name == tool_names::GITHUB_API_WRITE
    {
        log_info(&format!(
            "    tool '{}' is unconditionally blocked — overriding integrity to blocked",
            input.tool_name
        ));
        let scope = if repo_id.is_empty() {
            scope_names::GLOBAL
        } else {
            &repo_id
        };
        blocked_integrity(scope, ctx)
    } else {
        final_integrity
    };

    // Log computed labels
    log_info(&format!("    desc={final_desc}"));
    if final_secrecy.is_empty() {
        log_info("    secrecy=[] (public)");
    } else {
        log_info(&format!("    secrecy={final_secrecy:?}"));
    }
    if final_integrity.is_empty() {
        log_info("    integrity=[] (untrusted)");
    } else {
        log_info(&format!("    integrity={final_integrity:?}"));
    }
    log_info(&format!("    operation={operation}"));

    LabelResourceOutput {
        resource: ResourceLabels {
            description: final_desc,
            secrecy: final_secrecy.into(),
            integrity: final_integrity.into(),
        },
        operation,
    }
}

#[derive(Debug, Deserialize)]
struct LabelAgentInput {
    #[serde(rename = "allow-only")]
    allow_only: AllowOnlyPolicy,
    #[serde(rename = "trusted-bots", default)]
    trusted_bots: Vec<String>,
}

#[derive(Debug, Deserialize)]
struct AllowOnlyPolicy {
    #[serde(rename = "repos")]
    scope: ReposValue,
    #[serde(rename = "min-integrity")]
    min_integrity: String,
    #[serde(rename = "blocked-users", default)]
    blocked_users: Vec<String>,
    #[serde(rename = "refusal-labels", default)]
    refusal_labels: Vec<String>,
    #[serde(rename = "approval-labels", default)]
    approval_labels: Vec<String>,
    #[serde(rename = "trusted-users", default)]
    trusted_users: Vec<String>,
    #[serde(rename = "endorsement-reactions", default)]
    endorsement_reactions: Vec<String>,
    #[serde(rename = "disapproval-reactions", default)]
    disapproval_reactions: Vec<String>,
    #[serde(rename = "disapproval-integrity", default)]
    disapproval_integrity: String,
    #[serde(rename = "endorser-min-integrity", default)]
    endorser_min_integrity: String,
    #[serde(rename = "promotion-label", default)]
    promotion_label: String,
    #[serde(rename = "demotion-label", default)]
    demotion_label: String,
}

#[derive(Debug, Deserialize)]
#[serde(untagged)]
enum ReposValue {
    Named(String),
    ScopedList(Vec<String>),
}

#[derive(Debug, Serialize)]
struct LabelAgentOutput {
    agent: AgentLabels,
    difc_mode: &'static str,
    normalized_policy: NormalizedPolicy,
}

#[derive(Debug, Serialize)]
struct AgentLabels {
    secrecy: Vec<String>,
    integrity: Vec<String>,
}

#[derive(Debug, Serialize)]
struct NormalizedPolicy {
    scope_kind: &'static str,
    #[serde(rename = "min-integrity")]
    min_integrity: &'static str,
}

// ============================================================================
// Exported Functions
// ============================================================================

fn parse_scoped_entry(entry: &str) -> Result<(ScopeKind, Option<String>, Option<String>), String> {
    if entry.trim().is_empty() {
        return Err("AllowOnly.repos scoped entry must be non-empty".to_string());
    }

    let (owner, repo_part) = entry
        .split_once('/')
        .ok_or_else(|| "AllowOnly.repos entries must include '/'".to_string())?;

    if owner.is_empty() {
        return Err("AllowOnly.repos owner segment must be non-empty".to_string());
    }

    if repo_part.contains('/') {
        return Err("AllowOnly.repos repo segment must not include '/'".to_string());
    }

    if repo_part == "*" {
        return Ok((ScopeKind::Owner, Some(owner.to_string()), None));
    }

    let star_count = repo_part.matches('*').count();
    if star_count > 1 || (star_count == 1 && !repo_part.ends_with('*')) {
        return Err(
            "AllowOnly.repos wildcard '*' must appear once and only at the end".to_string(),
        );
    }

    if repo_part.ends_with('*') {
        // Invariant: star_count == 1 (checked above) and repo_part != "*" (caught above),
        // so there is at least one non-'*' character before the trailing '*' — prefix is
        // always non-empty here.
        let prefix = repo_part.trim_end_matches('*');
        return Ok((
            ScopeKind::RepoPrefix,
            Some(owner.to_string()),
            Some(prefix.to_string()),
        ));
    }

    Ok((
        ScopeKind::Repo,
        Some(owner.to_string()),
        Some(repo_part.to_string()),
    ))
}

fn parse_scope(scope: ReposValue) -> Result<Vec<PolicyScopeEntry>, String> {
    let mut entries = vec![];

    match scope {
        ReposValue::Named(value) => {
            let scope_kind = if value == POLICY_SCOPE_ALL {
                ScopeKind::All
            } else if value == POLICY_SCOPE_PUBLIC {
                ScopeKind::Public
            } else {
                return Err("AllowOnly.repos string must be one of all|public".to_string());
            };

            entries.push(PolicyScopeEntry {
                scope_kind,
                scope_owner: None,
                scope_repo: None,
                scope_label: scope_string(scope_kind, None, None),
            });
        }
        ReposValue::ScopedList(scopes) => {
            if scopes.is_empty() {
                return Err("AllowOnly.repos array must contain at least one scope".to_string());
            }

            let mut seen = HashSet::with_capacity(scopes.len());
            for scope_entry in scopes {
                let scope_entry = scope_entry.trim();
                if !seen.insert(scope_entry.to_string()) {
                    return Err("AllowOnly.repos entries must be unique".to_string());
                }
                if scope_entry == POLICY_SCOPE_ALL {
                    return Err(
                        "AllowOnly.repos 'all' cannot be combined with other scopes".to_string()
                    );
                }
                if scope_entry == POLICY_SCOPE_PUBLIC {
                    entries.push(PolicyScopeEntry {
                        scope_kind: ScopeKind::Public,
                        scope_owner: None,
                        scope_repo: None,
                        scope_label: POLICY_SCOPE_PUBLIC.to_string(),
                    });
                    continue;
                }

                let (scope_kind, scope_owner, scope_repo) = parse_scoped_entry(scope_entry)?;
                let scope_label =
                    scope_string(scope_kind, scope_owner.as_deref(), scope_repo.as_deref());
                entries.push(PolicyScopeEntry {
                    scope_kind,
                    scope_owner,
                    scope_repo,
                    scope_label,
                });
            }
        }
    }

    Ok(entries)
}

fn parse_integrity(value: &str) -> Result<MinIntegrity, String> {
    MinIntegrity::from_policy_str(value).ok_or_else(|| {
        format!(
            "AllowOnly.min-integrity must be one of {}",
            policy_integrity::ORDER_LOW_TO_HIGH_PIPED
        )
    })
}

fn scope_string(scope_kind: ScopeKind, owner: Option<&str>, repo: Option<&str>) -> String {
    match scope_kind {
        ScopeKind::All => POLICY_SCOPE_ALL.to_string(),
        ScopeKind::Public => POLICY_SCOPE_PUBLIC.to_string(),
        ScopeKind::Owner => owner.unwrap_or("").to_string(),
        ScopeKind::Repo => match (owner, repo) {
            (Some(o), Some(r)) => format!("{o}/{r}"),
            _ => String::new(),
        },
        ScopeKind::RepoPrefix => match (owner, repo) {
            (Some(o), Some(prefix)) => format!("{o}/{prefix}*"),
            _ => String::new(),
        },
    }
}

fn normalized_scope_kind(scopes: &[PolicyScopeEntry]) -> &'static str {
    match scopes {
        [only] => only.scope_kind.as_str(),
        _ => "Composite",
    }
}

#[no_mangle]
pub extern "C" fn label_agent(
    input_ptr: u32,
    input_len: u32,
    output_ptr: u32,
    output_size: u32,
) -> i32 {
    log_info(">>> label_agent called");
    // SAFETY: The host supplies the input buffer under read_input's contract.
    let input_bytes = unsafe { read_input(input_ptr, input_len) };

    let input: LabelAgentInput = match serde_json::from_slice(input_bytes) {
        Ok(v) => v,
        Err(e) => {
            log_error(&format!("    FAILED to parse policy input: {e}"));
            return FFI_ERROR;
        }
    };

    let policy = input.allow_only;
    let trusted_bots = input.trusted_bots;

    let scopes = match parse_scope(policy.scope) {
        Ok(v) => v,
        Err(e) => {
            log_error(&format!("    FAILED policy scope validation: {e}"));
            return FFI_ERROR;
        }
    };

    let integrity_floor = match parse_integrity(&policy.min_integrity) {
        Ok(v) => v,
        Err(e) => {
            log_error(&format!("    FAILED policy integrity validation: {e}"));
            return FFI_ERROR;
        }
    };

    // Compute scope-derived values while `scopes` is still owned, before moving it into ctx.
    let secrecy: Vec<String> = scopes
        .iter()
        .filter_map(|scope| match scope.scope_kind {
            ScopeKind::All | ScopeKind::Public => None,
            ScopeKind::Owner | ScopeKind::Repo | ScopeKind::RepoPrefix => {
                if scope.scope_label.is_empty() {
                    None
                } else {
                    Some(format!("private:{}", scope.scope_label))
                }
            }
        })
        .collect();

    let scope_kind_str = normalized_scope_kind(&scopes);

    let ctx = PolicyContext {
        scopes,
        trusted_bots,
        blocked_users: policy.blocked_users,
        refusal_labels: policy.refusal_labels,
        approval_labels: policy.approval_labels,
        trusted_users: policy.trusted_users,
        endorsement_reactions: policy.endorsement_reactions,
        disapproval_reactions: policy.disapproval_reactions,
        disapproval_integrity: policy.disapproval_integrity,
        endorser_min_integrity: policy.endorser_min_integrity,
        promotion_label: policy.promotion_label,
        demotion_label: policy.demotion_label,
    };

    // Compute integrity before moving ctx into the global — borrows ctx, no clone needed.
    let token = labels::helpers::policy_scope_token(&ctx.scopes);
    let integrity = integrity_floor.build_labels(&token, &ctx);
    set_runtime_policy_context(ctx);

    let normalized_policy = NormalizedPolicy {
        scope_kind: scope_kind_str,
        min_integrity: integrity_floor.as_str(),
    };

    let output = LabelAgentOutput {
        agent: AgentLabels { secrecy, integrity },
        difc_mode: DIFC_MODE,
        normalized_policy,
    };

    serialize_and_write(&output, output_ptr, output_size, "label_agent", FFI_ERROR)
}

/// label_resource is called by the gateway to label a resource before access
#[no_mangle]
pub extern "C" fn label_resource(
    input_ptr: u32,
    input_len: u32,
    output_ptr: u32,
    output_size: u32,
) -> i32 {
    log_info(">>> label_resource called");

    // Read input bytes
    // SAFETY: The host supplies the input buffer under read_input's contract.
    let input_bytes = unsafe { read_input(input_ptr, input_len) };
    log_info(&format!(
        "    input_len={input_len}, output_size={output_size}"
    ));

    // Parse input JSON
    let input: LabelResourceInput = match serde_json::from_slice(input_bytes) {
        Ok(v) => v,
        Err(e) => {
            log_error(&format!("    FAILED to parse input: {e}"));
            return FFI_ERROR;
        }
    };

    log_info(&format!("    tool_name={}", input.tool_name));

    let ctx = get_runtime_policy_context();
    let output = build_label_resource_output(&input, &ctx);

    serialize_and_write(
        &output,
        output_ptr,
        output_size,
        "label_resource",
        FFI_ERROR,
    )
}

/// label_response is called by the gateway to label response data
/// This can implement fine-grained, per-item labeling for collection responses
/// Uses path-based labeling (preferred) for collections, legacy format for singletons
#[no_mangle]
pub extern "C" fn label_response(
    input_ptr: u32,
    input_len: u32,
    output_ptr: u32,
    output_size: u32,
) -> i32 {
    log_info(">>> label_response called");
    log_info(&format!(
        "    input_len={input_len}, output_size={output_size}"
    ));

    // Read input bytes
    if input_ptr == 0 || input_len == 0 {
        log_error("    FAILED to read input: null pointer or zero length");
        return FFI_ERROR;
    }
    // SAFETY: The host supplies the input buffer under read_input's contract.
    let input_bytes = unsafe { read_input(input_ptr, input_len) };

    log_info(&format!("    input_bytes={}", input_bytes.len()));

    // Parse input JSON
    let input: LabelResponseInput = match serde_json::from_slice(input_bytes) {
        Ok(v) => v,
        Err(e) => {
            log_error(&format!("    FAILED to parse input: {e}"));
            log_info("<<< label_response returning 0 (parse error)");
            return 0; // Return 0 to skip fine-grained labeling
        }
    };

    log_info(&format!("    tool_name={}", input.tool_name));

    let ctx = get_runtime_policy_context();

    // First, try path-based labeling (preferred for collections - no data copying)
    if let Some(path_result) =
        labels::label_response_paths(&input.tool_name, &input.tool_args, &input.tool_result, &ctx)
    {
        log_info(&format!(
            "    using path-based labeling with {} paths",
            path_result.labeled_paths.len()
        ));

        let output = PathLabeledOutput {
            labeled_paths: path_result.labeled_paths,
            default_labels: path_result.default_labels,
            items_path: path_result.items_path,
            items_paths: path_result.items_paths,
        };

        return serialize_and_write(&output, output_ptr, output_size, "label_response/path", 0);
    }

    // Fall back to legacy item-based labeling for singletons
    log_info("    using legacy item-based labeling");

    // Apply response-specific labeling (gateway passes response as "tool_result")
    let mut labeled_items =
        labels::label_response_items(&input.tool_name, &input.tool_args, &input.tool_result, &ctx);

    // If no items were generated, wrap entire response as single item with computed labels
    // when appropriate. This ensures single-item responses (like get_file_contents)
    // are properly labeled while preserving unlabeled top-level array passthrough.
    if matches!(
        apply_singleton_fallback_if_needed(&input, &ctx, &mut labeled_items),
        FallbackAction::SkipLabeling
    ) {
        log_info("<<< label_response returning 0 (using coarse resource labels)");
        return 0;
    }

    log_info(&format!(
        "    generated {} labeled items",
        labeled_items.len()
    ));

    // Build output - gateway expects legacy format {"items": [...]}
    let output = LabelResponseOutput {
        items: labeled_items,
    };

    serialize_and_write(&output, output_ptr, output_size, "label_response/legacy", 0)
}

// ============================================================================
// Memory Management
// ============================================================================

/// Allocate memory for the host to write into
#[no_mangle]
pub extern "C" fn alloc(size: u32) -> u32 {
    log_debug(&format!(">>> alloc({size})"));
    // std::alloc::alloc is undefined behavior for zero-sized layouts.
    if size == 0 {
        log_error("    alloc FAILED: zero-size allocation");
        return 0;
    }
    let Ok(layout) = Layout::from_size_align(size as usize, 8) else {
        log_error(&format!("    alloc FAILED: invalid layout for size {size}"));
        return 0;
    };
    // SAFETY: The layout is valid and non-zero, as checked above.
    let ptr = unsafe { std_alloc(layout) as u32 };
    log_debug(&format!("<<< alloc returning ptr={ptr}"));
    ptr
}

/// Deallocate memory previously allocated with alloc
#[no_mangle]
pub extern "C" fn dealloc(ptr: u32, size: u32) {
    log_debug(&format!(">>> dealloc(ptr={ptr}, size={size})"));
    if ptr == 0 || size == 0 {
        log_debug("    dealloc skipped (null ptr or zero size)");
        return;
    }
    let Ok(layout) = Layout::from_size_align(size as usize, 8) else {
        log_error(&format!(
            "    dealloc FAILED: invalid layout for size {size}"
        ));
        return;
    };
    // SAFETY: The host returns a live pointer from alloc with the original size,
    // so the layout matches; each allocation is deallocated exactly once.
    unsafe { std_dealloc(ptr as *mut u8, layout) }
    log_debug("<<< dealloc complete");
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn normalized_scope_kind_requires_single_scope() {
        let public = PolicyScopeEntry {
            scope_kind: ScopeKind::Public,
            scope_owner: None,
            scope_repo: None,
            scope_label: POLICY_SCOPE_PUBLIC.to_string(),
        };
        assert_eq!(normalized_scope_kind(&[]), "Composite");
        assert_eq!(
            normalized_scope_kind(std::slice::from_ref(&public)),
            "Public"
        );
        assert_eq!(
            normalized_scope_kind(&[public.clone(), public]),
            "Composite"
        );
    }

    #[test]
    fn read_input_returns_empty_for_null_or_zero_length() {
        for (input_ptr, input_len) in [(0, 0), (0, 16), (1, 0)] {
            // SAFETY: A null pointer or zero length requires no readable allocation.
            assert!(unsafe { read_input(input_ptr, input_len) }.is_empty());
        }
    }

    #[test]
    fn label_exports_reject_null_or_zero_length() {
        for (input_ptr, input_len) in [(0, 0), (0, 16), (1, 0)] {
            assert_eq!(label_agent(input_ptr, input_len, 0, 0), -1);
            assert_eq!(label_resource(input_ptr, input_len, 0, 0), -1);
            assert_eq!(label_response(input_ptr, input_len, 0, 0), -1);
        }
    }

    #[test]
    fn write_json_output_rejects_small_buffer_with_ffi_error() {
        assert_eq!(try_write_json_output("{}", 0, 1, "test"), -1);
    }

    #[test]
    fn alloc_rejects_zero_size_without_touching_allocator() {
        // Non-zero round-trips are wasm32-only: alloc returns a u32 pointer, which
        // truncates native 64-bit pointers, so only the zero-size guard is tested here.
        assert_eq!(alloc(0), 0, "zero-size alloc must not reach std::alloc");
    }

    #[test]
    fn serialize_and_write_preserves_serialization_error_codes() {
        struct Unserializable;

        impl Serialize for Unserializable {
            fn serialize<S: Serializer>(&self, _serializer: S) -> Result<S::Ok, S::Error> {
                Err(serde::ser::Error::custom("serialization failed"))
            }
        }

        for (fn_name, on_error) in [
            ("label_agent", -1),
            ("label_resource", -1),
            ("label_response/path", 0),
            ("label_response/legacy", 0),
        ] {
            assert_eq!(
                serialize_and_write(&Unserializable, 0, 0, fn_name, on_error),
                on_error,
                "{fn_name}"
            );
        }
    }

    #[test]
    fn serialize_and_write_preserves_output_write_error_codes() {
        let output = json!({"items": []});
        let required_size = serde_json::to_string(&output).unwrap().len() as u32;

        for (fn_name, on_error) in [
            ("label_agent", -1),
            ("label_resource", -1),
            ("label_response/path", 0),
            ("label_response/legacy", 0),
        ] {
            assert_eq!(
                serialize_and_write(&output, 0, required_size - 1, fn_name, on_error),
                on_error,
                "{fn_name}"
            );
        }
    }

    #[test]
    fn security_advisory_fallback_preserves_untrusted_provenance_for_all_shapes() {
        let ctx = PolicyContext::default();
        let external = json!({
            "ghsa_id": "GHSA-0000-0000-0001",
            "summary": "Synthetic external advisory",
            "author": {"login": "external-author"},
            "submission": {"accepted": false},
            "state": "triage"
        });
        let accepted = json!({
            "ghsa_id": "GHSA-0000-0000-0002",
            "summary": "Synthetic accepted advisory",
            "author": {"login": "external-author"},
            "submission": {"accepted": true},
            "state": "published"
        });
        let maintainer = json!({
            "ghsa_id": "GHSA-0000-0000-0003",
            "summary": "Synthetic maintainer advisory",
            "author": {"login": "repo-maintainer"},
            "author_association": "OWNER",
            "submission": {"accepted": true}
        });
        for (tool_name, tool_args, scope, secrecy) in [
            (
                tool_names::LIST_REPOSITORY_SECURITY_ADVISORIES,
                json!({"owner": "org", "repo": "repo"}),
                "org/repo",
                vec!["private:org/repo".to_string()],
            ),
            (
                tool_names::LIST_ORG_REPOSITORY_SECURITY_ADVISORIES,
                json!({"org": "org"}),
                "org",
                vec!["private:org".to_string()],
            ),
            (
                tool_names::LIST_GLOBAL_SECURITY_ADVISORIES,
                json!({}),
                "github",
                vec![],
            ),
            (
                tool_names::GET_GLOBAL_SECURITY_ADVISORY,
                json!({"ghsaId": "GHSA-0000-0000-0001"}),
                "github",
                vec![],
            ),
        ] {
            for response in [
                external.clone(),
                accepted.clone(),
                maintainer.clone(),
                json!([maintainer, external, accepted]),
                json!({"items": [external], "total_count": 1}),
                // A zero-count wrapper must not promote embedded prose to metadata.
                json!({"items": [], "total_count": 0, "summary": "Synthetic advisory"}),
                json!([]),
                json!("Synthetic advisory plaintext"),
            ] {
                for wrapped in [false, true] {
                    let tool_result = if wrapped {
                        json!({"content": [{"type": "text", "text": if let Some(text) = response.as_str() {
                            text.to_string()
                        } else {
                            response.to_string()
                        }}]})
                    } else {
                        response.clone()
                    };
                    let input = LabelResponseInput {
                        tool_name: tool_name.to_string(),
                        tool_args: tool_args.clone(),
                        tool_result,
                    };
                    let paths = labels::label_response_paths(
                        &input.tool_name,
                        &input.tool_args,
                        &input.tool_result,
                        &ctx,
                    );
                    assert!(paths.is_none(), "{tool_name}");
                    let mut items = labels::label_response_items(
                        &input.tool_name,
                        &input.tool_args,
                        &input.tool_result,
                        &ctx,
                    );
                    let action = apply_singleton_fallback_if_needed(&input, &ctx, &mut items);

                    assert!(
                        matches!(action, FallbackAction::SkipLabeling),
                        "{tool_name}"
                    );
                    assert!(items.is_empty(), "{tool_name}");
                    let repo_id = extract_repo_id(&tool_args);
                    let (actual_secrecy, integrity, _) = labels::apply_tool_labels(
                        tool_name,
                        &tool_args,
                        &repo_id,
                        vec![],
                        vec![],
                        String::new(),
                        &ctx,
                    );
                    assert_eq!(actual_secrecy, secrecy, "{tool_name}");
                    assert_eq!(
                        integrity,
                        labels::none_integrity(scope, &ctx),
                        "{tool_name}: {response}"
                    );
                }
            }
        }
    }

    #[test]
    fn org_advisory_labels_follow_policy_scopes() {
        for (repos, org, expected_secrecy, expected_integrity) in [
            (
                ReposValue::Named("all".to_string()),
                "AcMe",
                vec![],
                vec!["none:all"],
            ),
            (
                ReposValue::ScopedList(vec!["acme/*".to_string()]),
                "AcMe",
                vec!["private:acme"],
                vec!["none:acme"],
            ),
            (
                ReposValue::ScopedList(vec!["ACME/*".to_string()]),
                "AcMe",
                vec!["private:ACME"],
                vec!["none:ACME"],
            ),
            (
                ReposValue::ScopedList(vec!["acme/*".to_string(), "other/*".to_string()]),
                "AcMe",
                vec!["private:acme"],
                vec!["integrity=none;scopes=acme,other"],
            ),
            (
                ReposValue::ScopedList(vec!["acme/*".to_string(), "other/*".to_string()]),
                "Elsewhere",
                vec!["private:elsewhere"],
                vec!["none:elsewhere"],
            ),
            (
                ReposValue::ScopedList(vec!["acme/repo".to_string()]),
                "AcMe",
                vec!["private:acme"],
                vec!["none:acme"],
            ),
            (
                ReposValue::Named("public".to_string()),
                "AcMe",
                vec!["private:acme"],
                vec!["none:public"],
            ),
        ] {
            let ctx = PolicyContext {
                scopes: parse_scope(repos).expect("valid policy"),
                ..Default::default()
            };
            let input = LabelResourceInput {
                tool_name: tool_names::LIST_ORG_REPOSITORY_SECURITY_ADVISORIES.to_string(),
                tool_args: json!({"org": org, "owner": "other", "repo": "repo"}),
            };
            let repo_id = extract_repo_id(&input.tool_args);
            let (secrecy, integrity, _) = labels::apply_tool_labels(
                &input.tool_name,
                &input.tool_args,
                &repo_id,
                vec![],
                vec![],
                String::new(),
                &ctx,
            );
            let expected_secrecy: Vec<String> =
                expected_secrecy.into_iter().map(String::from).collect();
            let expected_integrity: Vec<String> =
                expected_integrity.into_iter().map(String::from).collect();
            assert_eq!(secrecy, expected_secrecy, "{org}: {:?}", ctx.scopes);
            assert_eq!(integrity, expected_integrity, "{org}: {:?}", ctx.scopes);
            let output = build_label_resource_output(&input, &ctx);
            assert_eq!(
                output.resource.secrecy, expected_secrecy,
                "{org}: {:?}",
                ctx.scopes
            );
            assert_eq!(
                output.resource.integrity, expected_integrity,
                "{org}: {:?}",
                ctx.scopes
            );
        }
    }

    #[test]
    fn code_quality_findings_use_coarse_labels_without_rewriting_response() {
        let ctx = PolicyContext::default();
        for findings in [json!([{"id": 1}]), json!([])] {
            let response = json!({
                "findings": findings,
                "pageInfo": {"hasNextPage": true, "endCursor": "next"}
            });
            for tool_result in [
                response.clone(),
                json!({"content": [{"type": "text", "text": response.to_string()}]}),
                json!({"content": [{"type": "text", "text": response.to_string()}], "structuredContent": response}),
            ] {
                let input = LabelResponseInput {
                    tool_name: tool_names::LIST_CODE_QUALITY_FINDINGS.to_string(),
                    tool_args: json!({"owner": "org", "repo": "repo"}),
                    tool_result: tool_result.clone(),
                };
                assert!(labels::label_response_paths(
                    &input.tool_name,
                    &input.tool_args,
                    &input.tool_result,
                    &ctx,
                )
                .is_none());
                let mut items = labels::label_response_items(
                    &input.tool_name,
                    &input.tool_args,
                    &input.tool_result,
                    &ctx,
                );
                assert!(matches!(
                    apply_singleton_fallback_if_needed(&input, &ctx, &mut items),
                    FallbackAction::SkipLabeling
                ));
                assert!(items.is_empty());
                assert_eq!(input.tool_result, tool_result);
            }
        }
    }

    #[test]
    fn labeled_item_from_result_preserves_data_and_labels() {
        let input = LabelResponseInput {
            tool_name: "custom_read".to_string(),
            tool_args: json!({}),
            tool_result: json!({"id": 1, "nested": {"value": "original"}}),
        };

        for (secrecy, integrity) in [
            (vec![], vec![]),
            (
                vec!["private:org/repo".to_string()],
                vec!["approved:org/repo".to_string()],
            ),
        ] {
            let item = LabeledItem::from_result(
                &input,
                "resource:custom_read".to_string(),
                secrecy.clone(),
                integrity.clone(),
            );

            assert_eq!(item.data, input.tool_result);
            assert_eq!(item.labels.description, "resource:custom_read");
            assert_eq!(item.labels.secrecy, secrecy);
            assert_eq!(item.labels.integrity, integrity);
        }
    }

    #[test]
    fn label_response_control_flow_skips_fallback_for_unlabeled_top_level_array() {
        let input = LabelResponseInput {
            tool_name: "issue_read".to_string(),
            tool_args: json!({
                "owner": "org",
                "repo": "repo",
                "issue_number": "7",
                "method": labels::constants::method_values::GET_COMMENTS
            }),
            tool_result: json!([
                {"id": 1, "body": "first"},
                {"id": 2, "body": "second"}
            ]),
        };

        let mut labeled_items = Vec::new();
        let action = apply_singleton_fallback_if_needed(
            &input,
            &PolicyContext::default(),
            &mut labeled_items,
        );

        assert!(matches!(action, FallbackAction::SkipLabeling));
        assert!(labeled_items.is_empty());
    }

    #[test]
    fn security_alert_update_fallbacks_keep_private_response_labels() {
        let ctx = PolicyContext::default();
        for response in [
            json!({
                "isError": true,
                "content": [{"type": "text", "text": "synthetic upstream error"}]
            }),
            json!({
                "content": [{"type": "text", "text": "opaque update status"}]
            }),
        ] {
            for (tool_name, expected_integrity) in [
                (
                    tool_names::UPDATE_CODE_SCANNING_ALERT,
                    labels::writer_integrity("org/repo", &ctx),
                ),
                (
                    tool_names::UPDATE_DEPENDABOT_ALERT,
                    labels::reader_integrity("org/repo", &ctx),
                ),
                (
                    tool_names::UPDATE_SECRET_SCANNING_ALERT,
                    labels::reader_integrity("org/repo", &ctx),
                ),
            ] {
                let input = LabelResponseInput {
                    tool_name: tool_name.to_string(),
                    tool_args: json!({"owner": "org", "repo": "repo", "alert_number": 42}),
                    tool_result: response.clone(),
                };
                let mut items = Vec::new();

                assert!(matches!(
                    apply_singleton_fallback_if_needed(&input, &ctx, &mut items),
                    FallbackAction::ContinueProcessing
                ));
                assert_eq!(items.len(), 1, "{tool_name}: {response}");
                assert_eq!(
                    items[0].labels.secrecy,
                    vec!["private:org/repo".to_string()],
                    "{tool_name}: {response}"
                );
                assert_eq!(
                    items[0].labels.integrity, expected_integrity,
                    "{tool_name}: {response}"
                );
                assert_eq!(items[0].data, response, "{tool_name}");
            }
        }
    }

    #[test]
    fn mcp_text_envelope_top_level_array_skips_single_item_fallback() {
        let input = LabelResponseInput {
            tool_name: "custom_list".to_string(),
            tool_args: json!({"owner": "org", "repo": "repo"}),
            tool_result: json!({
                "content": [{
                    "type": "text",
                    "text": r#"[{"id":1,"secret":"withhold-me"}]"#
                }]
            }),
        };

        let mut labeled_items = Vec::new();
        let action = apply_singleton_fallback_if_needed(
            &input,
            &PolicyContext::default(),
            &mut labeled_items,
        );

        assert!(matches!(action, FallbackAction::SkipLabeling));
        assert!(labeled_items.is_empty());
    }

    #[test]
    fn mcp_text_envelope_object_uses_single_item_fallback() {
        let input = LabelResponseInput {
            tool_name: "custom_read".to_string(),
            tool_args: json!({"owner": "org", "repo": "repo"}),
            tool_result: json!({
                "content": [{
                    "type": "text",
                    "text": r#"{"id":1,"value":"labeled"}"#
                }]
            }),
        };

        let mut labeled_items = Vec::new();
        let action = apply_singleton_fallback_if_needed(
            &input,
            &PolicyContext::default(),
            &mut labeled_items,
        );

        assert!(matches!(action, FallbackAction::ContinueProcessing));
        assert_eq!(labeled_items.len(), 1);
        assert_eq!(labeled_items[0].data, input.tool_result);
    }

    #[test]
    fn job_log_fallback_never_endorses_content_as_metadata() {
        let ctx = PolicyContext::default();
        let repo_id = "org/log-fallback";
        for private in [false, true] {
            let _guard = labels::backend::cache_repo_visibility_for_tests(repo_id, private);
            for tool_result in [
                json!("Synthetic outsider comment."),
                json!({"text": "Synthetic outsider comment."}),
                json!({"content": [{"type": "text", "text": "Synthetic outsider comment."}]}),
                json!({"content": [{"type": "text", "text": r#"{"total_count":0,"items":[]}"#}]}),
                json!({"total_count": 0, "items": []}),
                json!({
                    "content": [{"type": "text", "text": "Synthetic outsider comment."}],
                    "structuredContent": {"text": "Synthetic outsider comment."}
                }),
            ] {
                let input = LabelResponseInput {
                    tool_name: labels::constants::tool_names::GET_JOB_LOGS.to_string(),
                    tool_args: json!({"owner": "org", "repo": "log-fallback", "job_id": 1}),
                    tool_result,
                };
                assert!(labels::label_response_paths(
                    &input.tool_name,
                    &input.tool_args,
                    &input.tool_result,
                    &ctx
                )
                .is_none());
                let mut items = labels::label_response_items(
                    &input.tool_name,
                    &input.tool_args,
                    &input.tool_result,
                    &ctx,
                );
                let action = apply_singleton_fallback_if_needed(&input, &ctx, &mut items);
                assert!(matches!(action, FallbackAction::ContinueProcessing));
                assert_eq!(items.len(), 1);
                assert_eq!(items[0].data, input.tool_result);
                assert_eq!(
                    items[0].labels.integrity,
                    labels::ensure_integrity_baseline(repo_id, &[], &ctx),
                    "job-log shape must not establish endorsement: {:?}",
                    input.tool_result
                );
                let expected_secrecy = if private {
                    labels::helpers::policy_private_scope_label(
                        "org",
                        "log-fallback",
                        repo_id,
                        &ctx,
                    )
                } else {
                    vec![]
                };
                assert_eq!(items[0].labels.secrecy, expected_secrecy);
            }
        }
    }

    #[test]
    fn plaintext_notification_mutations_keep_user_secrecy() {
        let ctx = PolicyContext::default();
        for (tool_name, tool_args) in [
            ("dismiss_notification", json!({"thread_id": "123"})),
            ("mark_all_notifications_read", json!({})),
            (
                "manage_notification_subscription",
                json!({"thread_id": "123", "action": "delete"}),
            ),
            (
                "manage_repository_notification_subscription",
                json!({"owner": "github", "repo": "gh-aw-mcpg", "action": "delete"}),
            ),
        ] {
            let input = LabelResponseInput {
                tool_name: tool_name.to_string(),
                tool_args,
                tool_result: json!({
                    "content": [{"type": "text", "text": "Notification updated"}]
                }),
            };
            let mut labeled_items = Vec::new();

            let action = apply_singleton_fallback_if_needed(&input, &ctx, &mut labeled_items);

            assert!(matches!(action, FallbackAction::ContinueProcessing));
            assert_eq!(labeled_items.len(), 1);
            assert_eq!(labeled_items[0].data, input.tool_result);
            assert_eq!(
                labeled_items[0].labels.description,
                format!("metadata:{tool_name}")
            );
            assert_eq!(
                labeled_items[0].labels.secrecy,
                labels::private_user_label(),
                "{tool_name} plaintext response should retain user secrecy"
            );
            assert_eq!(
                labeled_items[0].labels.integrity,
                labels::writer_integrity(scope_names::USER, &ctx),
                "{tool_name} plaintext response should retain user integrity"
            );
        }
    }

    #[test]
    fn parse_scope_accepts_owner_wildcard_array_entry() {
        let parsed = parse_scope(ReposValue::ScopedList(vec!["octocat/*".to_string()]))
            .expect("owner wildcard should parse");

        assert_eq!(parsed[0].scope_kind, ScopeKind::Owner);
        assert_eq!(parsed[0].scope_owner.as_deref(), Some("octocat"));
        assert_eq!(parsed[0].scope_repo, None);
    }

    #[test]
    fn parse_scope_rejects_scoped_array_with_multiple_entries() {
        let parsed = parse_scope(ReposValue::ScopedList(vec![
            "octocat/*".to_string(),
            "octocat/hello-world".to_string(),
        ]))
        .expect("multiple scoped entries should be accepted");

        assert_eq!(parsed.len(), 2);
    }

    #[test]
    fn parse_scope_accepts_repo_prefix_wildcard_array_entry() {
        let parsed = parse_scope(ReposValue::ScopedList(vec!["octocat/hello*".to_string()]))
            .expect("repo prefix wildcard should parse");

        assert_eq!(parsed[0].scope_kind, ScopeKind::RepoPrefix);
        assert_eq!(parsed[0].scope_owner.as_deref(), Some("octocat"));
        assert_eq!(parsed[0].scope_repo.as_deref(), Some("hello"));
    }

    #[test]
    fn parse_scope_named_public_sets_scope_label() {
        let parsed = parse_scope(ReposValue::Named("public".to_string()))
            .expect("public named scope should parse");

        assert_eq!(parsed.len(), 1);
        assert_eq!(parsed[0].scope_kind, ScopeKind::Public);
        assert_eq!(parsed[0].scope_label, "public");
    }

    #[test]
    fn parse_scope_accepts_exact_repo_plus_public() {
        let parsed = parse_scope(ReposValue::ScopedList(vec![
            "octocat/hello-world".to_string(),
            "public".to_string(),
        ]))
        .expect("exact repo plus public should parse");

        assert_eq!(parsed.len(), 2);
        assert_eq!(parsed[0].scope_kind, ScopeKind::Repo);
        assert_eq!(parsed[1].scope_kind, ScopeKind::Public);
    }

    #[test]
    fn parse_scope_rejects_all_in_composite() {
        let err = parse_scope(ReposValue::ScopedList(vec![
            "octocat/hello-world".to_string(),
            "all".to_string(),
        ]))
        .expect_err("all must not be combined with scoped entries");

        assert!(err.contains("cannot be combined"));
    }

    #[test]
    fn parse_scope_named_all_sets_scope_label() {
        let parsed = parse_scope(ReposValue::Named("all".to_string()))
            .expect("all named scope should parse");

        assert_eq!(parsed.len(), 1);
        assert_eq!(parsed[0].scope_kind, ScopeKind::All);
        assert_eq!(parsed[0].scope_label, "all");
    }

    #[test]
    fn parse_scope_rejects_repo_segment_with_extra_slash() {
        let err = parse_scope(ReposValue::ScopedList(vec![
            "octocat/hello/world".to_string()
        ]))
        .expect_err("repo segment with slash must be rejected");

        assert!(err.contains("must not include '/'"));
    }

    #[test]
    fn infer_scope_for_baseline_uses_search_code_query_repo() {
        let tool_args = json!({"query": "repo:lpcox/github-guard README"});

        let inferred = infer_scope_for_baseline(tool_names::SEARCH_CODE, &tool_args, "");
        assert!(matches!(&inferred, Cow::Owned(_)));
        assert_eq!(inferred, "lpcox/github-guard");
    }

    #[test]
    fn infer_scope_for_baseline_borrows_repo_id_when_present() {
        let tool_args = json!({});
        let inferred =
            infer_scope_for_baseline("get_file_contents", &tool_args, "octocat/hello-world");

        assert!(matches!(inferred, Cow::Borrowed("octocat/hello-world")));
    }

    #[test]
    fn infer_scope_for_baseline_borrows_github_scope_for_repo_creation() {
        let tool_args = json!({});
        let inferred = infer_scope_for_baseline(tool_names::CREATE_REPOSITORY, &tool_args, "");

        assert!(matches!(inferred, Cow::Borrowed(scope_names::GITHUB)));
    }

    #[test]
    fn infer_scope_for_baseline_borrows_empty_scope_for_other_tools() {
        let tool_args = json!({});
        let inferred = infer_scope_for_baseline("get_file_contents", &tool_args, "");

        assert!(matches!(inferred, Cow::Borrowed("")));
    }

    #[test]
    fn search_code_baseline_preserves_scoped_integrity() {
        let ctx = PolicyContext {
            scopes: vec![PolicyScopeEntry {
                scope_kind: ScopeKind::RepoPrefix,
                scope_owner: Some("lpcox".to_string()),
                scope_repo: Some("git".to_string()),
                scope_label: "lpcox/git*".to_string(),
            }],
            ..Default::default()
        };

        let tool_args = json!({"query": "repo:lpcox/github-guard README"});
        let (_, integrity, _) = labels::apply_tool_labels(
            tool_names::SEARCH_CODE,
            &tool_args,
            "",
            vec![],
            vec![],
            String::new(),
            &ctx,
        );

        let inferred_scope = infer_scope_for_baseline(tool_names::SEARCH_CODE, &tool_args, "");
        let baseline = labels::ensure_integrity_baseline(&inferred_scope, &integrity, &ctx);

        assert_eq!(
            baseline,
            vec![
                "none:lpcox/git*".to_string(),
                "unapproved:lpcox/git*".to_string(),
                "approved:lpcox/git*".to_string(),
            ]
        );
    }

    #[test]
    fn infer_scope_for_baseline_uses_search_issues_query_repo() {
        let tool_args = json!({"query": "repo:github/gh-aw-mcpg is:open bug"});
        let inferred = infer_scope_for_baseline("search_issues", &tool_args, "");
        assert_eq!(inferred, "github/gh-aw-mcpg");
    }

    #[test]
    fn infer_scope_for_baseline_uses_search_pull_requests_query_repo() {
        let tool_args = json!({"query": "repo:github/gh-aw-mcpg is:pr is:open"});
        let inferred = infer_scope_for_baseline(tool_names::SEARCH_PULL_REQUESTS, &tool_args, "");
        assert_eq!(inferred, "github/gh-aw-mcpg");
    }

    #[test]
    fn infer_scope_for_baseline_uses_search_commits_query_repo() {
        assert_eq!(tool_names::SEARCH_COMMITS, "search_commits");
        let tool_args = json!({"query": "repo:github/gh-aw-mcpg fix"});
        let inferred = infer_scope_for_baseline("search_commits", &tool_args, "");
        assert_eq!(inferred, "github/gh-aw-mcpg");
    }

    #[test]
    fn infer_scope_for_baseline_uses_search_alias_query_repo() {
        let tool_args = json!({"query": "repo:github/gh-aw-mcpg alias"});
        assert_eq!(
            infer_scope_for_baseline(tool_names::SEARCH_CODE_FF_FIELDS_PARAM, &tool_args, ""),
            "github/gh-aw-mcpg"
        );
        assert_eq!(
            infer_scope_for_baseline(tool_names::SEARCH_ISSUES_FF_FIELDS_PARAM, &tool_args, ""),
            "github/gh-aw-mcpg"
        );
        assert_eq!(
            infer_scope_for_baseline(
                tool_names::SEARCH_PULL_REQUESTS_FF_FIELDS_PARAM,
                &tool_args,
                "",
            ),
            "github/gh-aw-mcpg"
        );
    }

    #[test]
    fn infer_scope_for_baseline_uses_user_scope_for_notification_management_tools() {
        let tool_args = json!({ "threadId": "123" });
        for (constant, tool) in &[
            (tool_names::DISMISS_NOTIFICATION, "dismiss_notification"),
            (
                tool_names::MARK_ALL_NOTIFICATIONS_READ,
                "mark_all_notifications_read",
            ),
            (
                tool_names::MANAGE_NOTIFICATION_SUBSCRIPTION,
                "manage_notification_subscription",
            ),
            (
                tool_names::MANAGE_REPOSITORY_NOTIFICATION_SUBSCRIPTION,
                "manage_repository_notification_subscription",
            ),
        ] {
            assert_eq!(constant, tool);
            let inferred = infer_scope_for_baseline(tool, &tool_args, "");
            assert_eq!(
                inferred,
                scope_names::USER,
                "{tool} should infer user baseline scope"
            );
            assert_eq!(
                infer_scope_for_baseline(tool, &tool_args, "github/gh-aw-mcpg"),
                scope_names::USER,
                "{tool} should keep user baseline scope even with repo context"
            );
        }
    }

    #[test]
    fn infer_scope_for_baseline_uses_github_scope_for_repo_creation_tools() {
        let tool_args = json!({ "name": "new-repo" });
        for tool in &[tool_names::CREATE_REPOSITORY, tool_names::FORK_REPOSITORY] {
            let inferred = infer_scope_for_baseline(tool, &tool_args, "");
            assert_eq!(
                inferred,
                scope_names::GITHUB,
                "{tool} should infer github baseline scope"
            );
        }
    }

    #[test]
    fn notification_management_integrity_preserved_after_baseline() {
        let ctx = PolicyContext::default();
        let tool_args = json!({ "threadId": "123" });
        for tool in &[
            "dismiss_notification",
            "mark_all_notifications_read",
            "manage_notification_subscription",
            "manage_repository_notification_subscription",
        ] {
            let (_, integrity, _) = labels::apply_tool_labels(
                tool,
                &tool_args,
                "",
                vec![],
                vec![],
                String::new(),
                &ctx,
            );
            let baseline_scope = infer_scope_for_baseline(tool, &tool_args, "");
            let after_baseline =
                labels::ensure_integrity_baseline(&baseline_scope, &integrity, &ctx);

            assert_eq!(
                after_baseline,
                labels::writer_integrity(scope_names::USER, &ctx),
                "{tool} integrity should remain user-scoped after baseline enforcement"
            );
        }
    }

    #[test]
    fn star_repository_integrity_remains_user_scoped_with_repo_args() {
        let ctx = PolicyContext::default();
        let tool_args = json!({ "owner": "github", "repo": "gh-aw-mcpg" });
        let repo_id = "github/gh-aw-mcpg";

        for tool in &[tool_names::STAR_REPOSITORY, tool_names::UNSTAR_REPOSITORY] {
            let (_, integrity, _) = labels::apply_tool_labels(
                tool,
                &tool_args,
                repo_id,
                vec![],
                vec![],
                String::new(),
                &ctx,
            );
            let baseline_scope = infer_scope_for_baseline(tool, &tool_args, repo_id);
            let after_baseline =
                labels::ensure_integrity_baseline(&baseline_scope, &integrity, &ctx);

            assert_eq!(
                after_baseline,
                labels::writer_integrity(scope_names::USER, &ctx),
                "{tool} integrity should remain user-scoped after baseline enforcement"
            );
        }
    }

    #[test]
    fn repo_creation_integrity_preserved_after_baseline() {
        let ctx = PolicyContext::default();
        let tool_args = json!({ "name": "new-repo" });
        for tool in &[tool_names::CREATE_REPOSITORY, tool_names::FORK_REPOSITORY] {
            let (_, integrity, _) = labels::apply_tool_labels(
                tool,
                &tool_args,
                "",
                vec![],
                vec![],
                String::new(),
                &ctx,
            );
            let baseline_scope = infer_scope_for_baseline(tool, &tool_args, "");
            let after_baseline =
                labels::ensure_integrity_baseline(&baseline_scope, &integrity, &ctx);

            assert_eq!(
                after_baseline,
                labels::writer_integrity(scope_names::GITHUB, &ctx),
                "{tool} integrity should remain github writer-scoped after baseline enforcement"
            );
        }
    }

    #[test]
    fn infer_scope_for_baseline_uses_user_scope_for_codespace_lifecycle_tools() {
        let tool_args = json!({});
        for tool in &[
            "create_codespace",
            "update_codespace",
            "delete_codespace",
            "stop_codespace",
        ] {
            let inferred = infer_scope_for_baseline(tool, &tool_args, "");
            assert_eq!(
                inferred,
                scope_names::USER,
                "{tool} should infer user baseline scope"
            );
        }
    }

    #[test]
    fn infer_scope_for_baseline_uses_org_and_user_scopes_for_secret_and_variable_writes() {
        let org_args = json!({ "org": "github" });
        let owner_only_args = json!({ "owner": "github" });
        let user_args = json!({});

        for tool in &[
            "set_secret",
            "delete_secret",
            "set_variable",
            "delete_variable",
        ] {
            assert_eq!(
                infer_scope_for_baseline(tool, &org_args, ""),
                "github",
                "{tool} should infer org baseline scope from explicit org fields"
            );
            assert_eq!(
                infer_scope_for_baseline(tool, &owner_only_args, ""),
                "github",
                "{tool} should infer org baseline scope from owner-only synthetic CLI args"
            );
            assert_eq!(
                infer_scope_for_baseline(tool, &json!({}), "github/gh-aw-mcpg"),
                "github/gh-aw-mcpg",
                "{tool} should preserve repo baseline scope when repo context is present"
            );
        }

        for tool in &["set_secret", "delete_secret"] {
            assert_eq!(
                infer_scope_for_baseline(tool, &user_args, ""),
                scope_names::USER,
                "{tool} should infer user baseline scope for user-scoped secret writes"
            );
        }

        for tool in &["set_variable", "delete_variable"] {
            assert_eq!(
                infer_scope_for_baseline(tool, &user_args, ""),
                "",
                "{tool} should not infer user baseline scope without repo or org context"
            );
        }
    }

    #[test]
    fn infer_scope_for_baseline_preserves_org_alias_fallbacks() {
        for (args, expected) in [
            (json!({"organization_name": "github"}), "github"),
            (
                json!({"org": "", "org_name": null, "organization": 42, "organization_name": "github"}),
                "github",
            ),
            (
                json!({"org": "first", "organization_name": "second"}),
                "first",
            ),
            (
                json!({"organization_name": 42, "owner": "github"}),
                "github",
            ),
            (json!({"owner": "github", "repo": 42}), "github"),
            (json!({"owner": 42, "repo": "repo"}), ""),
        ] {
            assert_eq!(
                infer_scope_for_baseline(tool_names::SET_VARIABLE, &args, ""),
                expected
            );
        }
    }

    #[test]
    fn infer_scope_for_baseline_uses_governance_target_level() {
        for tool in &[
            tool_names::REPOSITORY_RULESET_READ,
            tool_names::CUSTOM_PROPERTIES_READ,
            tool_names::CUSTOM_PROPERTIES_WRITE,
            tool_names::CREATE_REPOSITORY_RULESET,
        ] {
            assert_eq!(
                infer_scope_for_baseline(
                    tool,
                    &json!({"level": "organization", "org": "github"}),
                    ""
                ),
                "github",
                "{tool} should infer organization scope"
            );
            assert_eq!(
                infer_scope_for_baseline(
                    tool,
                    &json!({"level": "enterprise", "enterprise": "github-enterprise"}),
                    ""
                ),
                "github-enterprise",
                "{tool} should infer enterprise scope"
            );
        }
    }

    #[test]
    fn infer_scope_for_baseline_preserves_governance_aliases() {
        let ctx = PolicyContext::default();
        let tool = tool_names::CUSTOM_PROPERTIES_READ;
        for (args, scope) in [
            (
                json!({"level": "organization", "organization_name": "github"}),
                "github",
            ),
            (
                json!({"level": "organization", "org": "", "organization_name": "github"}),
                "github",
            ),
            (
                json!({"level": "enterprise", "enterprise_name": "ent"}),
                "ent",
            ),
            (
                json!({
                    "level": "organization",
                    "organization_name": "github",
                    "owner": "octocat",
                    "repo": "hello-world"
                }),
                "github",
            ),
            (
                json!({"owner": "octocat", "repo": "hello-world"}),
                "octocat/hello-world",
            ),
            (
                json!({"level": "organization", "owner": "octocat", "repo": "hello-world"}),
                "octocat/hello-world",
            ),
            (
                json!({"level": "enterprise", "owner": "octocat", "repo": "hello-world"}),
                "octocat/hello-world",
            ),
        ] {
            let repo_id = extract_repo_id(&args);
            let _guard = labels::backend::cache_repo_visibility_for_tests(&repo_id, true);
            for tool in [
                tool_names::REPOSITORY_RULESET_READ,
                tool,
                tool_names::CUSTOM_PROPERTIES_WRITE,
                tool_names::CREATE_REPOSITORY_RULESET,
            ] {
                assert_eq!(
                    infer_scope_for_baseline(tool, &args, &repo_id),
                    scope,
                    "{tool} baseline"
                );
                let output = build_label_resource_output(
                    &LabelResourceInput {
                        tool_name: tool.to_string(),
                        tool_args: args.clone(),
                    },
                    &ctx,
                );
                assert_eq!(
                    &*output.resource.secrecy,
                    &[format!("private:{scope}")],
                    "{tool} resource secrecy"
                );
                assert_eq!(
                    &*output.resource.integrity,
                    labels::writer_integrity(scope, &ctx),
                    "{tool} resource integrity"
                );

                let input = LabelResponseInput {
                    tool_name: tool.to_string(),
                    tool_args: args.clone(),
                    tool_result: json!({"id": 1}),
                };
                let mut items = Vec::new();
                assert!(matches!(
                    apply_singleton_fallback_if_needed(&input, &ctx, &mut items),
                    FallbackAction::ContinueProcessing
                ));
                assert_eq!(items.len(), 1, "{tool} singleton count");
                assert_eq!(
                    &*items[0].labels.secrecy,
                    &[format!("private:{scope}")],
                    "{tool} singleton secrecy"
                );
                assert_eq!(
                    &*items[0].labels.integrity,
                    labels::writer_integrity(scope, &ctx),
                    "{tool} singleton integrity"
                );
            }
        }
    }

    #[test]
    fn codespace_lifecycle_integrity_preserved_after_baseline() {
        let ctx = PolicyContext::default();
        let tool_args = json!({});
        for tool in &[
            "create_codespace",
            "update_codespace",
            "delete_codespace",
            "stop_codespace",
        ] {
            let (_, integrity, _) = labels::apply_tool_labels(
                tool,
                &tool_args,
                "",
                vec![],
                vec![],
                String::new(),
                &ctx,
            );
            let baseline_scope = infer_scope_for_baseline(tool, &tool_args, "");
            let after_baseline =
                labels::ensure_integrity_baseline(&baseline_scope, &integrity, &ctx);

            assert_eq!(
                after_baseline,
                labels::writer_integrity(scope_names::USER, &ctx),
                "{tool} integrity should remain user writer-scoped after baseline enforcement"
            );
        }
    }

    #[test]
    fn scope_sensitive_secret_and_variable_integrity_preserved_after_baseline() {
        let ctx = PolicyContext::default();
        let org_args = json!({ "org": "github" });
        let user_args = json!({});

        for tool in &[
            "set_secret",
            "delete_secret",
            "set_variable",
            "delete_variable",
        ] {
            let (_, integrity, _) =
                labels::apply_tool_labels(tool, &org_args, "", vec![], vec![], String::new(), &ctx);
            let baseline_scope = infer_scope_for_baseline(tool, &org_args, "");
            let after_baseline =
                labels::ensure_integrity_baseline(&baseline_scope, &integrity, &ctx);

            assert_eq!(
                after_baseline,
                labels::writer_integrity(scope_names::GITHUB, &ctx),
                "{tool} integrity should remain org writer-scoped after baseline enforcement"
            );
        }

        for tool in &["set_secret", "delete_secret"] {
            let (_, integrity, _) = labels::apply_tool_labels(
                tool,
                &user_args,
                "",
                vec![],
                vec![],
                String::new(),
                &ctx,
            );
            let baseline_scope = infer_scope_for_baseline(tool, &user_args, "");
            let after_baseline =
                labels::ensure_integrity_baseline(&baseline_scope, &integrity, &ctx);

            assert_eq!(
                after_baseline,
                labels::writer_integrity(scope_names::USER, &ctx),
                "{tool} integrity should remain user writer-scoped after baseline enforcement"
            );
        }
    }

    #[test]
    fn group_and_task_reads_preserve_resource_labels_on_text_responses() {
        let ctx = PolicyContext::default();
        for tool in [
            tool_names::LIST_AUTOMATION_GROUPS,
            tool_names::GET_AUTOMATION_GROUP,
            tool_names::GET_COPILOT_TASK_STATUS,
        ] {
            let input = LabelResponseInput {
                tool_name: tool.to_owned(),
                tool_args: json!({}),
                tool_result: json!({"content": [{"type": "text", "text": "not found"}]}),
            };
            let mut items = vec![];
            assert!(matches!(
                apply_singleton_fallback_if_needed(&input, &ctx, &mut items),
                FallbackAction::SkipLabeling
            ));
            assert!(items.is_empty());
        }
    }

    #[test]
    fn build_label_resource_output_covers_automation_operations() {
        let ctx = PolicyContext::default();
        let repo_id = "automation-pipeline-owner/automation-pipeline-repo";
        let cases = [
            (tool_names::CREATE_AUTOMATION, "write", false),
            (tool_names::CREATE_AUTOMATION_GROUP, "write", false),
            (tool_names::DELETE_AUTOMATION, "write", false),
            (tool_names::RUN_AUTOMATION, "write", false),
            (tool_names::UPDATE_AUTOMATION, "read-write", true),
            (tool_names::ADD_AUTOMATION_TO_GROUP, "read-write", false),
            (
                tool_names::REMOVE_AUTOMATION_FROM_GROUP,
                "read-write",
                false,
            ),
            (tool_names::GET_AUTOMATION, "read", true),
            (tool_names::GET_AUTOMATION_GROUP, "read", true),
            (tool_names::LIST_AUTOMATION_GROUPS, "read", true),
            (tool_names::GET_AUTOMATION_REVISION, "read", true),
            (tool_names::LIST_AUTOMATION_REVISIONS, "read", true),
            (tool_names::LIST_AUTOMATIONS, "read", true),
            (
                tool_names::GET_AUTOMATIONS_CONFIGURATION_FOR_REPOSITORY,
                "read",
                false,
            ),
            (tool_names::LIST_AVAILABLE_AUTOMATION_TOOLS, "read", false),
            (
                tool_names::LIST_AVAILABLE_AUTOMATION_TRIGGERS,
                "read",
                false,
            ),
        ];

        for private in [false, true] {
            let _guard = labels::backend::cache_repo_visibility_for_tests(repo_id, private);
            for (tool_name, operation, personal) in cases {
                let output = build_label_resource_output(
                    &LabelResourceInput {
                        tool_name: tool_name.to_string(),
                        tool_args: json!({
                            "owner": "automation-pipeline-owner",
                            "repo": "automation-pipeline-repo",
                            "automation_id": "automation-123",
                        }),
                    },
                    &ctx,
                );
                let mut expected_secrecy = if private {
                    labels::private_scope_label(repo_id)
                } else {
                    vec![]
                };
                if personal {
                    expected_secrecy.extend(labels::private_user_label());
                }
                let expected_integrity = if operation == "read" {
                    labels::reader_integrity(repo_id, &ctx)
                } else {
                    labels::writer_integrity(repo_id, &ctx)
                };

                assert_eq!(output.operation, operation, "{tool_name}");
                assert_eq!(
                    output.resource.secrecy, expected_secrecy,
                    "{tool_name}, private={private}"
                );
                assert_eq!(output.resource.integrity, expected_integrity, "{tool_name}");
                assert_eq!(
                    output.resource.description,
                    format!("{tool_name}:{repo_id}/automation-123"),
                    "{tool_name}"
                );
            }
        }
    }

    #[test]
    fn security_alert_updates_are_repo_scoped_writes() {
        let ctx = PolicyContext::default();
        let repo_id = "security-alert-owner/security-alert-repo";
        for private in [false, true] {
            let _guard = labels::backend::cache_repo_visibility_for_tests(repo_id, private);
            for tool in [
                tool_names::UPDATE_CODE_SCANNING_ALERT,
                tool_names::UPDATE_DEPENDABOT_ALERT,
                tool_names::UPDATE_SECRET_SCANNING_ALERT,
            ] {
                let output = build_label_resource_output(
                    &LabelResourceInput {
                        tool_name: tool.to_string(),
                        tool_args: json!({
                            "owner": "security-alert-owner",
                            "repo": "security-alert-repo",
                            "alert_number": 42,
                            "state": "dismissed",
                        }),
                    },
                    &ctx,
                );
                assert_eq!(output.operation, "write", "{tool}");
                assert_eq!(
                    output.resource.secrecy,
                    if private {
                        labels::private_scope_label(repo_id)
                    } else {
                        vec![]
                    },
                    "{tool}, private={private}"
                );
                assert_eq!(
                    output.resource.integrity,
                    labels::writer_integrity(repo_id, &ctx),
                    "{tool}"
                );
            }
        }
    }

    #[test]
    fn build_label_resource_output_preserves_scope_sensitive_writer_integrity() {
        let ctx = PolicyContext::default();
        let cases = [
            (
                "set_secret",
                json!({ "org": "github" }),
                labels::writer_integrity(scope_names::GITHUB, &ctx),
            ),
            (
                "delete_secret",
                json!({}),
                labels::writer_integrity(scope_names::USER, &ctx),
            ),
            (
                "set_variable",
                json!({ "owner": "github" }),
                labels::writer_integrity(scope_names::GITHUB, &ctx),
            ),
        ];

        for (tool_name, tool_args, expected_integrity) in cases {
            let output = build_label_resource_output(
                &LabelResourceInput {
                    tool_name: tool_name.to_string(),
                    tool_args,
                },
                &ctx,
            );

            assert_eq!(output.operation, "write");
            assert_eq!(
                output.resource.integrity, expected_integrity,
                "{tool_name} should preserve scoped writer integrity through label_resource"
            );
        }
    }

    #[test]
    fn github_api_write_is_blocked_for_all_scopes_and_has_public_secrecy() {
        let ctx = PolicyContext::default();
        let cases = [
            json!({"owner": "octocat", "repo": "api-write-test"}),
            json!({"org": "octocat"}),
            json!({}),
            json!({"repo": "api-write-test"}),
            json!({"owner": null, "repo": "api-write-test"}),
            json!({"org": 123}),
        ];

        for tool_args in cases {
            let output = build_label_resource_output(
                &LabelResourceInput {
                    tool_name: tool_names::GITHUB_API_WRITE.to_string(),
                    tool_args: tool_args.clone(),
                },
                &ctx,
            );
            let repo_id = extract_repo_id(&tool_args);
            let blocked_scope = if repo_id.is_empty() {
                scope_names::GLOBAL
            } else {
                repo_id.as_str()
            };
            assert_eq!(output.operation, "write", "{tool_args}");
            assert!(output.resource.secrecy.is_empty(), "{tool_args}");
            assert_eq!(
                output.resource.integrity,
                blocked_integrity(blocked_scope, &ctx),
                "{tool_args}"
            );
        }
    }

    #[test]
    fn transfer_repository_integrity_is_blocked_after_ensure_baseline() {
        // Verify that the is_blocked_tool + blocked_integrity override logic produces
        // a "blocked:" tag, proving that ensure_integrity_baseline cannot raise it
        // back to "none:".
        let ctx = PolicyContext::default();
        let repo_id = "github/copilot";

        let tool_args = json!({
            "owner": "github",
            "repo": "copilot",
            "new_owner": "other-org"
        });

        let (_, integrity, _) = labels::apply_tool_labels(
            tool_names::TRANSFER_REPOSITORY,
            &tool_args,
            repo_id,
            vec![],
            vec![],
            String::new(),
            &ctx,
        );
        let baseline_scope =
            infer_scope_for_baseline(tool_names::TRANSFER_REPOSITORY, &tool_args, repo_id);
        let after_baseline = labels::ensure_integrity_baseline(&baseline_scope, &integrity, &ctx);

        // Simulate the is_blocked_tool override performed in label_resource
        let final_integrity = if tools::is_blocked_tool(tool_names::TRANSFER_REPOSITORY) {
            let scope = if repo_id.is_empty() {
                scope_names::GLOBAL
            } else {
                repo_id
            };
            blocked_integrity(scope, &ctx)
        } else {
            after_baseline
        };

        assert!(
            final_integrity.iter().any(|t| t.contains("blocked")),
            "transfer_repository must have blocked integrity after label_resource override; \
             got: {final_integrity:?}"
        );
    }

    #[test]
    fn parse_integrity_accepts_all_valid_values() {
        assert_eq!(parse_integrity("none"), Ok(MinIntegrity::None));
        assert_eq!(parse_integrity("unapproved"), Ok(MinIntegrity::Unapproved));
        assert_eq!(parse_integrity("approved"), Ok(MinIntegrity::Approved));
        assert_eq!(parse_integrity("merged"), Ok(MinIntegrity::Merged));
    }

    #[test]
    fn parse_integrity_accepts_mixed_case() {
        assert_eq!(parse_integrity("None"), Ok(MinIntegrity::None));
        assert_eq!(parse_integrity("APPROVED"), Ok(MinIntegrity::Approved));
        assert_eq!(parse_integrity("  merged  "), Ok(MinIntegrity::Merged));
    }

    #[test]
    fn parse_integrity_rejects_unknown_value() {
        let err = parse_integrity("superuser").expect_err("unknown value must be rejected");
        assert!(
            err.contains("must be one of"),
            "error should describe constraint: {err}"
        );
        assert!(
            err.contains(policy_integrity::ORDER_LOW_TO_HIGH_PIPED),
            "error should contain the full valid-options string \"{}\": {err}",
            policy_integrity::ORDER_LOW_TO_HIGH_PIPED
        );
    }

    #[test]
    fn scope_string_all_arms() {
        assert_eq!(scope_string(ScopeKind::All, None, None), POLICY_SCOPE_ALL);
        assert_eq!(
            scope_string(ScopeKind::Public, None, None),
            POLICY_SCOPE_PUBLIC
        );
        assert_eq!(
            scope_string(ScopeKind::Owner, Some("octocat"), None),
            "octocat"
        );
        assert_eq!(scope_string(ScopeKind::Owner, None, None), "");
        assert_eq!(scope_string(ScopeKind::Repo, Some("o"), Some("r")), "o/r");
        assert_eq!(scope_string(ScopeKind::Repo, None, None), "");
        assert_eq!(
            scope_string(ScopeKind::RepoPrefix, Some("o"), Some("pfx")),
            "o/pfx*"
        );
        assert_eq!(scope_string(ScopeKind::RepoPrefix, None, None), "");
    }
}
