package proxy

import (
	"encoding/json"
	"net/url"
	"regexp"
	"strings"

	"github.com/github/gh-aw-mcpg/internal/logger"
	"github.com/github/gh-aw-mcpg/internal/util"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/lexer"
	"github.com/vektah/gqlparser/v2/parser"
)

var logGraphQL = logger.ForFile()

const graphqlTokenLimit = 100000
const graphqlSourceName = "github-proxy.graphql"

// graphQLParseCache is request-local and only reuses positions for identical
// source text. Selecting an operation may rebuild the source and invalidate it.
type graphQLParseCache struct {
	query        string
	doc          *ast.QueryDocument
	err          error
	definitions  map[int]graphqlDefinitionSource
	spreadStarts map[int]int
}

func (c *graphQLParseCache) parse(query string) (*ast.QueryDocument, error) {
	if (c.doc == nil && c.err == nil) || c.query != query {
		*c = graphQLParseCache{query: query}
		c.doc, c.err = parser.ParseQueryWithTokenLimit(&ast.Source{Name: graphqlSourceName, Input: query}, graphqlTokenLimit)
	}
	return c.doc, c.err
}

// graphQLTokens visits non-comment tokens after ParseQueryWithTokenLimit has
// bounded the exact same source. Callers must discard partial results on error.
func graphQLTokens(query string, visit func(lexer.Token)) error {
	tokenLexer := lexer.New(&ast.Source{Name: graphqlSourceName, Input: query})
	for {
		token, err := tokenLexer.ReadToken()
		if err != nil {
			return err
		}
		switch token.Kind {
		case lexer.EOF:
			return nil
		case lexer.Comment:
			continue
		default:
			visit(token)
		}
	}
}

func hasGraphQLQueryOverride(rawQuery string) bool {
	values, err := url.ParseQuery(rawQuery)
	if err != nil {
		return true
	}
	for key := range values {
		switch strings.ToLower(key) {
		case "query", "operationname", "variables", "extensions":
			return true
		}
	}
	return false
}

// GraphQLRequest represents a parsed GraphQL request body.
type GraphQLRequest struct {
	Query         string                 `json:"query"`
	OperationName string                 `json:"operationName,omitempty"`
	Variables     map[string]interface{} `json:"variables,omitempty"`
}

// GraphQLRouteMatch contains the result of matching a GraphQL query to a guard tool name.
type GraphQLRouteMatch struct {
	ToolName string
	Owner    string
	Repo     string
	Args     map[string]interface{}
}

// graphqlPattern maps operation name patterns to guard tool names.
type graphqlPattern struct {
	// namePattern matches the GraphQL operation name (case-insensitive)
	namePattern *regexp.Regexp
	// queryPattern matches content within the query string
	queryPattern *regexp.Regexp
	toolName     string
}

// graphqlPatterns is the ordered list of GraphQL operation → tool name mappings.
var graphqlPatterns = []graphqlPattern{
	// Issue operations (singular before plural — more specific first)
	{queryPattern: regexp.MustCompile(`(?i)repository\s*\([^)]*\)\s*\{[^}]*\bissue\s*\(`), toolName: "issue_read"},
	{queryPattern: regexp.MustCompile(`(?i)repository\s*\([^)]*\)\s*\{[^}]*\bissues\s*[\({]`), toolName: "list_issues"},

	// PR operations (singular before plural)
	{queryPattern: regexp.MustCompile(`(?i)repository\s*\([^)]*\)\s*\{[^}]*\bpullRequest\s*\(`), toolName: "pull_request_read"},
	{queryPattern: regexp.MustCompile(`(?i)repository\s*\([^)]*\)\s*\{[^}]*\bpullRequests\s*[\({]`), toolName: "list_pull_requests"},

	// Commit history operations
	{queryPattern: regexp.MustCompile(`(?i)\bhistory\s*[\({]`), toolName: "list_commits"},

	// Discussion operations
	{queryPattern: regexp.MustCompile(`(?i)repository\s*\([^)]*\)\s*\{[^}]*\bdiscussion\s*\(`), toolName: "list_discussions"},
	{queryPattern: regexp.MustCompile(`(?i)repository\s*\([^)]*\)\s*\{[^}]*\bdiscussions\s*[\({]`), toolName: "list_discussions"},
	{queryPattern: regexp.MustCompile(`(?i)repository\s*\([^)]*\)\s*\{[^}]*\bdiscussionCategories\s*[\({]`), toolName: "list_discussion_categories"},

	// Search operations
	{queryPattern: regexp.MustCompile(`(?i)\bsearch\s*\(`), toolName: "search_issues"},

	// Project operations
	{queryPattern: regexp.MustCompile(`(?i)projectV2`), toolName: "list_projects"},

	// Viewer / user profile
	{queryPattern: regexp.MustCompile(`(?i)\bviewer\s*\{`), toolName: "get_me"},

	// Repository info (catch-all for repo-scoped queries)
	{queryPattern: regexp.MustCompile(`(?i)\brepository\s*\(`), toolName: "get_file_contents"},

	// Unknown GraphQL queries are blocked by the handler.
}

