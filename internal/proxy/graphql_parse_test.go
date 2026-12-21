package proxy

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vektah/gqlparser/v2/lexer"
	"github.com/vektah/gqlparser/v2/parser"
)

func TestGraphQLTokens(t *testing.T) {
	query := "# préface 日本語 😀\n\"description\" # before operation\nquery Read { viewer { login } } # tail"
	source := []rune(query)
	var values []string
	err := graphQLTokens(query, func(token lexer.Token) {
		assert.NotEqual(t, lexer.Comment, token.Kind)
		assert.NotEqual(t, lexer.EOF, token.Kind)
		values = append(values, string(source[token.Pos.Start:token.Pos.End]))
	})
	require.NoError(t, err)
	assert.Equal(t, []string{`"description"`, "query", "Read", "{", "viewer", "{", "login", "}", "}"}, values)

	for _, query := range []string{"", "# comment only"} {
		err := graphQLTokens(query, func(lexer.Token) { assert.Fail(t, "unexpected token") })
		require.NoError(t, err)
	}

	parsed := &graphQLParseCache{}
	_, err = parsed.parse("{ viewer { login } }")
	require.NoError(t, err)
	parsed.query += " ?" // Simulate a lexer failure after successful parsing.
	out, err := injectPRGuardFieldsParsed(parsed.query, parsed)
	require.Error(t, err)
	assert.Empty(t, out)
	assert.Nil(t, parsed.definitions)
	assert.Nil(t, parsed.spreadStarts)
}

func TestGraphQLParserNestingDepthLimit(t *testing.T) {
	const maxDepth = 1000
	require.Equal(t, maxDepth, parser.MaxNestingDepth)
	for _, tc := range []struct {
		name  string
		build func(int) string
	}{
		{
			name: "selection sets",
			build: func(depth int) string {
				return strings.Repeat("{ viewer ", depth) + "login" + strings.Repeat("}", depth)
			},
		},
		{
			name: "list values",
			build: func(depth int) string {
				// The enclosing selection set also consumes one nesting level.
				return "{ viewer(arg:" + strings.Repeat("[", depth-1) + "1" + strings.Repeat("]", depth-1) + ") }"
			},
		},
		{
			name: "object values",
			build: func(depth int) string {
				// The enclosing selection set also consumes one nesting level.
				return "{ viewer(arg:" + strings.Repeat("{a:", depth-1) + "1" + strings.Repeat("}", depth-1) + ") }"
			},
		},
		{
			name: "variable types",
			build: func(depth int) string {
				return "query($v: " + strings.Repeat("[", depth) + "String" + strings.Repeat("]", depth) + ") { viewer }"
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, depth := range []int{maxDepth, maxDepth + 1} {
				require.Less(t, 4*depth+10, graphqlTokenLimit, "the token limit must not mask the depth limit")
				_, err := (&graphQLParseCache{}).parse(tc.build(depth))
				if depth > maxDepth {
					require.ErrorContains(t, err, "exceeded maximum nesting depth of 1000")
				} else {
					require.NoError(t, err, "queries at the nesting limit must remain valid")
				}
			}
		})
	}
}

func TestGraphQLDefinitionPositionsFailClosed(t *testing.T) {
	const query = `query Read { ...F } query Other { b } fragment F on Query { a }`
	body, err := json.Marshal(GraphQLRequest{Query: query, OperationName: "Read"})
	require.NoError(t, err)
	for _, missing := range []string{"selected operation", "other operation", "fragment"} {
		t.Run(missing, func(t *testing.T) {
			parsed := &graphQLParseCache{}
			doc, err := parsed.parse(query)
			require.NoError(t, err)
			switch missing {
			case "selected operation":
				doc.Operations[0].Position = nil
			case "other operation":
				doc.Operations[1].Position = nil
			case "fragment":
				doc.Fragments[0].Position = nil
			}
			selected, err := selectReadOnlyGraphQLOperationParsed(body, parsed)
			require.ErrorIs(t, err, errReadOnlyDenied)
			assert.Empty(t, selected)
			text, ok := graphqlOperationText(doc.Operations[0], parsed)
			assert.False(t, ok)
			assert.Empty(t, text)
		})
	}
}

func TestGraphQLParserBracedUnicodeEscapes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		escape  string
		invalid bool
	}{
		{name: "supplementary code point", escape: `\u{1F600}`},
		{name: "eight digits", escape: `\u{0001F600}`},
		{name: "nine digits", escape: `\u{00001F600}`, invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			query := `query Read($text: String = "` + tc.escape + `") {
				repository(owner:"o",name:"r") { pullRequest(number:42) { title } }
			}`
			parsed := &graphQLParseCache{}
			doc, parseErr := parsed.parse(query)
			body, err := json.Marshal(GraphQLRequest{Query: query})
			require.NoError(t, err)
			selected, selectionErr := selectReadOnlyGraphQLOperationParsed(body, parsed)
			if tc.invalid {
				require.Error(t, parseErr)
				require.ErrorIs(t, selectionErr, errReadOnlyDenied)
				assert.Empty(t, selected)
				return
			}
			require.NoError(t, parseErr)
			require.NoError(t, selectionErr)
			assert.Equal(t, "😀", doc.Operations[0].VariableDefinitions.ForName("text").DefaultValue.Raw)
			rewritten, err := injectGuardFields(selected, "pull_request_read", parsed)
			require.NoError(t, err)
			var request GraphQLRequest
			require.NoError(t, json.Unmarshal(rewritten, &request))
			assert.Contains(t, request.Query, tc.escape, "rewrites must preserve the original escape")
			assert.Contains(t, request.Query, "author{login},authorAssociation,number,merged,title")
			_, err = parsed.parse(request.Query)
			require.NoError(t, err)
		})
	}
}

