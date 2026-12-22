package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const fixtureRoot = "testdata/repo"

func analyzeFixture(t *testing.T, root, name string) *Report {
	t.Helper()
	report, err := analyze(root, name, families[name], 5)
	require.NoError(t, err)
	return report
}

func candidatesOfKind(report *Report, kind string) []Candidate {
	var out []Candidate
	for _, c := range report.Candidates {
		if c.Kind == kind {
			out = append(out, c)
		}
	}
	return out
}

func locationPaths(c Candidate) []string {
	paths := make([]string, 0, len(c.Locations))
	for _, l := range c.Locations {
		paths = append(paths, l.Path)
	}
	return paths
}

func TestDiscoverExcludesTestsGeneratedAndToolingDirs(t *testing.T) {
	inv, err := discover(fixtureRoot)
	require.NoError(t, err)

	assert.Contains(t, inv.GoFiles, "internal/alpha/strutil.go")
	assert.Contains(t, inv.GoFiles, "internal/tagged/tagged.go")
	assert.NotContains(t, inv.GoFiles, "internal/alpha/strutil_test.go")
	assert.NotContains(t, inv.GoFiles, "internal/gen/zz_generated.go")
	assert.NotContains(t, inv.GoFiles, "test/integration/helper.go")
	assert.Equal(t, []string{"internal/alpha/strutil_test.go"}, inv.Excluded["test"])
	assert.Equal(t, []string{"internal/gen/zz_generated.go"}, inv.Excluded["generated"])
	assert.Equal(t, []string{"fixture_a", "fixture_b", "fixture_tag"}, inv.BuildTags)
	assert.Equal(t, []string{"default", "extra"}, inv.CargoFeatures)
	assert.Equal(t, []string{"crate/src/helpers.rs", "crate/src/lib.rs"}, inv.RustFiles)
}

func TestUtilityClustersReinventedHelpersOnlyFromProductionCode(t *testing.T) {
	report := analyzeFixture(t, fixtureRoot, "utility")
	clusters := candidatesOfKind(report, "helper-cluster")
	require.Len(t, clusters, 1, "only the two production helpers should cluster")

	c := clusters[0]
	assert.ElementsMatch(t, []string{"internal/alpha/strutil.go", "internal/beta/helpers.go"}, locationPaths(c))
	assert.Equal(t, "go", c.Language)
	assert.Contains(t, strings.Join(c.Evidence, "\n"), "name=1.00 signature=1.00 structure=1.00",
		"reordered name tokens and renamed parameters/locals must still match exactly")
	assert.InDelta(t, 2, c.Metrics["units"], 0)
}

func TestUtilityDoesNotClusterAcrossGoBuildConstraints(t *testing.T) {
	report := analyzeFixture(t, fixtureRoot, "utility")
	for _, c := range candidatesOfKind(report, "helper-cluster") {
		paths := strings.Join(locationPaths(c), " ")
		assert.NotContains(t, paths, "scope_a.go")
		assert.NotContains(t, paths, "scope_b.go")
	}
}

func TestRegistryFindsUniformDispatchAndPreservedFallbacks(t *testing.T) {
	report := analyzeFixture(t, fixtureRoot, "registry")

	goSwitch := candidatesOfKind(report, "switch-dispatch")
	require.Len(t, goSwitch, 1, "the two-arm switch must not be ranked")
	assert.Equal(t, "internal/dispatch/dispatch.go", goSwitch[0].Locations[0].Path)
	assert.Contains(t, strings.Join(goSwitch[0].Evidence, "\n"), "default arm returns/creates an error (fail-closed)")

	rustMatch := candidatesOfKind(report, "match-dispatch")
	require.Len(t, rustMatch, 1)
	assert.Equal(t, "crate/src/lib.rs", rustMatch[0].Locations[0].Path)
	assert.Contains(t, strings.Join(rustMatch[0].Evidence, "\n"), "wildcard arm `_ => \"unknown\"`")
}

func TestTypedFlagsTypedPlusUntypedFallbackOnly(t *testing.T) {
	report := analyzeFixture(t, fixtureRoot, "typed")
	var symbols []string
	for _, c := range report.Candidates {
		symbols = append(symbols, c.Locations[0].Symbol)
	}
	assert.Contains(t, symbols, "decodeRequest")
	assert.Contains(t, symbols, "summarize")
	assert.NotContains(t, symbols, "typedOnly", "a purely typed decode is not a candidate")

	for _, c := range report.Candidates {
		if c.Locations[0].Symbol == "decodeRequest" {
			evidence := strings.Join(c.Evidence, "\n")
			assert.Contains(t, evidence, "typed-plus-untyped")
			assert.Contains(t, evidence, "`id`, `name`")
		}
	}
}

