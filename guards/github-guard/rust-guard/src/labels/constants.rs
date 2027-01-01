//! Label and configuration constants
//!
//! This module contains all constant values used throughout the labeling system.

/// Returns true if `raw`, after trimming, matches any value case-insensitively.
pub(crate) fn matches_any_ci(raw: &str, values: &[&str]) -> bool {
    let raw = raw.trim();
    values.iter().any(|value| raw.eq_ignore_ascii_case(value))
}

/// GitHub author associations grouped by their initial integrity level.
pub(crate) enum AuthorAssociation {
    Writer,
    Reader,
    Unknown,
}

impl AuthorAssociation {
    pub(crate) fn parse(raw: &str) -> Self {
        if matches_any_ci(raw, &["OWNER", "MEMBER", "COLLABORATOR"]) {
            Self::Writer
        } else if matches_any_ci(raw, &["CONTRIBUTOR", "FIRST_TIME_CONTRIBUTOR", "NONE"]) {
            Self::Reader
        } else {
            // FIRST_TIMER intentionally receives no initial integrity, like unknown values.
            Self::Unknown
        }
    }
}

/// Common label string constants to ensure consistency across the codebase
pub mod label_constants {
    pub const NONE: &str = "none";
    #[cfg(test)]
    pub const SECRET: &str = "secret";
    pub const PRIVATE_USER: &str = "private:user";
    pub const PRIVATE_BASE: &str = "private";
    pub const READER_PREFIX: &str = "unapproved:";
    pub const WRITER_PREFIX: &str = "approved:";
    pub const MERGED_PREFIX: &str = "merged:";
    pub const NONE_PREFIX: &str = "none:";
    pub const BLOCKED_PREFIX: &str = "blocked:";
    pub const BLOCKED_BASE: &str = "blocked";
    pub const READER_BASE: &str = "unapproved";
    pub const WRITER_BASE: &str = "approved";
    pub const MERGED_BASE: &str = "merged";
    pub const PRIVATE_PREFIX: &str = "private:";
}

/// Canonical policy-facing integrity level tokens.
pub mod policy_integrity {
    pub const NONE: &str = "none";
    pub const UNAPPROVED: &str = "unapproved";
    pub const APPROVED: &str = "approved";
    pub const MERGED: &str = "merged";

    #[cfg(test)]
    pub const ORDER_HIGH_TO_LOW: [&str; 4] = [MERGED, APPROVED, UNAPPROVED, NONE];
    /// Low-to-high order joined with `|`, ready for use in error messages.
    pub const ORDER_LOW_TO_HIGH_PIPED: &str = "none|unapproved|approved|merged";
}

#[cfg(test)]
mod tests {
    use super::{
        desc_default, desc_prefix, field_names, method_values, owner_types, policy_integrity,
        tool_names, ORG_FIELD_ALIASES, SENSITIVE_PATH_PREFIXES, UI_GET_ACCESS_SENSITIVE_METHODS,
        UI_GET_GITHUB_APPROVED_METHODS, UI_GET_REPO_SCOPED_METHODS, UNKNOWN_LABEL_FALLBACK,
        URL_FALLBACK_FIELDS,
    };

    /// Ensures ORDER_LOW_TO_HIGH_PIPED stays in sync with ORDER_HIGH_TO_LOW.
    /// If a new integrity level is added or reordered, this test will catch the drift.
    #[test]
    fn order_low_to_high_piped_matches_order_high_to_low() {
        let derived: String = policy_integrity::ORDER_HIGH_TO_LOW
            .iter()
            .rev()
            .copied()
            .collect::<Vec<_>>()
            .join("|");
        assert_eq!(
            derived,
            policy_integrity::ORDER_LOW_TO_HIGH_PIPED,
            "ORDER_LOW_TO_HIGH_PIPED is out of sync with ORDER_HIGH_TO_LOW"
        );
    }

    #[test]
    fn description_prefixes_match_canonical_values() {
        assert_eq!(desc_prefix::REPO, "repo:");
        assert_eq!(desc_prefix::PR, "pr:");
        assert_eq!(desc_prefix::ISSUE, "issue:");
        assert_eq!(desc_prefix::COMMIT, "commit:");
        assert_eq!(desc_prefix::RELEASE, "release:");
        assert_eq!(desc_prefix::GIST, "gist:");
        assert_eq!(desc_prefix::NOTIFICATION, "notification:");
        assert_eq!(field_names::METHOD, "method");
        assert_eq!(field_names::IS_ERROR, "isError");
        assert_eq!(field_names::COMMENT_NODE_ID, "commentNodeID");
        assert_eq!(field_names::PUBLIC, "public");
        assert_eq!(field_names::ID, "id");
        assert_eq!(field_names::TAG_NAME, "tag_name");
        assert_eq!(field_names::TYPE, "type");
        assert_eq!(field_names::VISIBILITY, "visibility");
        assert_eq!(field_names::PATH, "path");
        assert_eq!(field_names::CONTENT, "content");
        assert_eq!(field_names::RESOURCE, "resource");
        assert_eq!(field_names::STRUCTURED_CONTENT, "structuredContent");
        assert_eq!(field_names::TEXT, "text");
        assert_eq!(field_names::TEXT_CONTENT_TYPE, "text");
        assert_eq!(owner_types::ORGANIZATION, "Organization");
        assert_eq!(owner_types::USER, "User");
        assert_eq!(UNKNOWN_LABEL_FALLBACK, "unknown");
    }

