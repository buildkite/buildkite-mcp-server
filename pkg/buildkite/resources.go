package buildkite

import (
	"context"
	"embed"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const FailureSummaryAppURI = "ui://buildkite/failure-summary/v1.html"

//go:embed resources/failure-summary.html
var FailureSummaryHTML string

const QueueInsightsAppURI = "ui://buildkite/queue-insights.html"

//go:embed resources/queue-insights.html
var QueueInsightsHTML string

//go:embed resources/*.md
var resourcesFS embed.FS

func HandleDebugLogsGuideResource(ctx context.Context, request *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
	content, err := resourcesFS.ReadFile("resources/debug-logs-guide.md")
	if err != nil {
		return nil, err
	}

	return &mcp.ReadResourceResult{
		Contents: []*mcp.ResourceContents{
			{
				URI:      request.Params.URI,
				MIMEType: "text/markdown",
				Text:     string(content),
			},
		},
	}, nil
}
