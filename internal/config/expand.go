// Package config — expand.go provides ${VAR_NAME} environment variable expansion
// for configuration values loaded from JSON stdin and TOML files.
//
// Why this file uses internal/envutil.LookupEnv rather than GetEnvString:
//
// internal/envutil is a generic, low-level toolkit (GetEnvString, GetEnvIntRaw, …)
// whose default-returning accessors do not distinguish an undefined variable
// from an explicitly empty one. Config expansion treats only an undefined
// variable as an error, so it uses LookupEnv and tracks missing names.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"github.com/github/gh-aw-mcpg/internal/envutil"
	"github.com/github/gh-aw-mcpg/internal/logger"
)

var logExpand = logger.ForFile()

// Variable expression pattern: ${VARIABLE_NAME}
var varExprPattern = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// expandVariablesCore is the shared implementation for variable expansion.
// It works with byte slices and handles the core expansion logic, tracking undefined variables.
// This eliminates code duplication between expandVariables and ExpandRawJSONVariables.
// It returns the expanded bytes, a slice of undefined variable names, and an error
// (currently always nil).
func expandVariablesCore(data []byte, contextDesc string) ([]byte, []string, error) {
	logExpand.Printf("Expanding variables: context=%s", contextDesc)
	var undefinedVars []string

	result := varExprPattern.ReplaceAllFunc(data, func(match []byte) []byte {
		// Extract variable name (remove ${ and })
		varName := string(match[2 : len(match)-1])

		if envValue, exists := envutil.LookupEnv(varName); exists {
			logExpand.Printf("Expanded variable: %s (found in environment)", varName)
			return []byte(envValue)
		}

		// Track undefined variable
		undefinedVars = append(undefinedVars, varName)
		logExpand.Printf("Undefined variable: %s", varName)
		return match // Keep original if undefined
	})

	logExpand.Printf("Variable expansion completed: context=%s, undefined_count=%d", contextDesc, len(undefinedVars))
	return result, undefinedVars, nil
}

// expandVariables expands variable expressions in a string.
// value is the source string and jsonPath identifies the config location for errors.
// It returns the expanded string and an error if any variable is undefined.
func expandVariables(value, jsonPath string) (string, error) {
	result, undefinedVars, _ := expandVariablesCore([]byte(value), fmt.Sprintf("jsonPath=%s", jsonPath))

	if len(undefinedVars) > 0 {
		logExpand.Printf("Variable expansion failed: undefined variables=%v", undefinedVars)
		return "", UndefinedVariable(undefinedVars[0], jsonPath)
	}

	return string(result), nil
}

// ExpandRawJSONVariables expands all ${VAR} expressions in JSON data before schema validation.
// This ensures the schema validates the expanded values, not the variable syntax.
// It collects undefined variables and reports the first undefined variable as an error.
func ExpandRawJSONVariables(data []byte) ([]byte, error) {
	result, undefinedVars, _ := expandVariablesCore(data, "raw JSON data")

	if len(undefinedVars) > 0 {
		logExpand.Printf("Variable expansion failed: undefined variables=%v", undefinedVars)
		return nil, UndefinedVariable(undefinedVars[0], "configuration")
	}

	return result, nil
}

// Guardian configuration is deliberately excluded from global ${VAR} expansion:
// credential references must remain environment names, not become secret values.
func expandStdinVariables(data []byte) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	guardian, present := fields["guardian"]
	if !present {
		return ExpandRawJSONVariables(data)
	}
	logGuardianCfg.Print("Guardian section present, excluding it from variable expansion")
	var parsed *GuardianConfig
	if err := json.Unmarshal(guardian, &parsed); err != nil {
		return nil, err
	}
	if err := parsed.Validate(); err != nil {
		return nil, err
	}
	var stdinCfg StdinConfig
	if err := json.Unmarshal(data, &stdinCfg); err != nil {
		return nil, errors.New("invalid configuration field type")
	}
	if err := validateGuardianStdinForwarding(&stdinCfg); err != nil {
		return nil, err
	}
	delete(fields, "guardian")
	rest, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	if parsed != nil && newGuardianCredentialPolicy(parsed).containsCredential(string(rest)) {
		return nil, errors.New("guardian deployment credentials must not be expanded into configuration")
	}
	expanded, err := ExpandRawJSONVariables(rest)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(expanded, &fields); err != nil {
		return nil, err
	}
	fields["guardian"] = guardian
	return json.Marshal(fields)
}

// expandEnvVariables expands all variable expressions in an env map.
// env is the map to expand and serverName is used for config-path error context.
// It returns a new map with expanded values or an error if any variable is undefined.
func expandEnvVariables(env map[string]string, serverName string) (map[string]string, error) {
	logExpand.Printf("Expanding env variables for server: %s, count=%d", serverName, len(env))
	result := make(map[string]string, len(env))

	for key, value := range env {
		jsonPath := fmt.Sprintf("mcpServers.%s.env.%s", serverName, key)

		expanded, err := expandVariables(value, jsonPath)
		if err != nil {
			return nil, err
		}

		result[key] = expanded
	}

	logExpand.Printf("Env variable expansion completed for server: %s", serverName)
	return result, nil
}

func expandMapInPlace(m *map[string]string, serverName, fieldDesc string) error {
	if len(*m) == 0 {
		return nil
	}

	logStdin.Printf("Server %q: expanding %d %s", serverName, len(*m), fieldDesc)
	expanded, err := expandEnvVariables(*m, serverName)
	if err != nil {
		return fmt.Errorf("server %q: failed to expand %s: %w", serverName, fieldDesc, err)
	}
	*m = expanded
	return nil
}

type envField struct {
	jsonPath string
	value    *string
}

func expandFieldTable(fields []envField) error {
	for _, field := range fields {
		if *field.value == "" {
			continue
		}
		expanded, err := expandVariables(*field.value, field.jsonPath)
		if err != nil {
			return err
		}
		*field.value = expanded
	}
	return nil
}

// expandTracingVariables expands ${VAR} expressions in TracingConfig fields.
// This is called for TOML-loaded configs before validation, mirroring the
// stdin JSON path where ExpandRawJSONVariables handles expansion.
func expandTracingVariables(cfg *TracingConfig) error {
	if cfg == nil {
		return nil
	}

	logExpand.Printf("Expanding tracing config variables: hasEndpoint=%v, hasTraceID=%v, hasSpanID=%v, hasHeaders=%v",
		cfg.Endpoint != "", cfg.TraceID != "", cfg.SpanID != "", cfg.Headers != "")

	if err := expandFieldTable([]envField{
		{jsonPath: "gateway.opentelemetry.endpoint", value: &cfg.Endpoint},
		{jsonPath: "gateway.opentelemetry.traceId", value: &cfg.TraceID},
		{jsonPath: "gateway.opentelemetry.spanId", value: &cfg.SpanID},
		{jsonPath: "gateway.opentelemetry.headers", value: &cfg.Headers},
	}); err != nil {
		return err
	}

	logExpand.Print("Tracing config variable expansion completed")
	return nil
}

func expandAuthVariables(auth *AuthConfig, serverName string) error {
	if auth == nil {
		return nil
	}

	path := fmt.Sprintf("servers.%s.auth.", serverName)
	return expandFieldTable([]envField{
		{jsonPath: path + "audience", value: &auth.Audience},
		{jsonPath: path + "azureTenantId", value: &auth.AzureTenantID},
		{jsonPath: path + "azureClientId", value: &auth.AzureClientID},
		{jsonPath: path + "azureScope", value: &auth.AzureScope},
		{jsonPath: path + "azureCloud", value: &auth.AzureCloud},
	})
}
