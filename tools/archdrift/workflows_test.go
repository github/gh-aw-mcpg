package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRegistryOverlapSearch(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq is required to exercise the overlap search")
	}
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "weekly-table-driven-registry-refactorer.md"))
	require.NoError(t, err)
	_, search, ok := strings.Cut(string(data), "gh api --method GET search/issues")
	require.True(t, ok)
	_, query, ok := strings.Cut(search, "jq -e '")
	require.True(t, ok)
	query, _, ok = strings.Cut(query, "'\n```")
	require.True(t, ok)

	const issue = `{"number":1,"title":"Issue"}`
	const pr = `{"number":2,"title":"PR","pull_request":{}}`
	const page = `{"incomplete_results":false,"total_count":2,"items":[`
	for _, tc := range []struct {
		name, input, want string
	}{
		{"empty", `[{"incomplete_results":false,"total_count":0,"items":[]}]`, `[]`},
		{"rewrapped incomplete or fully filtered", `[{"incomplete_results":false,"total_count":0,"items":[]}]`, `[]`},
		{"paginated", `[` + page + issue + `]},` + page + pr + `]}]`, `[{"number":1,"title":"Issue","pull_request":null},` + pr + `]`},
		{"proxy counts", `[{"incomplete_results":false,"total_count":1,"items":[` + issue + `]},{"incomplete_results":false,"total_count":0,"items":[]}]`, `[{"number":1,"title":"Issue","pull_request":null}]`},
		{"rewrapped partial filtering", `[{"incomplete_results":false,"total_count":1,"items":[` + issue + `]}]`, `[{"number":1,"title":"Issue","pull_request":null}]`},
		{"no pages", `[]`, ""},
		{"partial", `[{"incomplete_results":true,"total_count":0,"items":[]}]`, ""},
		{"missing page", `[` + page + issue + `]}]`, ""},
		{"duplicate", `[` + page + issue + `,` + issue + `]}]`, ""},
		{"placeholder", `[` + page + issue + `,{"number":0,"title":"PR"}]}]`, ""},
		{"missing title", `[` + page + issue + `,{"number":2}]}]`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command("jq", "-e", query)
			cmd.Stdin = strings.NewReader(tc.input)
			output, err := cmd.CombinedOutput()
			if tc.want == "" {
				require.Error(t, err)
				return
			}
			require.NoError(t, err, "%s", output)
			assert.JSONEq(t, `{"coverage":"unverified","items":`+tc.want+`}`, string(output))
		})
	}
}

func TestPortfolioGuardProvenance(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq is required to exercise the workflow guards")
	}
	files := []string{
		"shared/arch-drift-common.md",
		"weekly-small-utility-consolidator.md",
		"weekly-package-boundary-extractor.md",
		"weekly-table-driven-registry-refactorer.md",
		"weekly-typed-boundary-contract-ratchet.md",
	}
	for _, file := range files {
		t.Run(file, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", file))
			require.NoError(t, err)
			_, query, ok := strings.Cut(string(data), "if jq -e --arg repo \"$REPOSITORY\" '")
			require.True(t, ok)
			query, _, ok = strings.Cut(query, "' /tmp/gh-aw/agent/arch-drift-draft-prs.json")
			require.True(t, ok)
			pr := map[string]any{
				"author":              map[string]any{"login": "github-actions[bot]"},
				"headRefName":         "arch-drift/example",
				"headRepository":      map[string]any{"name": "gh-aw-mcpg"},
				"headRepositoryOwner": map[string]any{"login": "github"},
				"isCrossRepository":   false,
				"body":                "<!-- gh-aw-workflow-id: weekly-small-utility-consolidator -->",
			}
			check := func(want bool) {
				t.Helper()
				input, err := json.Marshal([]any{pr})
				require.NoError(t, err)
				cmd := exec.Command("jq", "-e", "--arg", "repo", "github/gh-aw-mcpg", query)
				cmd.Stdin = strings.NewReader(string(input))
				output, err := cmd.Output()
				if want {
					require.NoError(t, err)
					assert.Equal(t, "true", strings.TrimSpace(string(output)))
				} else {
					require.Error(t, err)
					assert.Equal(t, "false", strings.TrimSpace(string(output)))
				}
			}
			check(true)
			pr["author"] = map[string]any{"login": "unrelated"}
			check(false)
			pr["author"] = map[string]any{"login": "github-actions[bot]"}
			pr["isCrossRepository"] = true
			check(false)
			pr["isCrossRepository"] = false
			pr["headRefName"] = "other/example"
			check(false)
			pr["headRefName"] = "arch-drift/example"
			pr["headRepositoryOwner"] = map[string]any{"login": "other"}
			check(false)
		})
	}
}