    #[test]
    fn default_descriptions_match_canonical_values() {
        assert_eq!(desc_default::REPOSITORY, "repository");
        assert_eq!(desc_default::PULL_REQUEST, "pull_request");
        assert_eq!(desc_default::ISSUE, "issue");
        assert_eq!(desc_default::COMMIT, "commit");
        assert_eq!(desc_default::FILE_CONTENTS, "file_contents");
        assert_eq!(desc_default::RELEASE, "release");
        assert_eq!(desc_default::NOTIFICATION, "notification");
        assert_eq!(desc_default::GIST, "gist");
    }

    #[test]
    fn sensitive_path_prefixes_include_workflows() {
        assert_eq!(SENSITIVE_PATH_PREFIXES, &[".github/workflows/"]);
    }

    #[test]
    fn url_fallback_fields_are_ordered_by_specificity() {
        assert_eq!(URL_FALLBACK_FIELDS, &["repository_url", "html_url", "url"]);
    }

    #[test]
    fn org_field_aliases_are_canonical() {
        assert_eq!(
            ORG_FIELD_ALIASES,
            &["org", "org_name", "organization", "organization_name"]
        );
    }

    #[test]
    fn method_and_issue_mutation_constants_match_canonical_values() {
        assert_eq!(method_values::GET, "get");
        assert_eq!(method_values::GET_COMMENTS, "get_comments");
        assert_eq!(method_values::GET_REVIEWS, "get_reviews");
        assert_eq!(method_values::GET_REVIEW_COMMENTS, "get_review_comments");
        assert_eq!(method_values::GET_COMMITS, "get_commits");
        assert_eq!(method_values::GET_FILES, "get_files");
        assert_eq!(method_values::GET_DIFF, "get_diff");
        assert_eq!(method_values::GET_CHECK_RUNS, "get_check_runs");
        assert_eq!(method_values::GET_STATUS, "get_status");
        assert_eq!(method_values::GET_LABELS, "get_labels");
        assert_eq!(method_values::GET_SUB_ISSUES, "get_sub_issues");
        assert_eq!(tool_names::CLOSE_ISSUE, "close_issue");
        assert_eq!(tool_names::REOPEN_ISSUE, "reopen_issue");
        assert_eq!(tool_names::LOCK_ISSUE, "lock_issue");
        assert_eq!(tool_names::UNLOCK_ISSUE, "unlock_issue");
        assert_eq!(tool_names::UNLOCK_PULL_REQUEST, "unlock_pull_request");
        assert_eq!(tool_names::TRANSFER_ISSUE, "transfer_issue");
        assert_eq!(tool_names::UNPIN_ISSUE, "unpin_issue");
        assert_eq!(tool_names::UPDATE_ISSUE_ASSIGNEES, "update_issue_assignees");
        assert_eq!(tool_names::UPDATE_ISSUE_BODY, "update_issue_body");
        assert_eq!(tool_names::UPDATE_ISSUE_COMMENT, "update_issue_comment");
        assert_eq!(tool_names::UPDATE_ISSUE_LABELS, "update_issue_labels");
        assert_eq!(tool_names::UPDATE_ISSUE_MILESTONE, "update_issue_milestone");
        assert_eq!(tool_names::UPDATE_ISSUE_STATE, "update_issue_state");
        assert_eq!(tool_names::UPDATE_ISSUE_TITLE, "update_issue_title");
        assert_eq!(tool_names::UPDATE_ISSUE_TYPE, "update_issue_type");
    }

