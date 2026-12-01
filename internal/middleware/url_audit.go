package middleware

import (
	"github.com/github/gh-aw-mcpg/internal/logger"
	"github.com/github/gh-aw-mcpg/internal/urlutil"
	"github.com/github/gh-aw-mcpg/internal/util"
)

var logURLAudit = logger.ForFile()

func auditObservedURLDomains(toolName string, data any) {
	serverID := util.ParseServerIDFromToolName(toolName)
	domains := urlutil.AuditValue(serverID, data)
	if len(domains) == 0 {
		return
	}
	logURLAudit.Printf("Recording observed URL domains: server=%s, tool=%s, count=%d", serverID, toolName, len(domains))
}