func TestSmokeGatewayImageConsumers(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", ".github", "workflows", "smoke-*.lock.yml"))
	require.NoError(t, err)
	require.NotEmpty(t, files)
	for _, file := range files {
		data, err := os.ReadFile(file)
		require.NoError(t, err)
		lock := string(data)
		if strings.Contains(lock, "gh-aw-mcpg:v0.5.17@sha256:") {
			assert.NotContains(t, lock, "Build MCP Gateway from source (local)")
			continue
		}
		if !strings.Contains(lock, "gh-aw-mcpg:latest@sha256:") {
			continue
		}
		assert.NotContains(t, lock, "Build MCP Gateway from source (local)", file)
		consumers := 0
		for _, line := range strings.Split(lock, "\n") {
			if strings.Contains(line, "MCP_GATEWAY_DOCKER_COMMAND=") ||
				strings.Contains(line, "CLI_PROXY_IMAGE:") || strings.Contains(line, "DIFC_PROXY_IMAGE:") {
				consumers++
				assert.Contains(t, line, "ghcr.io/github/gh-aw-mcpg:latest@sha256:", file)
			}
		}
		assert.Positive(t, consumers, file)
	}
}
func TestWorkflowPublicationPolicy(t *testing.T) {
	workflows := []string{
		"weekly-small-utility-consolidator",
		"weekly-package-boundary-extractor",
		"weekly-table-driven-registry-refactorer",
		"weekly-typed-boundary-contract-ratchet",
	}
	for _, workflow := range workflows {
		t.Run(workflow, func(t *testing.T) {
			path := filepath.Join("..", "..", ".github", "workflows", workflow+".lock.yml")
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			lock := string(data)
			assert.Contains(t, lock, `group: "arch-drift-publish-${{ github.repository }}"`)
			assert.Contains(t, lock, "Recheck architecture-drift draft PR portfolio")
			assert.GreaterOrEqual(t, strings.Count(lock, `.author.login == "github-actions[bot]"`), 2)
			assert.GreaterOrEqual(t, strings.Count(lock, `startswith("arch-drift/")`), 2)
			count := 0
			for _, line := range strings.Split(lock, "\n") {
				line = strings.TrimSpace(line)
				var prefix string
				switch {
				case strings.HasPrefix(line, "GH_AW_SAFE_OUTPUTS_CONFIG: "):
					prefix = "GH_AW_SAFE_OUTPUTS_CONFIG: "
				case strings.HasPrefix(line, "GH_AW_SAFE_OUTPUTS_HANDLER_CONFIG: "):
					prefix = "GH_AW_SAFE_OUTPUTS_HANDLER_CONFIG: "
				default:
					continue
				}
				raw, err := strconv.Unquote(strings.TrimPrefix(line, prefix))
				require.NoError(t, err)
				var config struct {
					CreatePullRequest struct {
						Draft         bool     `json:"draft"`
						BranchPrefix  string   `json:"branch_prefix"`
						Max           int      `json:"max"`
						MaxPatchFiles int      `json:"max_patch_files"`
						AllowedFiles  []string `json:"allowed_files"`
					} `json:"create_pull_request"`
				}
				require.NoError(t, json.Unmarshal([]byte(raw), &config))
				assert.True(t, config.CreatePullRequest.Draft)
				assert.Equal(t, "arch-drift/", config.CreatePullRequest.BranchPrefix)
				assert.Equal(t, 1, config.CreatePullRequest.Max)
				assert.Equal(t, 12, config.CreatePullRequest.MaxPatchFiles)
				assert.Equal(t, []string{"*.go", "*_test.go", "internal/**/*.go", "guards/github-guard/rust-guard/src/**/*.rs"}, config.CreatePullRequest.AllowedFiles)
				count++
			}
			assert.Equal(t, 2, count)
		})
	}
}
