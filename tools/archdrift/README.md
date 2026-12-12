# Architecture-drift analyzer

`go run ./tools/archdrift -family <utility|boundary|registry|typed>` runs the deterministic pre-analysis used by the four weekly architecture-drift workflows. It uses only the Go standard library and adds no runtime dependency.

Use `-out DIR` to write `<family>.json` and `<family>.md`; the Markdown report is printed to stdout when `-out` is omitted. Reports are deterministically sorted, contain stable candidate keys and locations, and show no more than five candidates per family. `-max` may lower that report limit to 1–5. `-commit` records the source revision.

The Go inventory is parsed with `go/ast`, excludes tests, generated files, tooling directories and tooling-only build tags, and records Go build constraints. Utility candidates are compared only within the same constraint cohort; boundary references are resolved only when a declaration is unambiguous in that cohort. Interactions across differing nonempty build constraints may therefore be missed.

Rust is analyzed with an in-repository tokenizer and balanced-delimiter scanner: it skips `#[cfg(test)]` items, inventories Cargo features and `macro_rules!`, and avoids external parser dependencies. It does not resolve names or types, evaluate `cfg`/feature combinations, expand macros, or understand all Rust syntax. Treat its rankings as review leads, not proof of equivalence or a safe boundary.

The analyzer intentionally does not rewrite files. A workflow agent must inspect source, tests, callers, build configurations and GitHub history before deciding whether any candidate merits one focused change.