func TestBoundaryCoalesceUsesCouplingNotSize(t *testing.T) {
	report := analyzeFixture(t, fixtureRoot, "boundary")
	coalesce := candidatesOfKind(report, "coalesce-files")
	require.Len(t, coalesce, 1, "small but unrelated files must not be grouped")
	assert.ElementsMatch(t, []string{"internal/tiny/a.go", "internal/tiny/b.go"}, locationPaths(coalesce[0]))
	assert.InDelta(t, 1.0, coalesce[0].Metrics["cohesion"], 0.001)
}

func TestRustBracketBounds(t *testing.T) {
	toks := lexRust(`call([{")"}]);`)
	scanner := rustScanner{toks: toks}

	assert.Equal(t, 8, matchBracket(toks, 1))
	assert.Equal(t, 8, scanner.match(1, len(toks)))
	assert.Equal(t, 6, scanner.match(1, 6))
	assert.Equal(t, 6, matchBracket(toks[:6], 1))
}

func TestRustScannerSkipsCfgTestAndHandlesLexicalEdgeCases(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(fixtureRoot, "crate/src/lib.rs"))
	require.NoError(t, err)
	rf := parseRustFile("crate/src/lib.rs", string(data))

	var names []string
	for _, fn := range rf.Fns {
		names = append(names, fn.Name)
	}
	assert.Equal(t, []string{"tool_kind", "summarize", "label"}, names,
		"raw strings, char literals, lifetimes and nested comments must not break brace matching")
	assert.Equal(t, 1, rf.CfgTestItems)
	assert.Equal(t, []string{"helpers"}, rf.ModDecls)
	assert.Equal(t, []string{"&str"}, rf.Fns[0].Params)
	assert.Equal(t, "&'static str", rf.Fns[0].Ret)
	assert.Equal(t, "crate", rf.Module)
}

func TestReportsAreDeterministicAndKeysIgnoreLineShifts(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.CopyFS(root, os.DirFS(fixtureRoot)))

	before := map[string]string{}
	for name := range families {
		first := analyzeFixture(t, root, name)
		second := analyzeFixture(t, root, name)
		a, err := json.Marshal(first)
		require.NoError(t, err)
		b, err := json.Marshal(second)
		require.NoError(t, err)
		assert.True(t, bytes.Equal(a, b), "%s report must be byte-for-byte deterministic", name)
		for _, c := range first.Candidates {
			before[c.Key] = name
		}
	}
	require.NotEmpty(t, before)

	for _, rel := range []string{"internal/alpha/strutil.go", "internal/dispatch/dispatch.go", "internal/typed/typed.go", "crate/src/lib.rs"} {
		path := filepath.Join(root, rel)
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		prefix := "// shifted\n\n\n"
		if strings.HasSuffix(rel, ".go") {
			prefix = "// shifted\n\n"
		}
		require.NoError(t, os.WriteFile(path, append([]byte(prefix), data...), 0o644))
	}
	for name := range families {
		for _, c := range analyzeFixture(t, root, name).Candidates {
			assert.Contains(t, before, c.Key, "candidate keys must not depend on line numbers")
		}
	}
}

func TestRunValidatesFlagsAndWritesBothFormats(t *testing.T) {
	var out bytes.Buffer
	require.Error(t, run([]string{"-family", "nope", "-root", fixtureRoot}, &out))
	require.Error(t, run([]string{"-family", "utility", "-max", "6", "-root", fixtureRoot}, &out))

	dir := t.TempDir()
	require.NoError(t, run([]string{"-family", "typed", "-root", fixtureRoot, "-out", dir, "-commit", "abc123"}, &out))
	data, err := os.ReadFile(filepath.Join(dir, "typed.json"))
	require.NoError(t, err)
	var report Report
	require.NoError(t, json.Unmarshal(data, &report))
	assert.Equal(t, "abc123", report.Commit)
	assert.LessOrEqual(t, len(report.Candidates), 5)
	md, err := os.ReadFile(filepath.Join(dir, "typed.md"))
	require.NoError(t, err)
	assert.Contains(t, string(md), "## Limitations")
	assert.Contains(t, string(md), "never semantic proof")
}

