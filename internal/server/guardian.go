package server

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/github/gh-aw-mcpg/internal/acs"
	"github.com/github/gh-aw-mcpg/internal/config"
	"github.com/github/gh-aw-mcpg/internal/logger"
	"github.com/github/gh-aw-mcpg/internal/util"
)

var logGuardian = logger.ForFile()

func guardianCredentials(cfg *config.Config) []string {
	values := cfg.GetAgentIDs()
	for _, backend := range cfg.Servers {
		if backend == nil {
			continue
		}
		for name, header := range backend.Headers {
			if !guardianNonSecretSetting(name, header) {
				values = append(values, header)
			}
			if !strings.EqualFold(name, "Authorization") && !strings.EqualFold(name, "Proxy-Authorization") {
				continue
			}
			fields := strings.Fields(header)
			if len(fields) == 2 {
				values = append(values, fields[1])
				if strings.EqualFold(fields[0], "Basic") {
					if decoded, err := base64.StdEncoding.DecodeString(fields[1]); err == nil {
						values = append(values, string(decoded))
						if _, password, found := strings.Cut(string(decoded), ":"); found {
							values = append(values, password)
						}
					}
				}
			}
		}
		for name, value := range backend.Env {
			if value == "" {
				value = os.Getenv(name)
			}
			if !guardianNonSecretSetting(name, value) {
				values = append(values, value)
			}
		}
		args := backend.ContainerRuntimeArgs
		if args == nil {
			var ok bool
			args, ok = config.ContainerRuntimeOptions(backend.Args)
			if !ok {
				args = backend.Args
			}
		}
		config.WalkContainerEnvArgs(args, func(name, value string, found bool) {
			if found && !guardianNonSecretSetting(name, value) {
				values = append(values, value)
			}
		})
	}
	logGuardian.Printf("Collected %d guardian credential values from %d backend servers", len(values), len(cfg.Servers))
	return values
}

func guardianNonSecretSetting(name, value string) bool {
	switch strings.ToUpper(name) {
	case "NO_COLOR":
		return value == "1"
	case "TERM":
		return value == "dumb"
	case "CONTENT-TYPE", "ACCEPT":
		return strings.EqualFold(value, "application/json")
	}
	return false
}

type guardianCall struct {
	client     *acs.Client
	invocation *acs.Invocation
	event      logger.GuardianEvent
	attempted  bool
	executed   bool
	withheld   bool
}

func (us *UnifiedServer) newGuardianCall(sessionID, serverID, toolName string) (*guardianCall, error) {
	if us.guardian == nil || !us.guardian.InScope(serverID) {
		logGuardian.Printf("Guardian not in scope: serverID=%s, tool=%s", serverID, toolName)
		return nil, nil
	}
	logGuardian.Printf("Creating guardian call: serverID=%s, tool=%s, session=%s", serverID, toolName, sessionID)
	id, err := util.RandomHex(16)
	if err != nil {
		return nil, fmt.Errorf("guardian invocation identifier unavailable")
	}
	client := us.guardian
	if sessionID != "default" {
		client = client.WithCredentials(sessionID)
	}
	return &guardianCall{
		client: client,
		event: logger.GuardianEvent{
			SessionID:    sessionID,
			InvocationID: id,
			ServerID:     serverID,
			ToolName:     toolName,
		},
	}, nil
}

func (g *guardianCall) authorize(ctx context.Context, args any) (any, error) {
	start := time.Now()
	invocation, err := g.client.NewInvocation(g.event.ServerID, g.event.ToolName, args)
	if err != nil {
		g.record("steps/toolCallRequest", acs.Decision{}, start, err, "blocked")
		return nil, err
	}
	g.invocation = invocation
	g.event.GuardianSessionID = invocation.SessionID()
	g.event.RequestID = invocation.ID()
	decision, err := invocation.Authorize(ctx)
	if err == nil && decision.Disposition != "allow" {
		err = fmt.Errorf("guardian did not authorize the operation")
	}
	outcome := "authorized"
	if err != nil {
		outcome = "blocked"
	}
	logGuardian.Printf("Guardian authorization finished: serverID=%s, tool=%s, outcome=%s", g.event.ServerID, g.event.ToolName, outcome)
	g.record("steps/toolCallRequest", decision, start, err, outcome)
	if err != nil {
		return nil, err
	}
	// Execute the frozen operation that was submitted, never a mutable caller map.
	return invocation.Arguments(), nil
}

func (g *guardianCall) inspect(ctx context.Context, result any, credentials ...string) error {
	if g == nil || !g.attempted || g.invocation == nil || !g.client.InspectResults() {
		return nil
	}
	logGuardian.Printf("Inspecting result: serverID=%s, tool=%s", g.event.ServerID, g.event.ToolName)
	start := time.Now()
	decision, err := g.invocation.InspectWithCredentials(ctx, result, credentials...)
	if err == nil && decision.Disposition != "allow" {
		err = fmt.Errorf("guardian did not authorize result release")
	}
	outcome := "release_authorized"
	if err != nil {
		g.withheld = true
		outcome = "withheld"
	}
	g.record("steps/toolCallResult", decision, start, err, outcome)
	return err
}

func (g *guardianCall) record(hook string, decision acs.Decision, start time.Time, err error, outcome string) {
	entry := g.event
	entry.Hook = hook
	entry.Disposition = decision.Disposition
	entry.PolicyIDs = decision.PolicyIDs
	entry.LatencyMS = time.Since(start).Milliseconds()
	entry.Outcome = outcome
	if err != nil {
		entry.Failure = acs.ErrorCode(err)
	}
	logger.LogGuardianEvent(entry)
}

func (g *guardianCall) finish(ctx context.Context, released bool) {
	if g == nil {
		return
	}
	entry := g.event
	entry.Hook = "enforcement"
	switch {
	case !g.attempted:
		entry.Outcome = "blocked_before_execution"
	case !g.executed:
		entry.Outcome = "execution_failed_outcome_unknown"
	case g.withheld || !released:
		entry.Outcome = "executed_result_withheld"
	default:
		entry.Outcome = "executed_result_released"
	}
	logger.LogGuardianEvent(entry)
	logGuardian.Printf("Guardian call finished: serverID=%s, tool=%s, outcome=%s", g.event.ServerID, g.event.ToolName, entry.Outcome)
	if g.invocation != nil {
		// Audit finalization has no authorization semantics and cannot undo a tool.
		// Bound cleanup separately so a cancelled invocation can still be finalized.
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		start := time.Now()
		err := g.invocation.Close(closeCtx)
		outcome := "audit_finalized"
		if err != nil {
			outcome = "audit_finalization_failed"
		}
		g.record("steps/sessionEnd", acs.Decision{}, start, err, outcome)
	}
}
