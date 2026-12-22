package buildkite

import (
	"context"

	"github.com/buildkite/buildkite-mcp-server/pkg/trace"
	"github.com/buildkite/buildkite-mcp-server/pkg/utils"
	"github.com/buildkite/go-buildkite/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/attribute"
)

type OrganizationsClient interface {
	List(ctx context.Context, options *buildkite.OrganizationListOptions) ([]buildkite.Organization, *buildkite.Response, error)
	GetHostedAgentLimits(ctx context.Context, slug string) (buildkite.HostedAgentLimits, *buildkite.Response, error)
}

type GetHostedAgentLimitsArgs struct {
	ToolInput
	OrgSlug string `json:"org_slug"`
}

func GetHostedAgentLimits() (mcp.Tool, mcp.ToolHandlerFor[GetHostedAgentLimitsArgs, any], []string) {
	return mcp.Tool{
		Name: "get_hosted_agent_limits",
		Description: "Get an organization's effective hosted agent plan limits, including overrides, platform limits and allowed instance shapes. " +
			"A null limit is unknown, not zero or unlimited. These limits do not show current usage or explain why a job waited. " +
			"For daily usage, call list_organization_usage with hosted_jobs or hosted_concurrent_agents.",
		Annotations: &mcp.ToolAnnotations{
			Title:        "Get Hosted Agent Limits",
			ReadOnlyHint: true,
		},
	}, func(ctx context.Context, request *mcp.CallToolRequest, args GetHostedAgentLimitsArgs) (*mcp.CallToolResult, any, error) {
		ctx, span := trace.Start(ctx, "buildkite.GetHostedAgentLimits")
		defer span.End()
		span.SetAttributes(attribute.String("org_slug", args.OrgSlug))

		deps := DepsFromContext(ctx)
		limits, _, err := deps.OrganizationsClient.GetHostedAgentLimits(ctx, args.OrgSlug)
		if err != nil {
			return handleBuildkiteError(err)
		}
		return mcpTextResult(span, &limits)
	}, []string{"read_usages"}
}

type UserTokenOrganizationArgs struct {
	ToolInput
}

func UserTokenOrganization() (mcp.Tool, mcp.ToolHandlerFor[UserTokenOrganizationArgs, any], []string) {
	return mcp.Tool{
		Name:        "user_token_organization",
		Description: "Get the organization associated with the user token used for this request",
		Annotations: &mcp.ToolAnnotations{
			Title:        "Get Organization for User Token",
			ReadOnlyHint: true,
		},
	}, func(ctx context.Context, request *mcp.CallToolRequest, args UserTokenOrganizationArgs) (*mcp.CallToolResult, any, error) {
		ctx, span := trace.Start(ctx, "buildkite.UserTokenOrganization")
		defer span.End()

		deps := DepsFromContext(ctx)
		orgs, _, err := deps.OrganizationsClient.List(ctx, &buildkite.OrganizationListOptions{})
		if err != nil {
			return handleBuildkiteError(err)
		}

		if len(orgs) == 0 {
			return utils.NewToolResultError("no organization found for the current user token"), nil, nil
		}

		return mcpTextResult(span, &orgs[0])
	}, []string{"read_organizations"}
}

func HandleUserTokenOrganizationPrompt(
	ctx context.Context,
	request *mcp.GetPromptRequest,
) (*mcp.GetPromptResult, error) {
	return &mcp.GetPromptResult{
		Description: "When asked for detail of a users pipelines start by looking up the user's token organization",
		Messages: []*mcp.PromptMessage{
			{
				Role: mcp.Role("user"),
				Content: &mcp.TextContent{
					Text: "When asked for detail of a users pipelines start by looking up the user's token organization",
				},
			},
		},
	}, nil
}
