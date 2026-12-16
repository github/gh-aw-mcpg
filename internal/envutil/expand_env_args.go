package envutil

import (
	"strings"

	"github.com/github/gh-aw-mcpg/internal/containerargs"
	"github.com/github/gh-aw-mcpg/internal/logger"
)

var logExpand = logger.New("envutil:expand")

// WalkDockerEnvArgs iterates named Docker-style passthrough env args
// and calls fn with the index of the -e or --env flag, the variable name, its current
// process value, and whether the variable exists in the environment.
func WalkDockerEnvArgs(args []string, fn func(index int, varName, value string, found bool)) {
	walkPassthrough(args, func(flag, _ int, name, value string, found bool) {
		fn(flag, name, value, found)
	})
}

func walkPassthrough(args []string, fn func(flag, index int, name, value string, found bool)) {
	if runtimeArgs, ok := containerargs.RuntimeArgs(args); ok {
		args = runtimeArgs
	}
	containerargs.WalkEnv(args, func(flag, index int, name string) {
		if name == "" || strings.Contains(name, "=") || strings.HasSuffix(name, "*") {
			return
		}
		value, found := LookupEnv(name)
		fn(flag, index, name, value, found)
	})
}

// ExpandEnvArgs expands Docker -e and --env flags that reference environment variables.
// Converts "-e VAR_NAME" to "-e VAR_NAME=value" by reading from the process environment.
// If the variable is not set, the flag is passed through unchanged.
// This behavior is intentionally different from config expansion in internal/config/expand.go,
// which fails hard when a referenced variable is undefined.
func ExpandEnvArgs(args []string) []string {
	logExpand.Printf("Expanding env args: input_count=%d", len(args))
	result := append([]string{}, args...)
	walkPassthrough(args, func(_, index int, varName, value string, found bool) {
		if found {
			logExpand.Printf("Expanding env var: name=%s", varName)
			result[index] += "=" + value
			return
		}
		logExpand.Printf("Env var not found in process environment: name=%s", varName)
	})

	logExpand.Printf("Env args expansion complete: output_count=%d", len(result))
	return result
}