var graphqlOrganizationPattern = regexp.MustCompile(`(?i)\borganization\s*\(`)
var graphqlObjectExpressionPattern = regexp.MustCompile(`(?i)\bobject\s*\(\s*expression\s*:`)

// ownerRepoPattern extracts owner and repo from GraphQL variables or query text.
var (
	varOwnerPattern = regexp.MustCompile(`(?i)"owner"\s*:\s*"([^"]+)"`)
	varRepoPattern  = regexp.MustCompile(`(?i)"(?:name|repo)"\s*:\s*"([^"]+)"`)
	// Matches: repository(owner: "X", name: "Y") or repository(owner: $owner, name: $name)
	queryRepoPattern = regexp.MustCompile(`(?i)repository\s*\(\s*owner\s*:\s*(?:"([^"]+)"|\$\w+)\s*,?\s*name\s*:\s*(?:"([^"]+)"|\$\w+)`)
)

// matchGraphQL matches a GraphQL request body to a guard tool name.
func matchGraphQL(body []byte, parsed *graphQLParseCache) *GraphQLRouteMatch {
	var gql GraphQLRequest
	if err := json.Unmarshal(body, &gql); err != nil {
		logGraphQL.Printf("failed to parse GraphQL request: %v", err)
		return nil
	}

	if gql.Query == "" {
		logGraphQL.Printf("empty GraphQL query")
		return nil
	}

	// These sensitive/safe classifications require parsing the top-level
	// selection set, rather than matching arbitrary query text.
	var toolName string
	rootFields, hasRepositoryFields, operationQuery, parsedRootFields := graphqlRootFieldsParsed(gql.Query, gql.OperationName, parsed)
	routingQuery := gql.Query
	if parsedRootFields {
		var ok bool
		routingQuery, ok = graphqlRoutingText(gql.OperationName, operationQuery, parsed)
		if !ok {
			return nil
		}
	}
	if !parsedRootFields && graphqlOrganizationPattern.MatchString(gql.Query) {
		logGraphQL.Print("unparseable organization GraphQL query, blocking request")
		return nil
	}
	if parsedRootFields {
		hasOrganizationRoot := false
		hasFragmentRoot := false
		if len(rootFields) == 1 && (rootFields[0] == "__type" || rootFields[0] == "__schema") {
			toolName = "graphql_introspection"
		} else {
			for _, field := range rootFields {
				switch field {
				case "organization":
					hasOrganizationRoot = true
					toolName = "graphql_organization"
				case "...":
					hasFragmentRoot = true
				}
			}
		}
		if hasFragmentRoot && !hasOrganizationRoot && graphqlOrganizationPattern.MatchString(routingQuery) {
			logGraphQL.Print("fragment-based organization GraphQL query, blocking request")
			return nil
		}
	}

	// Match the query against known patterns.
	if toolName == "" {
		for _, p := range graphqlPatterns {
			if p.namePattern != nil {
				// Not currently used but available for operation name matching
				continue
			}
			if p.queryPattern != nil && p.queryPattern.MatchString(routingQuery) {
				toolName = p.toolName
				break
			}
		}
	}

	if toolName == "" {
		logGraphQL.Printf("no GraphQL pattern match for query: %.100s", gql.Query)
		return nil
	}
	if toolName == "pull_request_read" && hasAliasedPRResourceParsed(gql.Query, parsed) {
		logGraphQL.Print("aliased PR fields cannot be labeled safely, blocking request")
		return nil
	}

	// Extract owner/repo from variables
	ownerRepoQuery := gql.Query
	if parsedRootFields {
		ownerRepoQuery = operationQuery
	}
	owner, repo := extractOwnerRepo(gql.Variables, ownerRepoQuery)

	args := map[string]interface{}{}
	if owner != "" {
		args["owner"] = owner
	}
	if repo != "" {
		args["repo"] = repo
	}
	if toolName == "graphql_organization" {
		args["graphql_root_fields"] = rootFields
		args["graphql_has_repository_fields"] = hasRepositoryFields
	}
	if toolName == "list_commits" {
		// GraphQL history can target arbitrary refs or object expressions.
		args["sha"] = "graphql-history"
	}
	if toolName == "get_file_contents" && graphqlObjectExpressionPattern.MatchString(routingQuery) {
		args["sha"] = "graphql-object"
	}

	// For search queries, extract the "query" argument (contains repo:owner/name)
	// so the guard can determine the repo scope.
	if toolName == "search_issues" || toolName == "search_code" {
		if q := extractSearchQuery(routingQuery, gql.Variables); q != "" {
			args["query"] = q
		}
	}

	logGraphQL.Printf("matched GraphQL → tool=%s owner=%s repo=%s", toolName, owner, repo)
	return &GraphQLRouteMatch{
		ToolName: toolName,
		Owner:    owner,
		Repo:     repo,
		Args:     args,
	}
}