func TestGraphQLParseCache(t *testing.T) {
	parsed := &graphQLParseCache{}
	query := `{ viewer { login } }`
	doc, err := parsed.parse(query)
	require.NoError(t, err)
	cached, err := parsed.parse(query)
	require.NoError(t, err)
	assert.Same(t, doc, cached)
	defs, err := parsed.definitionSources()
	require.NoError(t, err)
	require.NotEmpty(t, defs[0].body)
	again, err := parsed.definitionSources()
	require.NoError(t, err)
	assert.Same(t, &defs[0].body[0], &again[0].body[0])

	changed, err := parsed.parse("# 日本語 😀\n" + query)
	require.NoError(t, err)
	assert.NotSame(t, doc, changed, "positions must belong to the exact source text")
	assert.Nil(t, parsed.definitions)
	assert.Nil(t, parsed.spreadStarts)

	for _, invalid := range []string{
		`query {`,
		`{ viewer { login } } ?`,
		`{ viewer { ` + strings.Repeat("login ", graphqlTokenLimit) + `} }`,
	} {
		_, err := parsed.parse(invalid)
		require.Error(t, err)
		_, cachedErr := parsed.parse(invalid)
		assert.Same(t, err, cachedErr, "failed parses must also be cached")
		rewritten, err := injectPRGuardFieldsParsed(invalid, parsed)
		require.Error(t, err)
		assert.Empty(t, rewritten)
		body, err := json.Marshal(GraphQLRequest{Query: invalid})
		require.NoError(t, err)
		out, err := injectGuardFields(body, "pull_request_read", parsed)
		require.Error(t, err)
		assert.Nil(t, out)
	}

	assert.Nil(t, matchGraphQL([]byte(`{"query":"query {"}`), parsed))
	recovered, err := parsed.parse(query)
	require.NoError(t, err)
	assert.NotNil(t, recovered)
}

func TestHasAliasedPRResourceParsed(t *testing.T) {
	tests := []struct {
		name  string
		query string
		want  bool
	}{
		{
			name:  "invalid query is treated as unsafe",
			query: `query {`,
			want:  true,
		},
		{
			name:  "plain nested fields are safe",
			query: `{ repository { pullRequest { title reviews { nodes { login } } } } }`,
			want:  false,
		},
		{
			name:  "root field alias is unsafe",
			query: `{ repo: repository { name } }`,
			want:  true,
		},
		{
			name:  "nested field alias is unsafe",
			query: `{ repository { pr: pullRequest { title } } }`,
			want:  true,
		},
		{
			name:  "inline fragment without alias is safe",
			query: `{ repository { ... on Repository { name } } }`,
			want:  false,
		},
		{
			name:  "inline fragment with alias is unsafe",
			query: `{ repository { ... on Repository { repoName: name } } }`,
			want:  true,
		},
		{
			name:  "named fragment without alias is safe",
			query: `query Read { repository { ...RepoFields } } fragment RepoFields on Repository { name owner { login } }`,
			want:  false,
		},
		{
			name:  "named fragment with alias is unsafe",
			query: `query Read { repository { ...RepoFields } } fragment RepoFields on Repository { repoName: name }`,
			want:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, hasAliasedPRResourceParsed(tt.query, &graphQLParseCache{}))
		})
	}
}

func TestGraphQLGuardPathParseReuse(t *testing.T) {
	query := `"lecture 😀" query Read { repository(owner:"o",name:"r") {
		pullRequest(number:42) { title reviews { nodes { ...Review } } }
	} }
fragment Review on PullRequestReview { body }`
	for _, tc := range []struct {
		name        string
		query       string
		wantReparse bool
	}{
		{name: "unchanged", query: query},
		{name: "trimmed", query: "\n# 日本語 😀\n" + query, wantReparse: true},
		{name: "selected operation", query: `query Other { viewer { login } } ` + query, wantReparse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := json.Marshal(GraphQLRequest{Query: tc.query, OperationName: "Read"})
			require.NoError(t, err)
			parsed := &graphQLParseCache{}
			original, err := parsed.parse(tc.query)
			require.NoError(t, err)
			selected, err := selectReadOnlyGraphQLOperationParsed(body, parsed)
			require.NoError(t, err)
			match := matchGraphQL(selected, parsed)
			require.NotNil(t, match)
			assert.Equal(t, matchGraphQL(selected, &graphQLParseCache{}), match)
			assert.Equal(t, "pull_request_read", match.ToolName)
			if tc.wantReparse {
				assert.NotSame(t, original, parsed.doc)
			} else {
				assert.Same(t, original, parsed.doc)
			}
			matchedDoc := parsed.doc
			rewritten, err := injectGuardFields(selected, match.ToolName, parsed)
			require.NoError(t, err)
			assert.Equal(t, InjectGuardFields(selected, match.ToolName), rewritten)
			assert.Same(t, matchedDoc, parsed.doc, "injection must reuse the routing parse")
			assert.NotEqual(t, selected, rewritten)
			var request GraphQLRequest
			require.NoError(t, json.Unmarshal(rewritten, &request))
			assert.NotContains(t, request.Query, "query Other")
			assert.Contains(t, request.Query, "author{login},authorAssociation,number,merged,title")
			assert.Contains(t, request.Query, "author{login},authorAssociation,...Review")
		})
	}
}
