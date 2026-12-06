package config

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWalkContainerEnvArgs(t *testing.T) {
	t.Setenv("WALK_ENV_UNKNOWN", "unknown-secret")
	t.Setenv("WALK_ENV_PREFIX_ONE", "first-secret")
	t.Setenv("WALK_ENV_PREFIX_TWO", "second-secret")
	t.Setenv("WALK_ENV_NOT_SET_FOR_TEST", "")
	require.NoError(t, os.Unsetenv("WALK_ENV_NOT_SET_FOR_TEST"))
	type entry struct {
		name, value string
		present     bool
	}
	for _, tt := range []struct {
		name      string
		args      []string
		want      []entry
		unbounded bool
	}{
		{"grouped inherited", []string{"run", "-ie", "WALK_ENV_UNKNOWN"}, []entry{{"WALK_ENV_UNKNOWN", "unknown-secret", true}}, false},
		{"grouped attached", []string{"-iteWALK_ENV_UNKNOWN"}, []entry{{"WALK_ENV_UNKNOWN", "unknown-secret", true}}, false},
		{"grouped assignment", []string{"-ite=WALK_OTHER=explicit-secret"}, []entry{{"WALK_OTHER", "explicit-secret", true}}, false},
		{"long assignment", []string{"--env=WALK_OTHER=explicit-secret"}, []entry{{"WALK_OTHER", "explicit-secret", true}}, false},
		{"empty explicit", []string{"-e", "WALK_ENV_UNKNOWN="}, []entry{{"WALK_ENV_UNKNOWN", "", true}}, false},
		{"unset inherited", []string{"--env", "WALK_ENV_NOT_SET_FOR_TEST"}, []entry{{"WALK_ENV_NOT_SET_FOR_TEST", "", false}}, false},
		{"wildcard", []string{"--env=WALK_ENV_PREFIX_*"}, []entry{
			{"WALK_ENV_PREFIX_*", "", false}, {"WALK_ENV_PREFIX_ONE", "first-secret", true}, {"WALK_ENV_PREFIX_TWO", "second-secret", true},
		}, false},
		{"literal wildcard assignment", []string{"-e", "WALK_ENV_PREFIX_*=literal"}, []entry{{"WALK_ENV_PREFIX_*", "literal", true}}, false},
		{"preceding short value", []string{"-iv", "--env=WALK_ENV_UNKNOWN"}, nil, false},
		{"preceding long value", []string{"--label", "--env=WALK_ENV_UNKNOWN"}, nil, false},
		{"end of options", []string{"--", "-e", "WALK_ENV_UNKNOWN"}, nil, false},
		{"env file", []string{"--env-file", "deployment.env"}, nil, true},
		{"env file equals", []string{"--env-file=deployment.env"}, nil, true},
		{"disabled host", []string{"--env-host=false"}, nil, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var got []entry
			unbounded := WalkContainerEnvArgs(tt.args, func(name, value string, present bool) {
				got = append(got, entry{name, value, present})
			})
			assert.Equal(t, tt.unbounded, unbounded)
			assert.ElementsMatch(t, tt.want, got)
		})
	}
}

func TestWalkContainerEnvArgsHost(t *testing.T) {
	t.Setenv("WALK_ENV_HOST_UNKNOWN", "host-secret")
	found := false
	unbounded := WalkContainerEnvArgs([]string{"--env-host"}, func(name, value string, present bool) {
		if name == "WALK_ENV_HOST_UNKNOWN" {
			found = present && value == "host-secret"
		}
	})
	assert.True(t, unbounded)
	assert.True(t, found)
}