func graphqlRoutingText(operationName, operationQuery string, parsed *graphQLParseCache) (string, bool) {
	doc := parsed.doc
	definitions, err := parsed.definitionSources()
	if err != nil {
		return "", false
	}
	var selected *ast.OperationDefinition
	for _, operation := range doc.Operations {
		if operationName == "" || operation.Name == operationName {
			selected = operation
			break
		}
	}
	if selected == nil {
		return "", false
	}
	fragments := make(map[string]*ast.FragmentDefinition, len(doc.Fragments))
	for _, fragment := range doc.Fragments {
		fragments[fragment.Name] = fragment
	}
	referenced := make(map[string]bool)
	var visit func(ast.SelectionSet)
	visit = func(selections ast.SelectionSet) {
		spreads := make(map[string]bool)
		collectFragmentSpreads(selections, spreads)
		for name := range spreads {
			if referenced[name] {
				continue
			}
			referenced[name] = true
			if fragment := fragments[name]; fragment != nil {
				visit(fragment.SelectionSet)
			}
		}
	}
	visit(selected.SelectionSet)
	var result strings.Builder
	result.WriteString(operationQuery)
	for _, fragment := range doc.Fragments {
		if referenced[fragment.Name] {
			result.WriteByte('\n')
			result.WriteString(string(definitions[fragment.Position.Start].body))
		}
	}
	return result.String(), true
}

func hasAliasedPRResourceParsed(query string, parsed *graphQLParseCache) bool {
	doc, err := parsed.parse(query)
	if err != nil {
		return true
	}
	var check func(ast.SelectionSet) bool
	check = func(selections ast.SelectionSet) bool {
		for _, selection := range selections {
			switch field := selection.(type) {
			case *ast.Field:
				if field.Alias != "" && field.Alias != field.Name {
					return true
				}
				if check(field.SelectionSet) {
					return true
				}
			case *ast.InlineFragment:
				if check(field.SelectionSet) {
					return true
				}
			}
		}
		return false
	}
	for _, operation := range doc.Operations {
		if check(operation.SelectionSet) {
			return true
		}
	}
	for _, fragment := range doc.Fragments {
		if check(fragment.SelectionSet) {
			return true
		}
	}
	return false
}

// graphqlRootFields returns the root fields of the selected query operation.
func graphqlRootFields(query, operationName string) ([]string, bool, string, bool) {
	return graphqlRootFieldsParsed(query, operationName, &graphQLParseCache{})
}

