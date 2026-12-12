// Command archdrift ranks architectural-drift candidates in the repository's
// production Go and Rust sources. It is a deterministic pre-pass for the
// weekly architecture-drift agentic workflows; its output is evidence for
// review, not proof that a change is safe.
//
// Usage:
//
//	go run ./tools/archdrift -family utility -out /tmp/gh-aw/agent/archdrift
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

type family struct {
	analyze func(*goProgram, *rustProgram) []Candidate
	method  []string
}

var families = map[string]family{
	"utility": {analyzeUtility, []string{
		"Collect small free functions (Go: <=12 statements, Rust: <=160 body tokens; both <=30 lines) from production sources.",
		"Score each cross-file pair: 0.35 x name-token Jaccard (camel/snake split, order-insensitive) + 0.25 x signature similarity (ordered types 1.0, reordered 0.6, same arity/results 0.4) + 0.40 x Jaccard of 3-gram AST/token shapes with identifiers and literal values abstracted.",
		"Union qualifying pairs into clusters; rank by mean pair score, cluster size, cross-package spread and presence of an existing shared helper.",
	}},
	"boundary": {analyzeBoundary, []string{
		"Go: build a per-package file dependency graph by resolving identifiers to the file that declares them (methods only when the name is unique in the package).",
		"Go extract candidates: filename-stem groups (>=3 files) in packages with >=10 files; measure internal vs cross-boundary references, the names that would become API, unexported names crossing the boundary and bidirectional (cycle-risk) flow.",
		"Go coalesce candidates: connected groups of small files (<=60 code lines) with the same build constraint and >=40% of their references internal. Size alone never qualifies a group.",
		"Rust: module (file) references by item name; free-function call clusters by name prefix inside large modules; small tightly coupled sibling modules.",
	}},
	"registry": {analyzeRegistry, []string{
		"Go: expression switches with >=6 arms whose bodies share one AST shape (>=50%), if/else-if chains (>=5 branches, >=80% on the same subject) and runs of >=5 consecutive identical statements containing string literals.",
		"Rust: match expressions with >=6 non-wildcard arms of uniform token shape and runs of repeated literal-keyed statements.",
		"Record fallback/default arms, short-circuit returns, fallthrough and concurrency constructs that a table must preserve. Type switches are not ranked.",
	}},
	"typed": {analyzeTyped, []string{
		"Go: per function, count type assertions on string-keyed index expressions (m[\"k\"].(T)), other assertions, type switches, map[string]any/interface{}/any mentions and json decodes into typed vs dynamic locals.",
		"Flag typed-plus-untyped paths where a function decodes into a typed value and also inspects untyped data; report keys cast in several functions of the same package.",
		"Rust: per function, count keyed serde_json::Value lookups (.get(\"k\"), [\"k\"]), accessor casts (.as_str(), .as_object(), ...) and Value in signatures.",
		"Packages that usually handle generic JSON or protocol pass-through are down-weighted and labelled, not excluded.",
	}},
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "archdrift:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("archdrift", flag.ContinueOnError)
	name := fs.String("family", "", "analysis family: utility, boundary, registry or typed")
	root := fs.String("root", ".", "repository root")
	out := fs.String("out", "", "directory for <family>.json and <family>.md (stdout markdown when empty)")
	limit := fs.Int("max", 5, "maximum candidates to report (1-5)")
	commit := fs.String("commit", "", "commit SHA recorded in the report")
	if err := fs.Parse(args); err != nil {
		return err
	}
	fam, ok := families[*name]
	if !ok {
		return fmt.Errorf("unknown -family %q", *name)
	}
	if *limit < 1 || *limit > 5 {
		return errors.New("-max must be between 1 and 5")
	}
	report, err := analyze(*root, *name, fam, *limit)
	if err != nil {
		return err
	}
	report.Commit = *commit
	if *out == "" {
		_, err := io.WriteString(stdout, report.Markdown())
		return err
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(*out, *name+".json"), append(data, '\n'), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(*out, *name+".md"), []byte(report.Markdown()), 0o644); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "wrote %d of %d %s candidates to %s\n", len(report.Candidates), report.Considered, *name, *out)
	return nil
}

func analyze(root, name string, fam family, limit int) (*Report, error) {
	inv, err := discover(root)
	if err != nil {
		return nil, err
	}
	goProg := loadGo(root, inv.GoFiles)
	rustProg, err := loadRust(root, inv.RustFiles)
	if err != nil {
		return nil, err
	}
	summary := Summary{
		GoFiles:       len(goProg.Files),
		RustFiles:     len(rustProg.Files),
		GoFunctions:   len(goProg.Funcs),
		RustFunctions: len(rustProg.Fns),
		ExcludedFiles: map[string]int{},
		BuildTags:     inv.BuildTags,
		CargoFeatures: inv.CargoFeatures,
		ParseErrors:   goProg.Errors,
		TaggedFiles:   map[string][]string{},
	}
	for reason, files := range inv.Excluded {
		summary.ExcludedFiles[reason] = len(files)
	}
	for _, f := range goProg.Files {
		if f.Constraint != "" {
			summary.TaggedFiles[f.Constraint] = append(summary.TaggedFiles[f.Constraint], f.Path)
		}
	}
	for _, f := range rustProg.Files {
		summary.RustMacros += f.MacroRules
		summary.RustCfgTest += f.CfgTestItems
	}
	cands, total := rankAndLimit(fam.analyze(goProg, rustProg), limit)
	if cands == nil {
		cands = []Candidate{}
	}
	return &Report{
		Family:      name,
		Method:      fam.method,
		Limitations: commonLimitations,
		Inventory:   summary,
		Candidates:  cands,
		Considered:  total,
	}, nil
}