    #[test]
    fn dispatch_constants_match_canonical_values() {
        assert_eq!(tool_names::ACTIONS_GET, "actions_get");
        assert_eq!(tool_names::ACTIONS_LIST, "actions_list");
        assert_eq!(tool_names::ACTIONS_RUN_TRIGGER, "actions_run_trigger");
        assert_eq!(tool_names::UI_GET, "ui_get");
        assert_eq!(tool_names::CREATE_BRANCH, "create_branch");
        assert_eq!(tool_names::CREATE_OR_UPDATE_FILE, "create_or_update_file");
        assert_eq!(tool_names::CREATE_RELEASE, "create_release");
        assert_eq!(tool_names::DELETE_FILE, "delete_file");
        assert_eq!(tool_names::DELETE_ISSUE, "delete_issue");
        assert_eq!(tool_names::DELETE_WORKFLOW_RUN, "delete_workflow_run");
        assert_eq!(tool_names::GET_COMMIT, "get_commit");
        assert_eq!(tool_names::LABEL_WRITE, "label_write");
        assert_eq!(tool_names::PUSH_FILES, "push_files");
        assert_eq!(tool_names::RUN_WORKFLOW, "run_workflow");
        assert_eq!(tool_names::SEARCH_REPOSITORIES, "search_repositories");
        assert_eq!(tool_names::SEARCH_CODE, "search_code");
        assert_eq!(
            tool_names::SEARCH_CODE_FF_FIELDS_PARAM,
            "search_code_ff_fields_param"
        );
        assert_eq!(tool_names::LIST_ISSUES, "list_issues");
        assert_eq!(
            tool_names::LIST_ISSUES_FF_FIELDS_PARAM,
            "list_issues_ff_fields_param"
        );
        assert_eq!(tool_names::SEARCH_ISSUES, "search_issues");
        assert_eq!(
            tool_names::SEARCH_ISSUES_FF_FIELDS_PARAM,
            "search_issues_ff_fields_param"
        );
        assert_eq!(
            tool_names::LIST_PULL_REQUESTS_FF_FIELDS_PARAM,
            "list_pull_requests_ff_fields_param"
        );
        assert_eq!(tool_names::SEARCH_PULL_REQUESTS, "search_pull_requests");
        assert_eq!(
            tool_names::SEARCH_PULL_REQUESTS_FF_FIELDS_PARAM,
            "search_pull_requests_ff_fields_param"
        );
        assert_eq!(
            tool_names::LIST_COMMITS_FF_FIELDS_PARAM,
            "list_commits_ff_fields_param"
        );
        assert_eq!(
            tool_names::GET_FILE_CONTENTS_FF_FIELDS_PARAM,
            "get_file_contents_ff_fields_param"
        );
        assert_eq!(
            tool_names::LIST_RELEASES_FF_FIELDS_PARAM,
            "list_releases_ff_fields_param"
        );
        assert_eq!(tool_names::GET_LATEST_RELEASE, "get_latest_release");
        assert_eq!(tool_names::GET_RELEASE_BY_TAG, "get_release_by_tag");
        assert_eq!(tool_names::LIST_NOTIFICATIONS, "list_notifications");
        assert_eq!(tool_names::CREATE_CODESPACE, "create_codespace");
        assert_eq!(tool_names::UPDATE_CODESPACE, "update_codespace");
        assert_eq!(tool_names::DELETE_CODESPACE, "delete_codespace");
        assert_eq!(tool_names::STOP_CODESPACE, "stop_codespace");
        assert_eq!(tool_names::REBUILD_CODESPACE, "rebuild_codespace");
        assert_eq!(
            tool_names::UPDATE_CODESPACE_PORT_VISIBILITY,
            "update_codespace_port_visibility"
        );
        assert_eq!(tool_names::DELETE_GIST, "delete_gist");
        assert_eq!(tool_names::RENAME_GIST, "rename_gist");
        assert_eq!(tool_names::ADD_DEPLOY_KEY, "add_deploy_key");
        assert_eq!(tool_names::DELETE_DEPLOY_KEY, "delete_deploy_key");
        assert_eq!(
            tool_names::GET_NOTIFICATION_DETAILS,
            "get_notification_details"
        );
        assert_eq!(
            tool_names::REPOSITORY_RULESET_READ,
            "repository_ruleset_read"
        );
        assert_eq!(tool_names::CUSTOM_PROPERTIES_READ, "custom_properties_read");
        assert_eq!(
            tool_names::CUSTOM_PROPERTIES_WRITE,
            "custom_properties_write"
        );
        assert_eq!(
            tool_names::CREATE_REPOSITORY_RULESET,
            "create_repository_ruleset"
        );
        assert_eq!(tool_names::LIST_AUTOMATIONS, "list_automations");
        assert_eq!(tool_names::GET_AUTOMATION, "get_automation");
        assert_eq!(
            tool_names::LIST_AUTOMATION_REVISIONS,
            "list_automation_revisions"
        );
        assert_eq!(
            tool_names::GET_AUTOMATION_REVISION,
            "get_automation_revision"
        );
        assert_eq!(
            tool_names::LIST_AVAILABLE_AUTOMATION_TOOLS,
            "list_available_automation_tools"
        );
        assert_eq!(
            tool_names::LIST_AVAILABLE_AUTOMATION_TRIGGERS,
            "list_available_automation_triggers"
        );
        assert_eq!(
            tool_names::GET_AUTOMATIONS_CONFIGURATION_FOR_REPOSITORY,
            "get_automations_configuration_for_repository"
        );
        assert_eq!(tool_names::CREATE_AUTOMATION, "create_automation");
        assert_eq!(tool_names::UPDATE_AUTOMATION, "update_automation");
        assert_eq!(tool_names::DELETE_AUTOMATION, "delete_automation");
        assert_eq!(tool_names::RUN_AUTOMATION, "run_automation");
        assert_eq!(tool_names::SET_SECRET, "set_secret");
        assert_eq!(tool_names::DELETE_SECRET, "delete_secret");
        assert_eq!(tool_names::SET_VARIABLE, "set_variable");
        assert_eq!(tool_names::DELETE_VARIABLE, "delete_variable");
        assert_eq!(tool_names::GITHUB_API_WRITE, "github_api_write");
        assert_eq!(tool_names::LIST_GISTS, "list_gists");
        assert_eq!(tool_names::GET_GIST, "get_gist");
        assert_eq!(tool_names::DELETE_GIST, "delete_gist");
        assert_eq!(tool_names::RENAME_GIST, "rename_gist");
        assert_eq!(tool_names::CREATE_CODESPACE, "create_codespace");
        assert_eq!(tool_names::UPDATE_CODESPACE, "update_codespace");
        assert_eq!(tool_names::DELETE_CODESPACE, "delete_codespace");
        assert_eq!(tool_names::STOP_CODESPACE, "stop_codespace");
        assert_eq!(tool_names::ADD_DEPLOY_KEY, "add_deploy_key");
        assert_eq!(tool_names::DELETE_DEPLOY_KEY, "delete_deploy_key");
        assert_eq!(tool_names::LIST_PROJECT_ITEMS, "list_project_items");
        assert_eq!(tool_names::PROJECTS_LIST, "projects_list");
        assert_eq!(tool_names::ARCHIVE_REPOSITORY, "archive_repository");
        assert_eq!(tool_names::UNARCHIVE_REPOSITORY, "unarchive_repository");
        assert_eq!(tool_names::RENAME_REPOSITORY, "rename_repository");
        assert_eq!(tool_names::TRANSFER_REPOSITORY, "transfer_repository");
        assert_eq!(tool_names::ADD_GPG_KEY, "add_gpg_key");
        assert_eq!(tool_names::ADD_SSH_KEY, "add_ssh_key");
        assert_eq!(tool_names::DELETE_GPG_KEY, "delete_gpg_key");
        assert_eq!(tool_names::DELETE_SSH_KEY, "delete_ssh_key");
        assert_eq!(tool_names::DISABLE_WORKFLOW, "disable_workflow");
        assert_eq!(tool_names::ENABLE_WORKFLOW, "enable_workflow");
        assert_eq!(tool_names::SYNC_FORK, "sync_fork");
        assert_eq!(tool_names::CREATE_AGENT_TASK, "create_agent_task");
        assert_eq!(tool_names::LIST_PROJECTS, "list_projects");
        assert_eq!(tool_names::ENABLE_TOOLSET, "enable_toolset");
        assert_eq!(
            tool_names::ENABLE_PULL_REQUEST_AUTO_MERGE,
            "enable_pull_request_auto_merge"
        );
        assert_eq!(tool_names::ISSUE_DEPENDENCY_READ, "issue_dependency_read");
        assert_eq!(tool_names::LIST_ISSUE_TYPES, "list_issue_types");
        assert_eq!(tool_names::LIST_ISSUE_FIELDS, "list_issue_fields");
        assert_eq!(
            tool_names::LIST_REPOSITORY_SECURITY_ADVISORIES,
            "list_repository_security_advisories"
        );
        assert_eq!(
            tool_names::LIST_REPOSITORY_COLLABORATORS,
            "list_repository_collaborators"
        );
        assert_eq!(tool_names::SEARCH_USERS, "search_users");
        assert_eq!(tool_names::SEARCH_ORGS, "search_orgs");
        assert_eq!(tool_names::GRAPHQL_ORGANIZATION, "graphql_organization");
        assert_eq!(
            UI_GET_REPO_SCOPED_METHODS,
            &["labels", "milestones", "branches"]
        );
        assert_eq!(
            UI_GET_GITHUB_APPROVED_METHODS,
            &["issue_types", "issue_fields"]
        );
        assert_eq!(UI_GET_ACCESS_SENSITIVE_METHODS, &["assignees", "reviewers"]);
    }
}

