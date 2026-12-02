package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/github/gh-aw-mcpg/internal/logger"
	"github.com/github/gh-aw-mcpg/internal/restroute"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/lexer"
)

var logReadOnly = logger.ForFile()

var (
	errReadOnlyDenied        = errors.New("request denied by read-only proxy")
	readOnlyRepositoryPath   = regexp.MustCompile(`^/repos/[^/]+/[^/]+$`)
	readOnlyCollaboratorPath = regexp.MustCompile(`^/repos/[^/]+/[^/]+/collaborators/[^/]+/permission$`)
	methodOverrideHeader     = []string{"X-HTTP-Method-Override", "X-HTTP-Method", "X-Method-Override", "X-Original-Method"}
)

// readOnlyRequestBody validates a request before forwarding. A returned body is
// the selected GraphQL operation with all unselected operations removed.
func readOnlyRequestBody(method, path string, body []byte, headers http.Header) ([]byte, error) {
	if headers != nil {
		for _, name := range methodOverrideHeader {
			if _, ok := headers[http.CanonicalHeaderKey(name)]; ok {
				logReadOnly.Printf("Denied: method override header present: header=%s", name)
				return nil, errReadOnlyDenied
			}
		}
	}

	pathOnly, rawQuery, _ := strings.Cut(path, "?")
	if pathOnly == "" || !strings.HasPrefix(pathOnly, "/") || strings.HasPrefix(pathOnly, "//") ||
		strings.ContainsAny(pathOnly, `%\`) || strings.ContainsAny(pathOnly, "\r\n") {
		logReadOnly.Printf("Denied: malformed or unsafe path: method=%s", method)
		return nil, errReadOnlyDenied
	}
	normalizedPath := StripGHHostPrefix(pathOnly)
	if IsGraphQLPath(pathOnly) || IsGraphQLPath(normalizedPath) {
		if method != http.MethodPost || rawQuery != "" {
			logReadOnly.Printf("Denied: invalid GraphQL request shape: method=%s, hasQuery=%t", method, rawQuery != "")
			return nil, errReadOnlyDenied
		}
		selectedBody, err := selectReadOnlyGraphQLOperation(body)
		if err != nil {
			logReadOnly.Printf("Denied: GraphQL operation selection failed: bodyLen=%d", len(body))
			return nil, errReadOnlyDenied
		}
		return selectedBody, nil
	}

	query, err := url.ParseQuery(rawQuery)
	if err != nil {
		logReadOnly.Printf("Denied: invalid REST query string: method=%s", method)
		return nil, errReadOnlyDenied
	}
	for key := range query {
		for _, name := range []string{"_method", "method", "http_method", "x-http-method-override"} {
			if strings.EqualFold(key, name) {
				logReadOnly.Printf("Denied: method override query parameter present: name=%s", name)
				return nil, errReadOnlyDenied
			}
		}
	}
	if method != http.MethodGet || len(body) != 0 || !isSupportedReadOnlyRESTPath(normalizedPath) {
		logReadOnly.Printf("Denied: REST request not read-only: method=%s, bodyLen=%d", method, len(body))
		return nil, errReadOnlyDenied
	}
	return nil, nil
}

func isSupportedReadOnlyRESTPath(path string) bool {
	if isMetadataPassthroughPath(path) || readOnlyRepositoryPath.MatchString(path) ||
		readOnlyCollaboratorPath.MatchString(path) {
		return true
	}
	for _, candidate := range routes[:len(routes)-1] {
		if restroute.Match(path, candidate.pattern) != nil {
			return true
		}
	}
	return false
}

func selectReadOnlyGraphQLOperation(body []byte) ([]byte, error) {
	return selectReadOnlyGraphQLOperationParsed(body, &graphQLParseCache{})
}

func selectReadOnlyGraphQLOperationParsed(body []byte, parsed *graphQLParseCache) ([]byte, error) {
	var request GraphQLRequest
	decoder := json.NewDecoder(bytes.NewReader(body))
	opening, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	if opening != json.Delim('{') {
		return nil, errReadOnlyDenied
	}
	seen := make(map[string]struct{}, 3)
	operationNamePresent := false
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		key, ok := token.(string)
		if !ok {
			return nil, errReadOnlyDenied
		}
		if _, duplicate := seen[key]; duplicate {
			return nil, errReadOnlyDenied
		}
		seen[key] = struct{}{}
		switch key {
		case "query":
			err = decoder.Decode(&request.Query)
		case "operationName":
			var operationName *string
			err = decoder.Decode(&operationName)
			if operationName != nil {
				operationNamePresent = true
				request.OperationName = *operationName
			}
		case "variables":
			err = decoder.Decode(&request.Variables)
		default:
			return nil, errReadOnlyDenied
		}
		if err != nil {
			return nil, err
		}
	}
	closing, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	if closing != json.Delim('}') {
		return nil, errReadOnlyDenied
	}
	var extra interface{}
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, errReadOnlyDenied
	}
	if request.Query == "" || (operationNamePresent && request.OperationName == "") {
		return nil, errReadOnlyDenied
	}

	doc, err := parsed.parse(request.Query)
	if err != nil || doc == nil || len(doc.Operations) == 0 {
		return nil, errReadOnlyDenied
	}

	var selected *ast.OperationDefinition
	if request.OperationName == "" {
		if len(doc.Operations) != 1 {
			return nil, errReadOnlyDenied
		}
		selected = doc.Operations[0]
	} else {
		for _, operation := range doc.Operations {
			if operation.Name == request.OperationName {
				if selected != nil {
					return nil, errReadOnlyDenied
				}
				selected = operation
			}
		}
	}
	if selected == nil || selected.Operation != ast.Query {
		return nil, errReadOnlyDenied
	}

	// gqlparser positions are rune offsets, not byte offsets.
	runes := []rune(request.Query)
	definitionStarts := make(map[int]int, len(doc.Operations)+len(doc.Fragments))
	for _, operation := range doc.Operations {
		definitionStarts[operation.Position.Start] = operation.Position.Start
	}
	for _, fragment := range doc.Fragments {
		definitionStarts[fragment.Position.Start] = fragment.Position.Start
	}
	tokens, err := graphQLTokens(request.Query)
	if err != nil {
		return nil, errReadOnlyDenied
	}
	var previousToken lexer.Token
	orderedDefinitionPositions := make([]int, 0, len(definitionStarts))
	// AST Description strings have no source span and cannot distinguish an
	// empty description from no description, so track their tokens instead.
	for _, token := range tokens {
		if _, isDefinition := definitionStarts[token.Pos.Start]; isDefinition &&
			(previousToken.Kind == lexer.String || previousToken.Kind == lexer.BlockString) {
			definitionStarts[token.Pos.Start] = previousToken.Pos.Start
		}
		if _, isDefinition := definitionStarts[token.Pos.Start]; isDefinition {
			orderedDefinitionPositions = append(orderedDefinitionPositions, token.Pos.Start)
		}
		previousToken = token
	}

	type definition struct {
		start    int
		end      int
		fragment *ast.FragmentDefinition
	}
	definitionsByPosition := make(map[int]definition, len(doc.Operations)+len(doc.Fragments))
	fragments := make(map[string]*ast.FragmentDefinition, len(doc.Fragments))
	for _, operation := range doc.Operations {
		definitionsByPosition[operation.Position.Start] = definition{start: definitionStarts[operation.Position.Start]}
	}
	for _, fragment := range doc.Fragments {
		if _, duplicate := fragments[fragment.Name]; duplicate {
			return nil, errReadOnlyDenied
		}
		fragments[fragment.Name] = fragment
		definitionsByPosition[fragment.Position.Start] = definition{
			start:    definitionStarts[fragment.Position.Start],
			fragment: fragment,
		}
	}
	definitions := make([]definition, 0, len(definitionsByPosition))
	for _, position := range orderedDefinitionPositions {
		item, ok := definitionsByPosition[position]
		if !ok {
			return nil, errReadOnlyDenied
		}
		definitions = append(definitions, item)
	}
	if len(definitions) != len(definitionsByPosition) {
		return nil, errReadOnlyDenied
	}

	definitionEnds := make(map[int]int, len(definitions))
	for i := range definitions {
		definitions[i].end = len(runes)
		if i+1 < len(definitions) {
			definitions[i].end = definitions[i+1].start
		}
		definitionEnds[definitions[i].start] = definitions[i].end
	}
	definitionSource := func(start int) string {
		end, ok := definitionEnds[start]
		if !ok {
			return ""
		}
		return strings.TrimSpace(string(runes[start:end]))
	}
	var selectedQuery strings.Builder
	selectedQuery.WriteString(definitionSource(definitionStarts[selected.Position.Start]))
	if selectedQuery.Len() == 0 {
		return nil, errReadOnlyDenied
	}

	referenced := make(map[string]bool)
	visiting := make(map[string]bool)
	var includeFragment func(string) error
	includeFragment = func(name string) error {
		if visiting[name] {
			return errReadOnlyDenied
		}
		fragment := fragments[name]
		if fragment == nil {
			return errReadOnlyDenied
		}
		if referenced[name] {
			return nil
		}
		visiting[name] = true
		spreads := make(map[string]bool)
		collectFragmentSpreads(fragment.SelectionSet, spreads)
		for spread := range spreads {
			if err := includeFragment(spread); err != nil {
				return err
			}
		}
		delete(visiting, name)
		referenced[name] = true
		return nil
	}
	spreads := make(map[string]bool)
	collectFragmentSpreads(selected.SelectionSet, spreads)
	for spread := range spreads {
		if err := includeFragment(spread); err != nil {
			return nil, errReadOnlyDenied
		}
	}

	for _, item := range definitions {
		if item.fragment != nil && referenced[item.fragment.Name] {
			selectedQuery.WriteByte('\n')
			selectedQuery.WriteString(definitionSource(item.start))
		}
	}
	if selectedQuery.Len() == 0 {
		return nil, errReadOnlyDenied
	}
	selectedBody, err := json.Marshal(GraphQLRequest{
		Query:     strings.TrimSpace(selectedQuery.String()),
		Variables: request.Variables,
	})
	if err != nil {
		return nil, errReadOnlyDenied
	}
	return selectedBody, nil
}

func collectFragmentSpreads(selections ast.SelectionSet, spreads map[string]bool) {
	for _, selection := range selections {
		switch selection := selection.(type) {
		case *ast.FragmentSpread:
			spreads[selection.Name] = true
		case *ast.Field:
			collectFragmentSpreads(selection.SelectionSet, spreads)
		case *ast.InlineFragment:
			collectFragmentSpreads(selection.SelectionSet, spreads)
		}
	}
}