func graphqlRootFieldsParsed(query, operationName string, parsed *graphQLParseCache) ([]string, bool, string, bool) {
	doc, err := parsed.parse(query)
	if err != nil || doc == nil || len(doc.Operations) == 0 {
		logGraphQL.Printf("graphqlRootFields: parse failed or no operations: parseErr=%v", err != nil)
		return nil, false, "", false
	}
	var operation *ast.OperationDefinition
	if operationName == "" {
		if len(doc.Operations) != 1 {
			logGraphQL.Printf("graphqlRootFields: operationName empty but document has %d operations", len(doc.Operations))
			return nil, false, "", false
		}
		operation = doc.Operations[0]
	} else {
		for _, candidate := range doc.Operations {
			if candidate.Name == operationName {
				if operation != nil {
					logGraphQL.Print("graphqlRootFields: duplicate operation name in document")
					return nil, false, "", false
				}
				operation = candidate
			}
		}
	}
	if operation == nil {
		logGraphQL.Print("graphqlRootFields: selected operation not found")
		return nil, false, "", false
	}
	if operation.Operation != ast.Query {
		logGraphQL.Printf("graphqlRootFields: non-query operation type: %s", operation.Operation)
		return nil, false, "", false
	}
	operationQuery, ok := graphqlOperationText(operation, parsed)
	if !ok {
		logGraphQL.Print("graphqlRootFields: failed to extract operation text")
		return nil, false, "", false
	}

	fields := make([]string, 0, len(operation.SelectionSet))
	for _, selection := range operation.SelectionSet {
		switch selection := selection.(type) {
		case *ast.Field:
			fields = append(fields, selection.Name)
		default:
			fields = append(fields, "...")
		}
	}
	logGraphQL.Printf("graphqlRootFields: parsed %d root fields: %v", len(fields), fields)
	return fields, graphqlHasRepositoryFields(operation.SelectionSet, doc.Fragments), operationQuery, len(fields) != 0
}

func graphqlOperationText(operation *ast.OperationDefinition, parsed *graphQLParseCache) (string, bool) {
	definitions, err := parsed.definitionSources()
	if err != nil || operation.Position == nil {
		return "", false
	}
	def, ok := definitions[operation.Position.Start]
	return string(def.body), ok
}

type graphqlDefinitionSource struct {
	full []rune // includes the optional description for forwarding
	body []rune // starts at the operation or fragment token for routing
}

func (c *graphQLParseCache) definitionSources() (map[int]graphqlDefinitionSource, error) {
	if c.err != nil || c.doc == nil {
		return nil, errReadOnlyDenied
	}
	if c.definitions != nil {
		return c.definitions, nil
	}
	doc := c.doc
	source := []rune(c.query)
	defs := make(map[int]graphqlDefinitionSource, len(doc.Operations)+len(doc.Fragments))
	add := func(pos *ast.Position) bool {
		if pos == nil || pos.Start < 0 || pos.Start >= len(source) {
			return false
		}
		if _, exists := defs[pos.Start]; exists {
			return false
		}
		defs[pos.Start] = graphqlDefinitionSource{}
		return true
	}
	for _, operation := range doc.Operations {
		if !add(operation.Position) {
			return nil, errReadOnlyDenied
		}
	}
	for _, fragment := range doc.Fragments {
		if !add(fragment.Position) {
			return nil, errReadOnlyDenied
		}
	}

	// AST descriptions have no span and an empty description looks like no
	// description. Use the preceding non-comment token to find its rune offset.
	spreadStarts := make(map[int]int)
	var previous lexer.Token
	fullStart, bodyStart := 0, -1
	remaining := len(defs)
	err := graphQLTokens(c.query, func(token lexer.Token) {
		if previous.Kind == lexer.Spread {
			spreadStarts[token.Pos.Start] = previous.Pos.Start
		}
		if _, found := defs[token.Pos.Start]; found {
			start := token.Pos.Start
			if previous.Kind == lexer.String || previous.Kind == lexer.BlockString {
				start = previous.Pos.Start
			}
			if bodyStart >= 0 {
				defs[bodyStart] = graphqlDefinitionSource{source[fullStart:start], source[bodyStart:start]}
			}
			fullStart, bodyStart = start, token.Pos.Start
			remaining--
		}
		previous = token
	})
	if err != nil {
		return nil, err
	}
	if remaining != 0 {
		return nil, errReadOnlyDenied
	}
	if bodyStart >= 0 {
		defs[bodyStart] = graphqlDefinitionSource{source[fullStart:], source[bodyStart:]}
	}
	c.definitions, c.spreadStarts = defs, spreadStarts
	return defs, nil
}