/// Canonical *reserved* scope token strings used for baseline and integrity scoping.
///
/// These are the three well-known, fixed scope tokens that represent broad resource
/// categories (org-level, user-level, and cross-repo). Other scopes exist at runtime
/// (e.g. `owner` or `owner/repo` for concrete repositories) — those are constructed
/// dynamically and are not represented here.
/// Using constants avoids silent typos (e.g. "Github") that produce wrong DIFC labels
/// with no compiler error.
pub mod scope_names {
    /// Owner-scoped policy (GitHub-org-level resources)
    pub const GITHUB: &str = "github";
    /// User-scoped policy (personal resources)
    pub const USER: &str = "user";
    /// Global-scoped policy (cross-repo / no specific owner)
    pub const GLOBAL: &str = "global";
}

/// Field name constants for JSON extraction
pub mod field_names {
    pub const OWNER: &str = "owner";
    pub const REPO: &str = "repo";
    pub const LEVEL: &str = "level";
    pub const ORGANIZATION: &str = "organization";
    pub const ORGANIZATION_NAME: &str = "organization_name";
    pub const ENTERPRISE: &str = "enterprise";
    pub const ISSUE_NUMBER: &str = "issue_number";
    pub const PULL_NUMBER: &str = "pull_number";
    pub const PULL_NUMBER_CAMEL: &str = "pullNumber";
    pub const SHA: &str = "sha";
    pub const MERGED_AT: &str = "merged_at";
    pub const MERGED: &str = "merged";
    pub const METHOD: &str = "method";
    // Commonly accessed response fields
    pub const FULL_NAME: &str = "full_name";
    pub const FULL_NAME_CAMEL: &str = "fullName";
    pub const NUMBER: &str = "number";
    pub const PUBLIC: &str = "public";
    pub const PRIVATE: &str = "private";
    pub const IS_PRIVATE: &str = "is_private";
    pub const IS_PRIVATE_CAMEL: &str = "isPrivate";
    pub const VISIBILITY: &str = "visibility";
    pub const AUTHOR_ASSOCIATION: &str = "author_association";
    pub const AUTHOR_ASSOCIATION_CAMEL: &str = "authorAssociation";
    pub const LOGIN: &str = "login";
    pub const IS_ERROR: &str = "isError";
    pub const COMMENT_NODE_ID: &str = "commentNodeID";
    pub const ID: &str = "id";
    pub const TAG_NAME: &str = "tag_name";
    pub const NAME: &str = "name";
    pub const PATH: &str = "path";
    pub const CONTENT: &str = "content";
    pub const RESOURCE: &str = "resource";
    pub const STRUCTURED_CONTENT: &str = "structuredContent";
    pub const TEXT: &str = "text";
    pub const TEXT_CONTENT_TYPE: &str = "text";
    pub const TYPE: &str = "type";
}

