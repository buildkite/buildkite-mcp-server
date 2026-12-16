package buildkite

import (
	"context"
	_ "embed"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const FailureSummaryAppURI = "ui://buildkite/failure-summary/v1.html"

//go:embed resources/failure-summary.html
var FailureSummaryHTML string

const QueueInsightsAppURI = "ui://buildkite/queue-insights.html"

//go:embed resources/queue-insights.html
var QueueInsightsHTML string

func HandleDebugLogsGuideResource(ctx context.Context, request *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
	skill := loadSkillCatalog().resolve("debug-logs-guide")
	if skill == nil {
		return nil, fmt.Errorf("debug-logs-guide skill not found")
	}

	return &mcp.ReadResourceResult{
		Contents: []*mcp.ResourceContents{
			{
				URI:      request.Params.URI,
				MIMEType: "text/markdown",
				Text:     formatSkillDocument(skill),
			},
		},
	}, nil
}
