package main

import (
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Rust support is lexical: a tokenizer plus a brace-matching item scanner.
// It recognizes items, impl/trait/mod nesting, #[cfg(test)] items, use
// declarations and macro_rules!, but performs no name resolution, type
// inference or macro expansion.

const (
	rIdent    = 'i'
	rString   = 's'
	rChar     = 'c'
	rNumber   = 'n'
	rLifetime = 'l'
	rPunct    = 'p'
)

type rTok struct {
	Kind byte
	Text string
	Line int
}

var rustMultiPunct = []string{"..=", "...", "::", "->", "=>", "==", "!=", "<=", ">=", "&&", "||", "+=", "-=", "*=", "/=", "%=", "^=", "|=", "&=", ".."}

func lexRust(src string) []rTok {
	var toks []rTok
	line := 1
	i := 0
	n := len(src)
	advance := func(to int) {
		line += strings.Count(src[i:to], "\n")
		i = to
	}
	for i < n {
		c := src[i]
		switch {
		case c == '\n':
			line++
			i++
		case c == ' ' || c == '\t' || c == '\r':
			i++
		case strings.HasPrefix(src[i:], "//"):
			end := strings.IndexByte(src[i:], '\n')
			if end < 0 {
				end = n - i
			}
			i += end
		case strings.HasPrefix(src[i:], "/*"):
			depth, j := 0, i
			for j < n {
				if strings.HasPrefix(src[j:], "/*") {
					depth++
					j += 2
				} else if strings.HasPrefix(src[j:], "*/") {
					depth--
					j += 2
					if depth == 0 {
						break
					}
				} else {
					j++
				}
			}
			advance(j)
		case isRawStringStart(src[i:]):
			start, startLine := i, line
			j := i
			for src[j] == 'b' || src[j] == 'r' {
				j++
			}
			hashes := 0
			for j < n && src[j] == '#' {
				hashes++
				j++
			}
			j++ // opening quote
			closing := "\"" + strings.Repeat("#", hashes)
			end := strings.Index(src[j:], closing)
			if end < 0 {
				end = n - j
			} else {
				end += len(closing)
			}
			advance(j + end)
			toks = append(toks, rTok{rString, src[start:i], startLine})
		case c == '"' || (c == 'b' && i+1 < n && src[i+1] == '"'):
			start, startLine := i, line
			j := i
			if c == 'b' {
				j++
			}
			j++
			for j < n && src[j] != '"' {
				if src[j] == '\\' {
					j++
				}
				j++
			}
			advance(min(j+1, n))
			toks = append(toks, rTok{rString, src[start:i], startLine})
		case c == '\'' || (c == 'b' && i+1 < n && src[i+1] == '\''):
			j := i
			if c == 'b' {
				j++
			}
			if lit, ok := charLiteral(src, j); ok {
				toks = append(toks, rTok{rChar, src[i : j+lit], line})
				i = j + lit
			} else {
				k := j + 1
				for k < n && isIdentRune(rune(src[k])) {
					k++
				}
				toks = append(toks, rTok{rLifetime, src[j:k], line})
				i = k
			}
		case isIdentStart(src[i:]):
			j := i
			if strings.HasPrefix(src[i:], "r#") {
				j += 2
			}
			for j < n {
				r, size := utf8.DecodeRuneInString(src[j:])
				if !isIdentRune(r) {
					break
				}
				j += size
			}
			toks = append(toks, rTok{rIdent, strings.TrimPrefix(src[i:j], "r#"), line})
			i = j
		case c >= '0' && c <= '9':
			j := i
			for j < n && (isIdentRune(rune(src[j])) || (src[j] == '.' && j+1 < n && src[j+1] >= '0' && src[j+1] <= '9')) {
				j++
			}
			toks = append(toks, rTok{rNumber, src[i:j], line})
			i = j
		default:
			text := string(c)
			for _, p := range rustMultiPunct {
				if strings.HasPrefix(src[i:], p) {
					text = p
					break
				}
			}
			toks = append(toks, rTok{rPunct, text, line})
			i += len(text)
		}
	}
	return toks
}

func isRawStringStart(s string) bool {
	if strings.HasPrefix(s, "br") {
		s = s[1:]
	}
	if !strings.HasPrefix(s, "r") {
		return false
	}
	s = s[1:]
	s = strings.TrimLeft(s, "#")
	return strings.HasPrefix(s, "\"")
}

// charLiteral reports the length of a char literal starting at the quote at
// src[j], or false when the quote starts a lifetime or label.
func charLiteral(src string, j int) (int, bool) {
	n := len(src)
	if j+1 >= n {
		return 0, false
	}
	if src[j+1] == '\\' {
		k := j + 3
		for k < n && src[k] != '\'' && src[k] != '\n' {
			k++
		}
		if k < n && src[k] == '\'' {
			return k + 1 - j, true
		}
		return 0, false
	}
	_, size := utf8.DecodeRuneInString(src[j+1:])
	if j+1+size < n && src[j+1+size] == '\'' {
		return size + 2, true
	}
	return 0, false
}

func isIdentStart(s string) bool {
	if strings.HasPrefix(s, "r#") && len(s) > 2 {
		r, _ := utf8.DecodeRuneInString(s[2:])
		return r == '_' || unicode.IsLetter(r)
	}
	r, _ := utf8.DecodeRuneInString(s)
	return r == '_' || unicode.IsLetter(r)
}

func isIdentRune(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

type rustItem struct {
	Name string
	Kind string
	Pub  bool
	Line int
}

type rustFn struct {
	File       *rustFile
	Name       string
	Impl       string
	Pub        bool
	Line       int
	EndLine    int
	Params     []string
	Ret        string
	Body       []rTok
	NameTokens []string
	Shape      []string
	Shingles   map[string]bool
	Flags      []string
}

// Ident returns a module-qualified, stable identity for the function.
func (f *rustFn) Ident() string {
	if f.Impl != "" {
		return f.File.Module + "::" + f.Impl + "::" + f.Name
	}
	return f.File.Module + "::" + f.Name
}

// Signature renders the parameter and return types as written.
func (f *rustFn) Signature() string {
	ret := f.Ret
	if ret == "" {
		ret = "()"
	}
	return "(" + strings.Join(f.Params, ", ") + ") -> " + ret
}

type rustFile struct {
	Path         string
	Module       string
	CodeLines    int
	Fns          []*rustFn
	Items        []rustItem
	Uses         []string
	ModDecls     []string
	MacroRules   int
	CfgTestItems int
	// Refs counts identifiers referenced outside of item declarations.
	Refs map[string]int
}

type rustProgram struct {
	Files []*rustFile
	Fns   []*rustFn
}

func loadRust(root string, paths []string) (*rustProgram, error) {
	prog := &rustProgram{}
	for _, rel := range paths {
		data, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			return nil, err
		}
		rf := parseRustFile(rel, string(data))
		prog.Files = append(prog.Files, rf)
		prog.Fns = append(prog.Fns, rf.Fns...)
	}
	return prog, nil
}

func rustModulePath(rel string) string {
	idx := strings.Index(rel, "/src/")
	if idx < 0 {
		return strings.TrimSuffix(path.Base(rel), ".rs")
	}
	mod := strings.TrimSuffix(rel[idx+len("/src/"):], ".rs")
	mod = strings.TrimSuffix(mod, "/mod")
	if mod == "lib" || mod == "main" {
		return "crate"
	}
	return "crate::" + strings.ReplaceAll(mod, "/", "::")
}

func parseRustFile(rel, src string) *rustFile {
	toks := lexRust(src)
	rf := &rustFile{Path: rel, Module: rustModulePath(rel), Refs: map[string]int{}}
	p := &rustScanner{file: rf, toks: toks}
	p.items(0, len(toks), "")
	lines := map[int]bool{}
	for idx, t := range toks {
		if !p.inSkipped(idx) {
			lines[t.Line] = true
		}
	}
	rf.CodeLines = len(lines)
	return rf
}

type rustScanner struct {
	file *rustFile
	toks []rTok
	// skipped holds [start, end) token ranges of #[cfg(test)] items.
	skipped [][2]int
}

func (p *rustScanner) skipTestItem(start, end int) {
	p.file.CfgTestItems++
	p.skipped = append(p.skipped, [2]int{start, end})
}

func (p *rustScanner) inSkipped(idx int) bool {
	for _, r := range p.skipped {
		if idx >= r[0] && idx < r[1] {
			return true
		}
	}
	return false
}

func (p *rustScanner) is(i int, text string) bool {
	return i < len(p.toks) && p.toks[i].Text == text && (p.toks[i].Kind == rIdent || p.toks[i].Kind == rPunct)
}

func (p *rustScanner) match(i, end int) int {
	return matchBracketIn(p.toks, i, end)
}

// matchBracketIn returns the index past the group opening at i, or end if unmatched.
func matchBracketIn(toks []rTok, i, end int) int {
	depth := 0
	for j := i; j < end; j++ {
		if toks[j].Kind != rPunct {
			continue
		}
		switch toks[j].Text {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			depth--
			if depth == 0 {
				return j + 1
			}
		}
	}
	return end
}

// skipItem advances past an item that ends with ';' or a top-level brace group.
func (p *rustScanner) skipItem(i, end int) int {
	for j := i; j < end; j++ {
		t := p.toks[j]
		if t.Kind != rPunct {
			continue
		}
		switch t.Text {
		case ";":
			return j + 1
		case "(", "[":
			j = p.match(j, end) - 1
		case "{":
			next := p.match(j, end)
			if next < end && p.is(next, ";") {
				return next + 1
			}
			return next
		}
	}
	return end
}

// skipStatement advances to the ';' that terminates a const/static/type item.
func (p *rustScanner) skipStatement(i, end int) int {
	for j := i; j < end; j++ {
		t := p.toks[j]
		if t.Kind != rPunct {
			continue
		}
		switch t.Text {
		case ";":
			return j + 1
		case "(", "[", "{":
			j = p.match(j, end) - 1
		}
	}
	return end
}

func (p *rustScanner) items(i, end int, impl string) {
	cfgTest := false
	testStart := -1
	pub := false
	for i < end {
		t := p.toks[i]
		switch {
		case p.is(i, "#"):
			j := i + 1
			if p.is(j, "!") {
				j++
			}
			if p.is(j, "[") {
				close := p.match(j, end)
				if attrIsCfgTest(p.toks[j:close]) {
					cfgTest = true
					testStart = i
				}
				i = close
				continue
			}
			i++
		case p.is(i, "pub"):
			pub = true
			i++
			if p.is(i, "(") {
				i = p.match(i, end)
			}
		case p.is(i, "unsafe") || p.is(i, "async") || p.is(i, "default"):
			i++
		case p.is(i, "extern"):
			if i+1 < end && p.toks[i+1].Kind == rString {
				if p.is(i+2, "fn") {
					i += 2
					continue
				}
				i = p.skipItem(i, end)
			} else {
				i = p.skipItem(i, end)
			}
			cfgTest, pub = false, false
		case p.is(i, "const") && p.is(i+1, "fn"):
			i++
		case p.is(i, "fn"):
			next, fn := p.fn(i, end, impl, pub, !cfgTest)
			if cfgTest {
				p.skipTestItem(testStart, next)
			} else if fn != nil {
				p.file.Fns = append(p.file.Fns, fn)
				if impl == "" {
					p.file.Items = append(p.file.Items, rustItem{fn.Name, "fn", pub, fn.Line})
				}
			}
			i = next
			cfgTest, pub = false, false
		case p.is(i, "mod"):
			name := ""
			if i+1 < end {
				name = p.toks[i+1].Text
			}
			j := i + 2
			if p.is(j, ";") {
				if cfgTest {
					p.skipTestItem(testStart, j+1)
				} else {
					p.file.ModDecls = append(p.file.ModDecls, name)
				}
				i = j + 1
			} else if p.is(j, "{") {
				close := p.match(j, end)
				if cfgTest {
					p.skipTestItem(testStart, close)
				} else {
					p.items(j+1, close-1, impl)
				}
				i = close
			} else {
				i = p.skipItem(i, end)
			}
			cfgTest, pub = false, false
		case p.is(i, "impl") || p.is(i, "trait"):
			j := i + 1
			for j < end && !p.is(j, "{") && !p.is(j, ";") {
				j++
			}
			name := implName(p.toks[i+1 : j])
			if t.Text == "trait" && !cfgTest {
				p.file.Items = append(p.file.Items, rustItem{name, "trait", pub, t.Line})
			}
			if p.is(j, "{") {
				close := p.match(j, end)
				if cfgTest {
					p.skipTestItem(testStart, close)
				} else {
					p.items(j+1, close-1, name)
				}
				i = close
			} else {
				i = j + 1
			}
			cfgTest, pub = false, false
		case p.is(i, "use"):
			j := p.skipStatement(i, end)
			if cfgTest {
				p.skipTestItem(testStart, j)
			} else {
				p.file.Uses = append(p.file.Uses, joinRust(p.toks[i+1:j-1]))
			}
			i = j
			cfgTest, pub = false, false
		case p.is(i, "macro_rules"):
			next := p.skipItem(i, end)
			if cfgTest {
				p.skipTestItem(testStart, next)
			} else {
				p.file.MacroRules++
			}
			i = next
			cfgTest, pub = false, false
		case p.is(i, "struct") || p.is(i, "enum") || p.is(i, "union"):
			next := p.skipItem(i, end)
			if i+1 < end && !cfgTest {
				p.file.Items = append(p.file.Items, rustItem{p.toks[i+1].Text, t.Text, pub, t.Line})
			}
			if cfgTest {
				p.skipTestItem(testStart, next)
			} else {
				p.countRefs(i+2, next)
			}
			i = next
			cfgTest, pub = false, false
		case p.is(i, "const") || p.is(i, "static") || p.is(i, "type"):
			j := i + 1
			if p.is(j, "mut") {
				j++
			}
			if j < end && !cfgTest && impl == "" {
				p.file.Items = append(p.file.Items, rustItem{p.toks[j].Text, t.Text, pub, t.Line})
			}
			next := p.skipStatement(i, end)
			if cfgTest {
				p.skipTestItem(testStart, next)
			} else {
				p.countRefs(j+1, next)
			}
			i = next
			cfgTest, pub = false, false
		default:
			if t.Kind == rIdent && p.is(i+1, "!") {
				i = p.skipItem(i, end)
			} else {
				i++
			}
			cfgTest, pub = false, false
		}
	}
}

func attrIsCfgTest(toks []rTok) bool {
	text := joinRust(toks)
	return strings.HasPrefix(text, "[cfg(") && strings.Contains(text, "test") && !strings.Contains(text, "not(test")
}

func implName(toks []rTok) string {
	depth := 0
	var name string
	for idx, t := range toks {
		switch {
		case t.Text == "<":
			depth++
		case t.Text == ">":
			depth--
		case t.Text == "where" && depth == 0:
			return name
		case t.Text == "for" && depth == 0 && idx > 0:
			name = ""
		case t.Kind == rIdent && depth == 0 && t.Text != "dyn" && t.Text != "unsafe":
			name = t.Text
		}
	}
	return name
}

func (p *rustScanner) countRefs(from, to int) {
	for j := from; j < to && j < len(p.toks); j++ {
		if p.toks[j].Kind == rIdent {
			p.file.Refs[p.toks[j].Text]++
		}
	}
}

func (p *rustScanner) fn(i, end int, impl string, pub, includeRefs bool) (int, *rustFn) {
	if i+1 >= end {
		return end, nil
	}
	fn := &rustFn{File: p.file, Name: p.toks[i+1].Text, Impl: impl, Pub: pub, Line: p.toks[i].Line}
	j := i + 2
	if p.is(j, "<") {
		depth := 0
		for ; j < end; j++ {
			if p.is(j, "<") {
				depth++
			} else if p.is(j, ">") {
				depth--
				if depth == 0 {
					j++
					break
				}
			}
		}
	}
	if !p.is(j, "(") {
		return p.skipItem(i, end), nil
	}
	close := p.match(j, end)
	fn.Params = rustParamTypes(p.toks[j+1 : close-1])
	if includeRefs {
		p.countRefs(j+1, close-1)
	}
	j = close
	if p.is(j, "->") {
		start := j + 1
		for j < end && !p.is(j, "{") && !p.is(j, ";") && !p.is(j, "where") {
			j++
		}
		fn.Ret = joinRust(p.toks[start:j])
		if includeRefs {
			p.countRefs(start, j)
		}
	}
	for j < end && !p.is(j, "{") && !p.is(j, ";") {
		j++
	}
	if j >= end || p.is(j, ";") {
		return j + 1, nil
	}
	close = p.match(j, end)
	fn.Body = p.toks[j+1 : close-1]
	fn.EndLine = p.toks[close-1].Line
	if includeRefs {
		p.countRefs(j+1, close-1)
	}
	fn.NameTokens = nameTokens(fn.Name)
	fn.Shape = rustShape(fn.Body)
	fn.Shingles = shingles(fn.Shape, 3)
	fn.Flags = rustFlags(fn)
	return close, fn
}

func rustParamTypes(toks []rTok) []string {
	var out []string
	for _, param := range splitTopLevel(toks, ",") {
		if len(param) == 0 {
			continue
		}
		text := joinRust(param)
		if strings.HasSuffix(text, "self") && !strings.Contains(text, ":") {
			out = append(out, text)
			continue
		}
		depth := 0
		typeStart := -1
		for idx, t := range param {
			if t.Kind != rPunct {
				continue
			}
			switch t.Text {
			case "(", "[", "{", "<":
				depth++
			case ")", "]", "}", ">":
				depth--
			case ":":
				if depth == 0 && typeStart < 0 {
					typeStart = idx + 1
				}
			}
		}
		if typeStart < 0 {
			out = append(out, text)
		} else {
			out = append(out, joinRust(param[typeStart:]))
		}
	}
	return out
}

func splitTopLevel(toks []rTok, sep string) [][]rTok {
	var parts [][]rTok
	depth, start := 0, 0
	for idx, t := range toks {
		if t.Kind != rPunct {
			continue
		}
		switch t.Text {
		case "(", "[", "{", "<":
			depth++
		case ")", "]", "}", ">":
			depth--
		case sep:
			if depth == 0 {
				parts = append(parts, toks[start:idx])
				start = idx + 1
			}
		}
	}
	return append(parts, toks[start:])
}

// joinRust renders tokens with spaces only between adjacent words.
func joinRust(toks []rTok) string {
	var b strings.Builder
	for idx, t := range toks {
		if idx > 0 && isWordTok(toks[idx-1]) && isWordTok(t) {
			b.WriteByte(' ')
		}
		b.WriteString(t.Text)
	}
	return b.String()
}

func isWordTok(t rTok) bool {
	return t.Kind == rIdent || t.Kind == rNumber || t.Kind == rLifetime
}

var rustKeywords = map[string]bool{
	"as": true, "break": true, "const": true, "continue": true, "else": true, "enum": true,
	"false": true, "fn": true, "for": true, "if": true, "impl": true, "in": true, "let": true,
	"loop": true, "match": true, "move": true, "mut": true, "ref": true, "return": true,
	"self": true, "Self": true, "static": true, "struct": true, "true": true, "unsafe": true,
	"where": true, "while": true, "Some": true, "None": true, "Ok": true, "Err": true,
	"async": true, "await": true, "dyn": true,
}

// rustShape abstracts local identifiers and literal values while keeping
// keywords, macros, method names and path segments.
func rustShape(body []rTok) []string {
	out := make([]string, 0, len(body))
	for idx, t := range body {
		switch t.Kind {
		case rString:
			out = append(out, "str")
		case rChar:
			out = append(out, "chr")
		case rNumber:
			out = append(out, "num")
		case rLifetime:
			out = append(out, "'lt")
		case rPunct:
			out = append(out, t.Text)
		case rIdent:
			prevDot := idx > 0 && body[idx-1].Text == "."
			nextBang := idx+1 < len(body) && body[idx+1].Text == "!"
			nextPath := idx+1 < len(body) && body[idx+1].Text == "::"
			prevPath := idx > 0 && body[idx-1].Text == "::"
			switch {
			case rustKeywords[t.Text]:
				out = append(out, t.Text)
			case nextBang:
				out = append(out, t.Text+"!")
			case prevDot || nextPath || prevPath:
				out = append(out, t.Text)
			default:
				out = append(out, "id")
			}
		}
	}
	return out
}

func rustFlags(fn *rustFn) []string {
	flags := map[string]bool{}
	if strings.HasPrefix(fn.Ret, "Result") {
		flags["returns-result"] = true
	}
	if strings.HasPrefix(fn.Ret, "Option") {
		flags["returns-option"] = true
	}
	for idx, t := range fn.Body {
		switch t.Text {
		case "unsafe":
			flags["unsafe"] = true
		case "Mutex", "RwLock", "RefCell", "Cell", "Arc", "Rc", "OnceCell", "OnceLock", "thread_local":
			flags["shared-state"] = true
		case "panic", "unreachable", "todo", "unimplemented":
			if idx+1 < len(fn.Body) && fn.Body[idx+1].Text == "!" {
				flags["panics"] = true
			}
		case "unwrap", "expect":
			if idx > 0 && fn.Body[idx-1].Text == "." {
				flags["unwrap"] = true
			}
		}
	}
	return sortedKeys(flags)
}