/// Canonical method values for read-style dispatch tools.
pub mod method_values {
    pub const GET: &str = "get";
    pub const GET_COMMENTS: &str = "get_comments";
    pub const GET_REVIEWS: &str = "get_reviews";
    pub const GET_REVIEW_COMMENTS: &str = "get_review_comments";
    pub const GET_COMMITS: &str = "get_commits";
    pub const GET_FILES: &str = "get_files";
    pub const GET_DIFF: &str = "get_diff";
    pub const GET_CHECK_RUNS: &str = "get_check_runs";
    pub const GET_STATUS: &str = "get_status";
    pub const GET_LABELS: &str = "get_labels";
    pub const GET_SUB_ISSUES: &str = "get_sub_issues";
}

/// Fallback identifier used in labels when a response item lacks an expected field.
pub const UNKNOWN_LABEL_FALLBACK: &str = "unknown";

/// Canonical GitHub repository `owner.type` values.
pub mod owner_types {
    pub const ORGANIZATION: &str = "Organization";
    pub const USER: &str = "User";
}

/// Canonical repo `visibility` field string values, used to avoid silent
/// typos when matching against the visibility string returned by the API.
pub mod visibility_values {
    pub const PRIVATE: &str = "private";
    pub const INTERNAL: &str = "internal";
    pub const PUBLIC: &str = "public";
}

/// Canonical description prefix strings used in `ResourceLabels::description`.
/// Using constants prevents silent typos that produce wrong DIFC descriptions.
pub mod desc_prefix {
    pub const REPO: &str = "repo:";
    pub const PR: &str = "pr:";
    pub const ISSUE: &str = "issue:";
    pub const COMMIT: &str = "commit:";
    pub const RELEASE: &str = "release:";
    pub const GIST: &str = "gist:";
    pub const NOTIFICATION: &str = "notification:";
}

/// Canonical default descriptions used in `ResourceLabels::description`.
pub mod desc_default {
    pub const REPOSITORY: &str = "repository";
    pub const PULL_REQUEST: &str = "pull_request";
    pub const ISSUE: &str = "issue";
    pub const COMMIT: &str = "commit";
    pub const FILE_CONTENTS: &str = "file_contents";
    pub const RELEASE: &str = "release";
    pub const NOTIFICATION: &str = "notification";
    pub const GIST: &str = "gist";
}

/// Descriptions shared by pull-request sub-resource labels (files/diff vs. checks/status).
pub mod desc_pull_request {
    pub const CONTENT: &str = "pull-request-content";
    pub const STATUS: &str = "pull-request-status";
}

/// Sensitive file patterns for detecting secret-containing files
pub const SENSITIVE_FILE_PATTERNS: &[&str] = &[
    ".env",
    ".key",
    ".pem",
    ".p12",
    ".pfx",
    "id_rsa",
    "id_dsa",
    "id_ecdsa",
    "id_ed25519",
];

/// Sensitive keywords in filenames
pub const SENSITIVE_FILE_KEYWORDS: &[&str] = &["secret", "credential", "password", "token"];

/// Path prefixes always treated as sensitive because workflow definitions may
/// embed or reference secrets.
pub const SENSITIVE_PATH_PREFIXES: &[&str] = &[".github/workflows/"];

/// URL-bearing response fields used as fallbacks, ordered from most to least
/// specific.
pub const URL_FALLBACK_FIELDS: &[&str] = &["repository_url", "html_url", "url"];

/// Field names that may carry an explicit organization identifier across
/// different tool argument shapes (governance reads/writes and
/// scope-sensitive secret/variable writes). Centralized so both call sites
/// stay in sync if a new org-alias field is ever added.
pub const ORG_FIELD_ALIASES: &[&str] = &[
    "org",
    "org_name",
    field_names::ORGANIZATION,
    field_names::ORGANIZATION_NAME,
];

/// Enterprise identifiers accepted by governance tools, in lookup order.
pub const ENTERPRISE_FIELD_ALIASES: &[&str] = &[field_names::ENTERPRISE, "enterprise_name"];

/// Buffer size constants for backend calls
pub const SMALL_BUFFER_SIZE: usize = 256 * 1024; // 256KB
pub const MEDIUM_BUFFER_SIZE: usize = 512 * 1024; // 512KB

/// Maximum items to process per response to prevent WASM memory exhaustion
pub const MAX_ITEMS_PER_RESPONSE: usize = 100;

