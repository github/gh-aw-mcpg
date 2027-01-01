package main

import (
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAgentFinishedCredentialIsolation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("agent-finished uses a Unix shell")
	}
	makePath, err := exec.LookPath("make")
	if err != nil {
		t.Skip("make is not installed")
	}

	credentials := []string{
		"GITHUB_MCP_SERVER_TOKEN", "GITHUB_TOKEN", "GH_TOKEN", "GITHUB_PERSONAL_ACCESS_TOKEN",
		"GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN", "TAVILY_API_KEY",
		"ACTIONS_ID_TOKEN_REQUEST_TOKEN", "COPILOT_API_KEY", "COPILOT_DUMMY_BYOK", "COPILOT_GITHUB_TOKEN", "GIT_TOKEN",
		"GH_AW_CI_TRIGGER_TOKEN", "GH_AW_GITHUB_MCP_SERVER_TOKEN", "GH_AW_GITHUB_TOKEN", "GH_AW_MENTIONS_GITHUB_TOKEN",
		"SECRET_GH_AW_GITHUB_MCP_SERVER_TOKEN", "SECRET_GH_AW_GITHUB_TOKEN", "SECRET_GITHUB_TOKEN",
	}
	var environment []string
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if !strings.HasPrefix(name, "MAKE") && name != "MFLAGS" && name != "AWMG_SKIP_CREDENTIAL_TESTS" {
			environment = append(environment, entry)
		}
	}
	for _, name := range credentials {
		environment = append(environment, name+"=test-value")
	}

	t.Run("environment credentials removed", func(t *testing.T) {
		cmd := exec.Command(makePath, "-n", "agent-finished")
		cmd.Env = environment
		output, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s", output)
		for _, name := range credentials {
			assert.Contains(t, string(output), "-u "+name+" ")
		}
		assert.Contains(t, string(output), "Running agent-finished checks...")
	})

	for _, tc := range []struct {
		name  string
		args  []string
		flags string
	}{
		{"command-line token", []string{"-n", "-i", "agent-finished", "GH_ENTERPRISE_TOKEN=test-value"}, ""},
		{"dummy service key", []string{"-n", "agent-finished", "COPILOT_API_KEY=test-value", "AGENT_CREDENTIAL_VARS="}, ""},
		{"inherited ignore-errors", []string{"-n", "agent-finished", "GITHUB_ENTERPRISE_TOKEN=test-value"}, "-i"},
		{"skip override", []string{"-n", "-i", "agent-finished", "AWMG_SKIP_CREDENTIAL_TESTS=0"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(makePath, tc.args...)
			cmd.Env = append(append([]string{}, environment...), "MAKEFLAGS="+tc.flags)
			output, _ := cmd.CombinedOutput()
			assert.Contains(t, string(output), "Credential isolation required")
			assert.NotContains(t, string(output), "Running agent-finished checks...")
		})
	}
}
