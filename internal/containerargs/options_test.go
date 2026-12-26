package containerargs

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestRuntimeArgs(t *testing.T) {
	tests := []struct {
		name   string
		args   []string
		want   []string
		wantOK bool
	}{
		{
			name:   "simple run",
			args:   []string{"docker", "run", "--rm", "-i", "img", "cmd"},
			want:   []string{"docker", "run", "--rm", "-i"},
			wantOK: true,
		},
		{
			name:   "run is case-insensitive",
			args:   []string{"docker", "RUN", "img"},
			want:   []string{"docker", "RUN"},
			wantOK: true,
		},
		{
			name:   "global option value before run is skipped",
			args:   []string{"docker", "-H", "tcp://host:2375", "run", "img"},
			want:   []string{"docker", "-H", "tcp://host:2375", "run"},
			wantOK: true,
		},
		{
			name:   "attached global option value before run",
			args:   []string{"podman", "--host=tcp://host", "run", "img"},
			want:   []string{"podman", "--host=tcp://host", "run"},
			wantOK: true,
		},
		{
			name:   "value-taking run options do not end at their value",
			args:   []string{"docker", "run", "-e", "A=1", "--network", "host", "-v", "/a:/b", "img", "-x"},
			want:   []string{"docker", "run", "-e", "A=1", "--network", "host", "-v", "/a:/b"},
			wantOK: true,
		},
		{
			name:   "double dash marks image boundary",
			args:   []string{"docker", "run", "--rm", "--", "img"},
			want:   []string{"docker", "run", "--rm", "--"},
			wantOK: true,
		},
		{
			name:   "double dash without image",
			args:   []string{"docker", "run", "--"},
			want:   []string{"docker", "run", "--"},
			wantOK: false,
		},
		{
			name: "no run subcommand",
			args: []string{"docker", "ps"},
		},
		{
			name: "no image after options",
			args: []string{"docker", "run", "--rm", "-i"},
		},
		{
			name: "empty args",
			args: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := RuntimeArgs(tt.args)
			assert.Equal(t, tt.wantOK, ok)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestParseOption(t *testing.T) {
	tests := []struct {
		name          string
		arg           string
		wantOption    string
		wantValue     string
		wantNeedsNext bool
	}{
		{name: "long option with attached value", arg: "--env=A=1", wantOption: "--env", wantValue: "A=1"},
		{name: "long option needing next arg", arg: "--env", wantOption: "--env", wantNeedsNext: true},
		{name: "long boolean flag", arg: "--rm", wantOption: "--rm"},
		{name: "short option with attached value", arg: "-eA=1", wantOption: "-e", wantValue: "A=1"},
		{name: "short option with equals value", arg: "-e=A=1", wantOption: "-e", wantValue: "A=1"},
		{name: "short option needing next arg", arg: "-e", wantOption: "-e", wantNeedsNext: true},
		{name: "short cluster ending in value flag", arg: "-ie", wantOption: "-e", wantNeedsNext: true},
		{name: "short cluster of boolean flags", arg: "-it"},
		{name: "non-option", arg: "img"},
		{name: "empty", arg: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			option, value, needsNext := ParseOption(tt.arg)
			assert.Equal(t, tt.wantOption, option)
			assert.Equal(t, tt.wantValue, value)
			assert.Equal(t, tt.wantNeedsNext, needsNext)
		})
	}
}

type envVisit struct {
	flag, index int
	assignment  string
}

func TestWalkEnv(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantVisits []envVisit
		wantFile   bool
		wantHost   bool
	}{
		{
			name: "all env forms",
			args: []string{"-e", "A=1", "--env", "B=2", "--env=C=3", "-eD=4"},
			wantVisits: []envVisit{
				{0, 1, "A=1"},
				{2, 3, "B=2"},
				{4, 4, "C=3"},
				{5, 5, "D=4"},
			},
		},
		{
			name:     "env-file separate and attached",
			args:     []string{"--env-file", "f.env"},
			wantFile: true,
		},
		{
			name:     "env-file attached",
			args:     []string{"--env-file=f.env"},
			wantFile: true,
		},
		{
			name:     "env-host bare enables host",
			args:     []string{"--env-host"},
			wantHost: true,
		},
		{
			name: "env-host false disables host",
			args: []string{"--env-host=false"},
		},
		{
			name:       "stops at double dash",
			args:       []string{"-e", "A=1", "--", "-e", "B=2", "--env-file=x"},
			wantVisits: []envVisit{{0, 1, "A=1"}},
		},
		{
			name: "trailing env flag without value is ignored",
			args: []string{"--rm", "-e"},
		},
		{
			name: "value of another option is not an env flag",
			args: []string{"--name", "-e", "A=1"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var visits []envVisit
			file, host := WalkEnv(tt.args, func(flag, index int, assignment string) {
				visits = append(visits, envVisit{flag, index, assignment})
			})
			assert.Equal(t, tt.wantVisits, visits)
			assert.Equal(t, tt.wantFile, file)
			assert.Equal(t, tt.wantHost, host)
		})
	}
}
