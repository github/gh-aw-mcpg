//! Fixture crate.
mod helpers;

use serde_json::Value;

pub fn tool_kind(name: &str) -> &'static str {
    match name {
        "list_issues" => "read",
        "get_issue" => "read",
        "search_code" => "read",
        "list_pulls" => "read",
        "get_pull" => "read",
        "list_tags" => "read",
        _ => "unknown",
    }
}

pub fn summarize(value: &Value) -> Option<String> {
    let title = value.get("title")?.as_str()?;
    let number = value.get("number")?.as_u64()?;
    let state = value.get("state")?.as_str()?;
    let user = value.get("user")?.get("login")?.as_str()?;
    Some(format!("{title} {number} {state} {user}"))
}

fn label<'a>(input: &'a str) -> &'a str {
    let quote = '\'';
    let raw = r#"a "quoted" } brace"#;
    /* nested /* comment { */ still comment } */
    if input.starts_with(quote) || raw.is_empty() {
        return input;
    }
    input
}

#[cfg(test)]
mod tests {
    #[test]
    fn hidden_test_fn() {
        assert_eq!(super::label("x"), "x");
    }
}
