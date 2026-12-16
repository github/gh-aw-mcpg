package config

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/github/gh-aw-mcpg/internal/containerargs"
	"github.com/github/gh-aw-mcpg/internal/envutil"
	"github.com/github/gh-aw-mcpg/internal/util"
)

const (
	containerRuntimeDocker = "docker"
	containerRuntimePodman = "podman"
)

func isWhitespaceOnly(s string) bool {
	return strings.TrimSpace(s) == "" && s != ""
}

func normalizeContainerRuntime(runtime string) string {
	return util.NormalizeStringCI(runtime)
}

func runtimeCommandForName(runtime string) string {
	if normalizeContainerRuntime(runtime) == containerRuntimePodman {
		return containerRuntimePodman
	}
	return containerRuntimeDocker
}

func validateContainerRuntimeValue(value, fieldName string) error {
	if isWhitespaceOnly(value) {
		return fmt.Errorf("%s must not be empty or whitespace-only when set", fieldName)
	}
	normalized := normalizeContainerRuntime(value)
	switch normalized {
	case "", containerRuntimeDocker, containerRuntimePodman:
		return nil
	default:
		return fmt.Errorf("%s must be one of: docker, podman (got: %q)", fieldName, value)
	}
}

func validateContainerRuntimeCommandNotBlank(command, fieldName, jsonPath string) error {
	if isWhitespaceOnly(command) {
		return InvalidValue(fieldName, fmt.Sprintf("%s cannot be empty or whitespace only", fieldName),
			jsonPath, "Provide a non-empty runtime command path/name or remove the field")
	}
	return nil
}

func configuredContainerRuntimeName(configRuntime string) string {
	runtime := normalizeContainerRuntime(configRuntime)
	if runtime == "" {
		runtime = DefaultContainerRuntime
	}
	return runtime
}

func effectiveContainerRuntimeName(configRuntime string) string {
	runtime := configuredContainerRuntimeName(configRuntime)

	// Env override takes precedence over config.
	if envRuntimeRaw := envutil.GetEnvString("MCP_GATEWAY_CONTAINER_RUNTIME", ""); envRuntimeRaw != "" {
		if isWhitespaceOnly(envRuntimeRaw) {
			logConfig.Printf("Ignoring whitespace-only MCP_GATEWAY_CONTAINER_RUNTIME value")
		} else if err := validateContainerRuntimeValue(envRuntimeRaw, "MCP_GATEWAY_CONTAINER_RUNTIME"); err != nil {
			logConfig.Printf("Ignoring invalid MCP_GATEWAY_CONTAINER_RUNTIME=%q: %v", envRuntimeRaw, err)
		} else {
			runtime = normalizeContainerRuntime(envRuntimeRaw)
			logConfig.Printf("Container runtime overridden by MCP_GATEWAY_CONTAINER_RUNTIME: %q", runtime)
		}
	}
	logConfig.Printf("Effective container runtime name: %q (config=%q)", runtime, configRuntime)
	return runtime
}

func containerRuntimeCommand(gateway *GatewayConfig, runtime string) string {
	if gateway != nil {
		if cmd := strings.TrimSpace(gateway.ContainerRuntimeCommand); cmd != "" {
			logConfig.Printf("Container runtime command overridden by gateway config: %q", cmd)
			return cmd
		}
	}
	return runtimeCommandForName(runtime)
}

// effectiveContainerRuntimeCommand applies the environment override unless Dockerless selects Podman.
func effectiveContainerRuntimeCommand(gateway *GatewayConfig) string {
	if gateway != nil && gateway.Dockerless {
		return containerRuntimeCommand(gateway, containerRuntimePodman)
	}

	runtime := DefaultContainerRuntime
	if gateway != nil {
		runtime = gateway.ContainerRuntime
	}
	command := containerRuntimeCommand(gateway, effectiveContainerRuntimeName(runtime))
	logConfig.Printf("Effective container runtime command: %q", command)
	return command
}

// configuredContainerRuntimeCommand resolves the configured command without consulting the environment.
func configuredContainerRuntimeCommand(gateway *GatewayConfig) string {
	runtime := DefaultContainerRuntime
	if gateway != nil {
		runtime = configuredContainerRuntimeName(gateway.ContainerRuntime)
	}
	command := containerRuntimeCommand(gateway, runtime)
	logConfig.Printf("Configured container runtime command: %q", command)
	return command
}

// EffectiveContainerRuntimeCommand returns the runtime executable used for container launches.
func EffectiveContainerRuntimeCommand(gateway *GatewayConfig) string {
	return effectiveContainerRuntimeCommand(gateway)
}

func containerRuntimeArgs(args []string) ([]string, bool) {
	runtimeArgs, ok := containerargs.RuntimeArgs(args)
	return slices.Clone(runtimeArgs), ok
}

// EffectiveContainerRuntimeArgs returns explicit runtime arguments, parsed
// runtime options, or the original arguments if parsing cannot find an image.
func (s *ServerConfig) EffectiveContainerRuntimeArgs() []string {
	if s.ContainerRuntimeArgs != nil {
		return s.ContainerRuntimeArgs
	}
	if args, ok := containerRuntimeArgs(s.Args); ok {
		return args
	}
	return s.Args
}

// WalkContainerEnvArgs visits Docker/Podman runtime environment assignments.
// args must contain only runtime options, not image or container arguments.
// present is false for an unset inherited variable or the original wildcard
// pattern; matching wildcard variables are also visited with present=true.
// The return value reports an env-file or enabled env-host option, which cannot
// be treated as an isolated, fully enumerated environment.
func WalkContainerEnvArgs(args []string, visit func(name, value string, present bool)) (unbounded bool) {
	file, host := containerargs.WalkEnv(args, func(_, _ int, assignment string) {
		name, value, explicit := strings.Cut(assignment, "=")
		if explicit {
			visit(name, value, true)
		} else if strings.HasSuffix(name, "*") {
			visit(name, "", false)
			prefix := strings.TrimSuffix(name, "*")
			for _, entry := range os.Environ() {
				envName, envValue, _ := strings.Cut(entry, "=")
				if strings.HasPrefix(envName, prefix) {
					visit(envName, envValue, true)
				}
			}
		} else {
			value, present := os.LookupEnv(name)
			visit(name, value, present)
		}
	})
	if host {
		for _, entry := range os.Environ() {
			name, value, _ := strings.Cut(entry, "=")
			visit(name, value, true)
		}
	}
	return file || host
}