func graphqlHasRepositoryFields(
	selectionSet ast.SelectionSet,
	fragments ast.FragmentDefinitionList,
) bool {
	fragmentsByName := make(map[string]*ast.FragmentDefinition, len(fragments))
	for _, fragment := range fragments {
		fragmentsByName[fragment.Name] = fragment
	}
	visitedFragments := make(map[string]bool, len(fragments))
	var hasRepositoryField func(ast.SelectionSet) bool
	hasRepositoryField = func(selections ast.SelectionSet) bool {
		for _, selection := range selections {
			switch selection := selection.(type) {
			case *ast.Field:
				if selection.Name == "repository" || selection.Name == "repositories" {
					return true
				}
				if hasRepositoryField(selection.SelectionSet) {
					return true
				}
			case *ast.InlineFragment:
				if hasRepositoryField(selection.SelectionSet) {
					return true
				}
			case *ast.FragmentSpread:
				if visitedFragments[selection.Name] {
					continue
				}
				visitedFragments[selection.Name] = true
				if fragment := fragmentsByName[selection.Name]; fragment != nil &&
					hasRepositoryField(fragment.SelectionSet) {
					return true
				}
			}
		}
		return false
	}
	return hasRepositoryField(selectionSet)
}

// extractOwnerRepo extracts owner and repo from GraphQL variables and query text.
func extractOwnerRepo(variables map[string]interface{}, query string) (string, string) {
	var owner, repo string

	// Try variables first
	if variables != nil {
		owner = util.GetStringFromMap(variables, "owner")
		repo = util.GetStringFromMap(variables, "name")
		if repo == "" {
			repo = util.GetStringFromMap(variables, "repo")
		}
		logGraphQL.Printf("extractOwnerRepo: from variables: owner=%q repo=%q", owner, repo)
	}

	// Fall back to parsing the query string
	if owner == "" || repo == "" {
		if m := queryRepoPattern.FindStringSubmatch(query); m != nil {
			if m[1] != "" && owner == "" {
				owner = m[1]
			}
			if m[2] != "" && repo == "" {
				repo = m[2]
			}
			logGraphQL.Printf("extractOwnerRepo: from query regex: owner=%q repo=%q", owner, repo)
		}
	}

	// Try parsing raw variable JSON embedded in query (some gh commands inline variables)
	if owner == "" {
		if m := varOwnerPattern.FindStringSubmatch(query); m != nil {
			owner = m[1]
		}
	}
	if repo == "" {
		if m := varRepoPattern.FindStringSubmatch(query); m != nil {
			repo = m[1]
		}
	}

	return owner, repo
}

// searchQueryArgPattern extracts the literal query string from search(query:"...", ...)
var searchQueryArgPattern = regexp.MustCompile(`(?i)\bsearch\s*\(\s*query\s*:\s*"([^"]+)"`)

// extractSearchQuery returns the search query argument from a GraphQL search
// query. It checks variables ($query) first, then inline query text.
func extractSearchQuery(query string, variables map[string]interface{}) string {
	// Check variables for $query
	if variables != nil {
		if v, ok := variables["query"].(string); ok && v != "" {
			logGraphQL.Printf("extractSearchQuery: found in variables: %q", util.TruncateRunes(v, 80))
			return v
		}
	}
	// Parse inline: search(query:"repo:owner/name is:issue", ...)
	if m := searchQueryArgPattern.FindStringSubmatch(query); m != nil {
		logGraphQL.Printf("extractSearchQuery: found inline: %q", util.TruncateRunes(m[1], 80))
		return m[1]
	}
	logGraphQL.Print("extractSearchQuery: no search query found")
	return ""
}

// IsGraphQLPath returns true if the request path is the GraphQL endpoint.
// Accepts /graphql (after prefix strip), /api/v3/graphql (before strip),
// and /api/graphql (GHES-style path used by gh CLI with GH_HOST).
func IsGraphQLPath(path string) bool {
	cleaned := strings.TrimSuffix(path, "/")
	return cleaned == "/graphql" || cleaned == "/api/v3/graphql" || cleaned == "/api/graphql"
}
