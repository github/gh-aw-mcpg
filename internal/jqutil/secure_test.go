package jqutil

import (
	"context"
	"fmt"
	"testing"

	"github.com/itchyny/gojq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSecureCompileOpts_DisablesENV(t *testing.T) {
	for _, filter := range []string{"$ENV", "env"} {
		t.Run(filter, func(t *testing.T) {
			query, err := gojq.Parse(filter)
			require.NoError(t, err)

			code, err := gojq.Compile(query, SecureCompileOpts...)
			require.NoError(t, err)

			iter := code.RunWithContext(context.Background(), nil)
			v, ok := iter.Next()
			require.True(t, ok, "expected a result from %s query", filter)

			envMap, ok := v.(map[string]any)
			require.True(t, ok, "expected %s to return a map, got %T", filter, v)
			assert.Empty(t, envMap, "%s should be empty when environment loader is disabled", filter)
		})
	}
}

func TestSecureCompileOpts_AllowsNormalFilters(t *testing.T) {
	query, err := gojq.Parse(`.name`)
	require.NoError(t, err)

	code, err := gojq.Compile(query, SecureCompileOpts...)
	require.NoError(t, err)

	input := map[string]any{"name": "test-value", "count": 42}
	iter := code.RunWithContext(context.Background(), input)
	v, ok := iter.Next()
	require.True(t, ok)
	assert.Equal(t, "test-value", v)
}

func TestParseErrorDetails_ParseErrors(t *testing.T) {
	tests := []struct {
		name   string
		filter string
		want   string
	}{
		{name: "invalid token", filter: "!!!", want: ` at offset 1 (token "!")`},
		{name: "EOF token", filter: ".foo |", want: ` at offset 6 (token "<EOF>")`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := gojq.Parse(tt.filter)
			require.Error(t, err)
			assert.Equal(t, tt.want, ParseErrorDetails(err))
		})
	}
}

func TestParseErrorDetails_WrappedParseError(t *testing.T) {
	_, err := gojq.Parse("!!!")
	require.Error(t, err)

	details := ParseErrorDetails(fmt.Errorf("compile filter: %w", err))
	assert.Equal(t, ` at offset 1 (token "!")`, details)
}

func TestParseErrorDetails_NonParseError(t *testing.T) {
	// A plain non-ParseError should return an empty string.
	details := ParseErrorDetails(fmt.Errorf("some other error"))
	assert.Empty(t, details)
}

func TestParseErrorDetails_NilError(t *testing.T) {
	details := ParseErrorDetails(nil)
	assert.Empty(t, details)
}