/// Canonical tool-name strings for the granular `*_read` sub-tools and their
/// non-granular legacy counterparts. Centralizing these prevents a typo in
/// any one copy (e.g. `"pull_requests_read"`) from silently breaking a
/// match arm or the `is_non_get_read_sub_method` skip-check, since these
/// are plain `&str` comparisons with no compiler-checked exhaustiveness.
pub mod tool_names {
    pub const PULL_REQUEST_ARTIFACT_READ: &str = "pull_request_artifact_read";
    pub const PULL_REQUEST_ARTIFACT_WRITE: &str = "pull_request_artifact_write";
    pub const PULL_REQUEST_READ: &str = "pull_request_read";
    pub const GET_PULL_REQUEST: &str = "get_pull_request";
    pub const ISSUE_READ: &str = "issue_read";
    pub const ISSUE_ARTIFACT_READ: &str = "issue_artifact_read";
    pub const ISSUE_ARTIFACT_WRITE: &str = "issue_artifact_write";
    pub const GET_ISSUE: &str = "get_issue";
    pub const CLOSE_ISSUE: &str = "close_issue";
    pub const REOPEN_ISSUE: &str = "reopen_issue";
    pub const LOCK_ISSUE: &str = "lock_issue";
    pub const UNLOCK_ISSUE: &str = "unlock_issue";
    pub const UNLOCK_PULL_REQUEST: &str = "unlock_pull_request";
    pub const TRANSFER_ISSUE: &str = "transfer_issue";
    pub const UNPIN_ISSUE: &str = "unpin_issue";
    pub const UPDATE_ISSUE_ASSIGNEES: &str = "update_issue_assignees";
    pub const UPDATE_ISSUE_BODY: &str = "update_issue_body";
    pub const UPDATE_ISSUE_COMMENT: &str = "update_issue_comment";
    pub const HIDE_ISSUE_COMMENT: &str = "hide_issue_comment";
    pub const UNHIDE_ISSUE_COMMENT: &str = "unhide_issue_comment";
    pub const HIDE_PULL_REQUEST_REVIEW_COMMENT: &str = "hide_pull_request_review_comment";
    pub const UNHIDE_PULL_REQUEST_REVIEW_COMMENT: &str = "unhide_pull_request_review_comment";
    pub const HIDE_PULL_REQUEST_REVIEW: &str = "hide_pull_request_review";
    pub const UNHIDE_PULL_REQUEST_REVIEW: &str = "unhide_pull_request_review";
    pub const UPDATE_ISSUE_LABELS: &str = "update_issue_labels";
    pub const UPDATE_ISSUE_MILESTONE: &str = "update_issue_milestone";
    pub const UPDATE_ISSUE_STATE: &str = "update_issue_state";
    pub const UPDATE_ISSUE_STATUS: &str = "update_issue_status";
    pub const UPDATE_ISSUE_TITLE: &str = "update_issue_title";
    pub const UPDATE_ISSUE_TYPE: &str = "update_issue_type";
    pub const LIST_PULL_REQUESTS: &str = "list_pull_requests";
    pub const LIST_PULL_REQUESTS_FF_FIELDS_PARAM: &str = "list_pull_requests_ff_fields_param";
    pub const GET_FILE_CONTENTS: &str = "get_file_contents";
    pub const GET_FILE_CONTENTS_FF_FIELDS_PARAM: &str = "get_file_contents_ff_fields_param";
    pub const GET_FILE_BLAME: &str = "get_file_blame";
    pub const GET_REPOSITORY_TREE: &str = "get_repository_tree";
    pub const GET_LABEL: &str = "get_label";
    pub const LIST_LABEL: &str = "list_label";
    pub const GET_COPILOT_SPACE: &str = "get_copilot_space";
    pub const GET_COPILOT_TASK_STATUS: &str = "get_copilot_task_status";
    pub const LIST_STARRED_REPOSITORIES: &str = "list_starred_repositories";
    pub const SEARCH_ORGS: &str = "search_orgs";
    pub const GRAPHQL_ORGANIZATION: &str = "graphql_organization";
    pub const GET_COMMIT: &str = "get_commit";
    pub const SEARCH_COMMITS: &str = "search_commits";
    pub const LIST_COMMITS: &str = "list_commits";
    pub const LIST_COMMITS_FF_FIELDS_PARAM: &str = "list_commits_ff_fields_param";
    pub const LIST_RELEASES: &str = "list_releases";
    pub const LIST_RELEASES_FF_FIELDS_PARAM: &str = "list_releases_ff_fields_param";
    pub const GET_LATEST_RELEASE: &str = "get_latest_release";
    pub const GET_RELEASE_BY_TAG: &str = "get_release_by_tag";
    pub const LIST_NOTIFICATIONS: &str = "list_notifications";
    pub const GET_NOTIFICATION_DETAILS: &str = "get_notification_details";
    pub const DISMISS_NOTIFICATION: &str = "dismiss_notification";
    pub const MARK_ALL_NOTIFICATIONS_READ: &str = "mark_all_notifications_read";
    pub const MANAGE_NOTIFICATION_SUBSCRIPTION: &str = "manage_notification_subscription";
    pub const MANAGE_REPOSITORY_NOTIFICATION_SUBSCRIPTION: &str =
        "manage_repository_notification_subscription";
    pub const SEARCH_REPOSITORIES: &str = "search_repositories";
    pub const SEARCH_CODE: &str = "search_code";
    pub const SEARCH_CODE_FF_FIELDS_PARAM: &str = "search_code_ff_fields_param";
    pub const LIST_ISSUES: &str = "list_issues";
    pub const LIST_ISSUES_FF_FIELDS_PARAM: &str = "list_issues_ff_fields_param";
    pub const SEARCH_ISSUES: &str = "search_issues";
    pub const SEARCH_ISSUES_FF_FIELDS_PARAM: &str = "search_issues_ff_fields_param";
    pub const SEARCH_PULL_REQUESTS: &str = "search_pull_requests";
    pub const SEARCH_PULL_REQUESTS_FF_FIELDS_PARAM: &str = "search_pull_requests_ff_fields_param";
    pub const REPOSITORY_RULESET_READ: &str = "repository_ruleset_read";
    pub const CUSTOM_PROPERTIES_READ: &str = "custom_properties_read";
    pub const CUSTOM_PROPERTIES_WRITE: &str = "custom_properties_write";
    pub const CREATE_REPOSITORY_RULESET: &str = "create_repository_ruleset";
    pub const LIST_AUTOMATIONS: &str = "list_automations";
    pub const GET_AUTOMATION: &str = "get_automation";
    pub const LIST_AUTOMATION_GROUPS: &str = "list_automation_groups";
    pub const GET_AUTOMATION_GROUP: &str = "get_automation_group";
    pub const CREATE_AUTOMATION_GROUP: &str = "create_automation_group";
    pub const ADD_AUTOMATION_TO_GROUP: &str = "add_automation_to_group";
    pub const REMOVE_AUTOMATION_FROM_GROUP: &str = "remove_automation_from_group";
    pub const LIST_AUTOMATION_REVISIONS: &str = "list_automation_revisions";
    pub const GET_AUTOMATION_REVISION: &str = "get_automation_revision";
    pub const LIST_AVAILABLE_AUTOMATION_TOOLS: &str = "list_available_automation_tools";
    pub const LIST_AVAILABLE_AUTOMATION_TRIGGERS: &str = "list_available_automation_triggers";
    pub const GET_AUTOMATIONS_CONFIGURATION_FOR_REPOSITORY: &str =
        "get_automations_configuration_for_repository";
    pub const CREATE_AUTOMATION: &str = "create_automation";
    pub const UPDATE_AUTOMATION: &str = "update_automation";
    pub const DELETE_AUTOMATION: &str = "delete_automation";
    pub const RUN_AUTOMATION: &str = "run_automation";
    pub const ACTIONS_GET: &str = "actions_get";
    pub const ACTIONS_LIST: &str = "actions_list";
    pub const ACTIONS_RUN_TRIGGER: &str = "actions_run_trigger";
    pub const UI_GET: &str = "ui_get";
    pub const CREATE_BRANCH: &str = "create_branch";
    pub const CREATE_OR_UPDATE_FILE: &str = "create_or_update_file";
    pub const CREATE_RELEASE: &str = "create_release";
    pub const DELETE_FILE: &str = "delete_file";
    pub const DELETE_ISSUE: &str = "delete_issue";
    pub const DELETE_WORKFLOW_RUN: &str = "delete_workflow_run";
    pub const LABEL_WRITE: &str = "label_write";
    pub const PUSH_FILES: &str = "push_files";
    pub const RUN_WORKFLOW: &str = "run_workflow";
    pub const DISCUSSION_COMMENT_WRITE: &str = "discussion_comment_write";
    pub const FIND_DUPLICATE: &str = "find_duplicate";
    pub const SET_SECRET: &str = "set_secret";
    pub const DELETE_SECRET: &str = "delete_secret";
    pub const SET_VARIABLE: &str = "set_variable";
    pub const DELETE_VARIABLE: &str = "delete_variable";
    pub const GITHUB_API_WRITE: &str = "github_api_write";
    pub const REMOVE_ISSUE_COMMENT_REACTION: &str = "remove_issue_comment_reaction";
    pub const REMOVE_ISSUE_REACTION: &str = "remove_issue_reaction";
    pub const REMOVE_PULL_REQUEST_REVIEW_COMMENT_REACTION: &str =
        "remove_pull_request_review_comment_reaction";
    pub const LIST_GISTS: &str = "list_gists";
    pub const GET_GIST: &str = "get_gist";
    pub const DELETE_GIST: &str = "delete_gist";
    pub const RENAME_GIST: &str = "rename_gist";
    pub const CREATE_CODESPACE: &str = "create_codespace";
    pub const UPDATE_CODESPACE: &str = "update_codespace";
    pub const DELETE_CODESPACE: &str = "delete_codespace";
    pub const STOP_CODESPACE: &str = "stop_codespace";
    pub const REBUILD_CODESPACE: &str = "rebuild_codespace";
    pub const UPDATE_CODESPACE_PORT_VISIBILITY: &str = "update_codespace_port_visibility";
    pub const ADD_DEPLOY_KEY: &str = "add_deploy_key";
    pub const DELETE_DEPLOY_KEY: &str = "delete_deploy_key";
    pub const LIST_PROJECT_ITEMS: &str = "list_project_items";
    pub const PROJECTS_LIST: &str = "projects_list";
    pub const ARCHIVE_REPOSITORY: &str = "archive_repository";
    pub const UNARCHIVE_REPOSITORY: &str = "unarchive_repository";
    pub const RENAME_REPOSITORY: &str = "rename_repository";
    pub const TRANSFER_REPOSITORY: &str = "transfer_repository";
    pub const GET_JOB_LOGS: &str = "get_job_logs";
    pub const STAR_REPOSITORY: &str = "star_repository";
    pub const UNSTAR_REPOSITORY: &str = "unstar_repository";
    pub const CREATE_REPOSITORY: &str = "create_repository";
    pub const DELETE_REPOSITORY: &str = "delete_repository";
    pub const FORK_REPOSITORY: &str = "fork_repository";
    pub const GET_DISCUSSION: &str = "get_discussion";
    pub const LIST_DISCUSSIONS: &str = "list_discussions";
    pub const GET_DISCUSSION_COMMENTS: &str = "get_discussion_comments";
    pub const LIST_DISCUSSION_CATEGORIES: &str = "list_discussion_categories";
    pub const CREATE_DISCUSSION: &str = "create_discussion";
    pub const EDIT_DISCUSSION: &str = "edit_discussion";
    pub const CANCEL_WORKFLOW_RUN: &str = "cancel_workflow_run";
    pub const FORCE_CANCEL_WORKFLOW_RUN: &str = "force_cancel_workflow_run";
    pub const RERUN_WORKFLOW_RUN: &str = "rerun_workflow_run";
    pub const RERUN_FAILED_JOBS: &str = "rerun_failed_jobs";
    pub const RERUN_WORKFLOW_JOB: &str = "rerun_workflow_job";
    pub const GET_CODE_SCANNING_ALERT: &str = "get_code_scanning_alert";
    pub const LIST_CODE_SCANNING_ALERTS: &str = "list_code_scanning_alerts";
    pub const LIST_CODE_QUALITY_FINDINGS: &str = "list_code_quality_findings";
    pub const UPDATE_CODE_SCANNING_ALERT: &str = "update_code_scanning_alert";
    pub const GET_DEPENDABOT_ALERT: &str = "get_dependabot_alert";
    pub const LIST_DEPENDABOT_ALERTS: &str = "list_dependabot_alerts";
    pub const UPDATE_DEPENDABOT_ALERT: &str = "update_dependabot_alert";
    pub const GET_SECRET_SCANNING_ALERT: &str = "get_secret_scanning_alert";
    pub const LIST_SECRET_SCANNING_ALERTS: &str = "list_secret_scanning_alerts";
    pub const UPDATE_SECRET_SCANNING_ALERT: &str = "update_secret_scanning_alert";
    pub const ADD_GPG_KEY: &str = "add_gpg_key";
    pub const ADD_SSH_KEY: &str = "add_ssh_key";
    pub const DELETE_GPG_KEY: &str = "delete_gpg_key";
    pub const DELETE_SSH_KEY: &str = "delete_ssh_key";
    pub const DISABLE_WORKFLOW: &str = "disable_workflow";
    pub const ENABLE_WORKFLOW: &str = "enable_workflow";
    pub const SYNC_FORK: &str = "sync_fork";
    pub const CREATE_AGENT_TASK: &str = "create_agent_task";
    pub const LIST_PROJECTS: &str = "list_projects";
    pub const ENABLE_TOOLSET: &str = "enable_toolset";
    pub const ENABLE_PULL_REQUEST_AUTO_MERGE: &str = "enable_pull_request_auto_merge";
    pub const ISSUE_DEPENDENCY_READ: &str = "issue_dependency_read";
    pub const LIST_ISSUE_TYPES: &str = "list_issue_types";
    pub const LIST_ISSUE_FIELDS: &str = "list_issue_fields";
    pub const LIST_REPOSITORY_SECURITY_ADVISORIES: &str = "list_repository_security_advisories";
    pub const LIST_ORG_REPOSITORY_SECURITY_ADVISORIES: &str =
        "list_org_repository_security_advisories";
    pub const LIST_GLOBAL_SECURITY_ADVISORIES: &str = "list_global_security_advisories";
    pub const GET_GLOBAL_SECURITY_ADVISORY: &str = "get_global_security_advisory";
    pub const LIST_REPOSITORY_COLLABORATORS: &str = "list_repository_collaborators";
    pub const SEARCH_USERS: &str = "search_users";
}

