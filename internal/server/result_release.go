package server

import (
	"context"
	"errors"

	"github.com/github/gh-aw-mcpg/internal/mcp"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type resultReleaseKey struct{}

// resultRelease is request-local and is used synchronously by the handler and middleware.
type resultRelease struct {
	guardian    *guardianCall
	credentials *mcp.CredentialCollector
	labels      func()
	finishSpan  func(bool)
	checked     bool
}

func (r *resultRelease) check(ctx context.Context, result *sdk.CallToolResult, data any, callErr error) (*sdk.CallToolResult, any, error) {
	if r.checked {
		return result, data, callErr
	}
	r.checked = true
	if r.guardian != nil && r.guardian.attempted {
		inspection := map[string]any{
			"isError":         callErr != nil || (result != nil && result.IsError),
			"result":          result,
			"middleware_data": data,
		}
		if callErr != nil {
			inspection["error"] = callErr.Error()
		}
		var credentials []string
		if r.credentials != nil {
			credentials = r.credentials.Credentials()
		}
		if err := r.guardian.inspect(ctx, inspection, credentials...); err != nil {
			message := "Guardian withheld the response after backend execution; verify the operation state before retrying"
			if !r.guardian.executed {
				message = "Guardian withheld the response after backend execution was attempted; the operation outcome is unknown, so verify its state before retrying"
			}
			return mcp.NewErrorCallToolResult(errors.New(message))
		}
	}
	if r.labels != nil {
		r.labels()
	}
	return result, data, callErr
}

func (r *resultRelease) finish(ctx context.Context, result *sdk.CallToolResult, err error) {
	if r.guardian != nil {
		r.guardian.finish(ctx, result != nil && err == nil)
	}
	if r.finishSpan != nil {
		r.finishSpan(r.guardian != nil && r.guardian.withheld)
	}
}