func TestGoFileGraphDoesNotResolveAmbiguousOwners(t *testing.T) {
	pkg := &goPackage{Files: []*goFile{
		{Methods: map[string]bool{"Shutdown": true}, Uses: map[string]int{".Shutdown": 1}},
		{Methods: map[string]bool{"Shutdown": true}, Uses: map[string]int{".Shutdown": 1}},
		{Uses: map[string]int{".Shutdown": 1}},
	}}
	graph := buildGoFileGraph(pkg)
	for _, refs := range graph.refs {
		assert.Empty(t, refs)
	}
}

func TestGoImportMajorVersionAndAlias(t *testing.T) {
	root := t.TempDir()
	src := `package example
import (
  "example.com/jsonschema/v6"
  alias "example.com/other/v2"
)
func use() { jsonschema.Compile(); alias.Call() }
`
	require.NoError(t, os.WriteFile(filepath.Join(root, "example.go"), []byte(src), 0o644))
	prog := loadGo(root, []string{"example.go"})
	require.Empty(t, prog.Errors)
	require.Len(t, prog.Files, 1)
	assert.Equal(t, "example.com/jsonschema/v6", prog.Files[0].Imports["jsonschema"])
	assert.Equal(t, "example.com/other/v2", prog.Files[0].Imports["alias"])
	assert.NotContains(t, prog.Files[0].Imports, "v6")
}

func TestRustTestItemsAndAdjacentCharacters(t *testing.T) {
	src := `fn first() { let _ = '\''; let _ = '}'; }
fn second() {}
#[cfg(test)]
struct Testing { only_struct: Hidden }
#[cfg(test)]
enum TestingEnum { Variant(Hidden) }
#[cfg(test)]
union TestingUnion { field: Hidden }
#[cfg(test)]
const VALUE: Hidden = Hidden;
#[cfg(test)]
static STATIC: Hidden = Hidden;
#[cfg(test)]
type Alias = Hidden;
#[cfg(test)]
mod tests;
#[cfg(test)]
use test_only::Hidden;
#[cfg(test)]
macro_rules! hidden { () => {} }
`
	rf := parseRustFile("crate/src/lib.rs", src)
	require.Len(t, rf.Fns, 2)
	assert.Equal(t, "second", rf.Fns[1].Name)
	assert.NotContains(t, rf.Refs, "Hidden")
	assert.Empty(t, rf.Items[2:])
	assert.Equal(t, 9, rf.CfgTestItems)
	assert.Equal(t, 2, rf.CodeLines)
	assert.Empty(t, rf.ModDecls)
	assert.Empty(t, rf.Uses)
	assert.Zero(t, rf.MacroRules)
}

func TestRegistryKeysDisambiguateRepeatedConstructs(t *testing.T) {
	root := t.TempDir()
	src := `package example
func dispatch(x int) {
 switch x { case 1: f(1); case 2: f(2); case 3: f(3); case 4: f(4); case 5: f(5); case 6: f(6) }
 switch x { case 1: f(1); case 2: f(2); case 3: f(3); case 4: f(4); case 5: f(5); case 6: f(6) }
}
`
	require.NoError(t, os.WriteFile(filepath.Join(root, "example.go"), []byte(src), 0o644))
	prog := loadGo(root, []string{"example.go"})
	require.Empty(t, prog.Errors)
	candidates := analyzeRegistry(prog, &rustProgram{})
	require.Len(t, candidates, 2)
	assert.NotEqual(t, candidates[0].Key, candidates[1].Key)
	require.NoError(t, os.WriteFile(filepath.Join(root, "example.go"), []byte("\n\n"+src), 0o644))
	shifted := analyzeRegistry(loadGo(root, []string{"example.go"}), &rustProgram{})
	require.Len(t, shifted, 2)
	assert.Equal(t, candidates[0].Key, shifted[0].Key)
	assert.Equal(t, candidates[1].Key, shifted[1].Key)
}

func TestUtilityDuplicateIdentitiesHaveDeterministicOrder(t *testing.T) {
	helpers := []helper{
		{Lang: "rust", Ident: "crate::normalize", Path: "a/src/lib.rs", Name: "normalize"},
		{Lang: "rust", Ident: "crate::normalize", Path: "b/src/lib.rs", Name: "normalize"},
	}
	edges := []helperEdge{{A: 0, B: 1, Score: 1}}
	first := helperCandidate(helpers, edges, "")
	for range 100 {
		assert.Equal(t, first, helperCandidate(helpers, edges, ""))
	}
	assert.Equal(t, []string{"a/src/lib.rs", "b/src/lib.rs"}, locationPaths(first))
}