/// UI metadata methods that are scoped to a specific repository.
pub const UI_GET_REPO_SCOPED_METHODS: &[&str] = &["labels", "milestones", "branches"];

/// UI metadata methods treated as GitHub-controlled/project-level (not repo-scoped).
pub const UI_GET_GITHUB_APPROVED_METHODS: &[&str] = &["issue_types", "issue_fields"];

/// UI metadata methods that expose access-sensitive membership/reviewer data.
pub const UI_GET_ACCESS_SENSITIVE_METHODS: &[&str] = &["assignees", "reviewers"];

/// Secret-scanning alert tools that are always private:repo regardless of
/// repository visibility (may expose secret values).
#[cfg(test)]
pub const SECRET_SCANNING_ALERT_TOOLS: &[&str] = &[
    tool_names::LIST_SECRET_SCANNING_ALERTS,
    tool_names::GET_SECRET_SCANNING_ALERT,
];

/// Code-scanning and Dependabot alert tools that are always private:repo
/// regardless of repository visibility (security findings).
#[cfg(test)]
pub const CODE_SCANNING_DEPENDABOT_ALERT_TOOLS: &[&str] = &[
    tool_names::LIST_CODE_SCANNING_ALERTS,
    tool_names::GET_CODE_SCANNING_ALERT,
    tool_names::LIST_DEPENDABOT_ALERTS,
    tool_names::GET_DEPENDABOT_ALERT,
];
