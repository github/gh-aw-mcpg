package main

import (
	"fmt"
	"sort"
	"strings"
)

// Location points at a source symbol.
type Location struct {
	Path   string `json:"path"`
	Line   int    `json:"line"`
	Symbol string `json:"symbol,omitempty"`
}

func (l Location) String() string {
	if l.Symbol != "" {
		return fmt.Sprintf("%s:%d (%s)", l.Path, l.Line, l.Symbol)
	}
	return fmt.Sprintf("%s:%d", l.Path, l.Line)
}

// Candidate is one ranked architectural-drift finding.
type Candidate struct {
	Key       string             `json:"key"`
	Language  string             `json:"language"`
	Kind      string             `json:"kind"`
	Score     float64            `json:"score"`
	Summary   string             `json:"summary"`
	Locations []Location         `json:"locations"`
	Metrics   map[string]float64 `json:"metrics,omitempty"`
	Evidence  []string           `json:"evidence"`
	Cautions  []string           `json:"cautions,omitempty"`
}

// Report is the deterministic output for one family.
type Report struct {
	Family      string      `json:"family"`
	Commit      string      `json:"commit,omitempty"`
	Method      []string    `json:"method"`
	Limitations []string    `json:"limitations"`
	Inventory   Summary     `json:"inventory"`
	Candidates  []Candidate `json:"candidates"`
	// Considered is the number of candidates before the per-family limit.
	Considered int `json:"considered"`
}

// Summary describes what was scanned.
type Summary struct {
	GoFiles       int                 `json:"go_files"`
	RustFiles     int                 `json:"rust_files"`
	GoFunctions   int                 `json:"go_functions"`
	RustFunctions int                 `json:"rust_functions"`
	ExcludedFiles map[string]int      `json:"excluded_files"`
	BuildTags     []string            `json:"go_build_tags"`
	TaggedFiles   map[string][]string `json:"go_tagged_files,omitempty"`
	CargoFeatures []string            `json:"cargo_features"`
	RustMacros    int                 `json:"rust_macro_rules"`
	RustCfgTest   int                 `json:"rust_cfg_test_items_skipped"`
	ParseErrors   []string            `json:"parse_errors,omitempty"`
}

var commonLimitations = []string{
	"Go analysis uses go/ast syntax trees without go/types: identifiers are matched by name, so shadowing, method sets, interface dispatch and cross-package type identity are not resolved.",
	"Go files with different nonempty build constraints are treated as separate analysis cohorts; interactions enabled only by combined build tags may be missed.",
	"Rust analysis is lexical (tokenizer plus brace matching), not rustc/syn: no name resolution, trait resolution, type inference, cfg/feature evaluation or macro expansion. Items produced by macros are invisible.",
	"Scores rank candidates for human/agent review; they are heuristic evidence, never semantic proof of equivalence or safety.",
}

func rankAndLimit(cands []Candidate, limit int) ([]Candidate, int) {
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].Score != cands[j].Score {
			return cands[i].Score > cands[j].Score
		}
		return cands[i].Key < cands[j].Key
	})
	total := len(cands)
	if len(cands) > limit {
		cands = cands[:limit]
	}
	for i := range cands {
		cands[i].Score = round2(cands[i].Score)
		for k, v := range cands[i].Metrics {
			cands[i].Metrics[k] = round2(v)
		}
		if len(cands[i].Locations) > 8 {
			cands[i].Evidence = append(cands[i].Evidence, fmt.Sprintf("%d additional locations omitted", len(cands[i].Locations)-8))
			cands[i].Locations = cands[i].Locations[:8]
		}
		if len(cands[i].Evidence) > 10 {
			cands[i].Evidence = cands[i].Evidence[:10]
		}
	}
	return cands, total
}

// Markdown renders a compact report suitable for an agent prompt.
func (r *Report) Markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Architecture drift report: %s\n\n", r.Family)
	if r.Commit != "" {
		fmt.Fprintf(&b, "Commit: `%s`\n\n", r.Commit)
	}
	inv := r.Inventory
	fmt.Fprintf(&b, "Scanned %d Go files (%d functions) and %d Rust files (%d functions). Excluded: %s. Go build tags: %s. Cargo features: %s. Rust macro_rules: %d; #[cfg(test)] items skipped: %d.\n\n",
		inv.GoFiles, inv.GoFunctions, inv.RustFiles, inv.RustFunctions, formatCounts(inv.ExcludedFiles),
		listOrNone(inv.BuildTags), listOrNone(inv.CargoFeatures), inv.RustMacros, inv.RustCfgTest)
	if len(inv.ParseErrors) > 0 {
		fmt.Fprintf(&b, "**Parse errors (analysis incomplete):** %s\n\n", strings.Join(inv.ParseErrors, "; "))
	}
	b.WriteString("## Method\n\n")
	for _, m := range r.Method {
		fmt.Fprintf(&b, "- %s\n", m)
	}
	b.WriteString("\n## Limitations\n\n")
	for _, l := range r.Limitations {
		fmt.Fprintf(&b, "- %s\n", l)
	}
	fmt.Fprintf(&b, "\n## Candidates (%d shown of %d)\n\n", len(r.Candidates), r.Considered)
	if len(r.Candidates) == 0 {
		b.WriteString("No candidates met the thresholds.\n")
		return b.String()
	}
	for i, c := range r.Candidates {
		fmt.Fprintf(&b, "### %d. `%s` (score %.2f)\n\n", i+1, c.Key, c.Score)
		fmt.Fprintf(&b, "%s — %s/%s\n\n", c.Summary, c.Language, c.Kind)
		if len(c.Metrics) > 0 {
			keys := make([]string, 0, len(c.Metrics))
			for k := range c.Metrics {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			parts := make([]string, 0, len(keys))
			for _, k := range keys {
				parts = append(parts, fmt.Sprintf("%s=%g", k, c.Metrics[k]))
			}
			fmt.Fprintf(&b, "Metrics: %s\n\n", strings.Join(parts, ", "))
		}
		b.WriteString("Locations:\n")
		for _, l := range c.Locations {
			fmt.Fprintf(&b, "- `%s`\n", l)
		}
		b.WriteString("\nEvidence:\n")
		for _, e := range c.Evidence {
			fmt.Fprintf(&b, "- %s\n", e)
		}
		if len(c.Cautions) > 0 {
			b.WriteString("\nCautions:\n")
			for _, e := range c.Cautions {
				fmt.Fprintf(&b, "- %s\n", e)
			}
		}
		b.WriteString("\n")
	}
	return b.String()
}

func formatCounts(m map[string]int) string {
	if len(m) == 0 {
		return "none"
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, m[k]))
	}
	return strings.Join(parts, ", ")
}

func listOrNone(items []string) string {
	if len(items) == 0 {
		return "none"
	}
	return strings.Join(items, ", ")
}
