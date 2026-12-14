package buildkite

import (
	"context"
	"encoding/json"

	"github.com/buildkite/buildkite-mcp-server/pkg/trace"
	"github.com/buildkite/buildkite-mcp-server/pkg/utils"
	"github.com/buildkite/go-buildkite/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type AgentTrustPoliciesClient interface {
	List(context.Context, string, string, *buildkite.AgentTrustPoliciesListOptions) (buildkite.AgentTrustPoliciesList, *buildkite.Response, error)
	Get(context.Context, string, string, string, *buildkite.AgentTrustPolicyGetOptions) (buildkite.AgentTrustPolicy, *buildkite.Response, error)
	Create(context.Context, string, string, buildkite.AgentTrustPolicyCreate) (buildkite.AgentTrustPolicy, *buildkite.Response, error)
	Update(context.Context, string, string, string, buildkite.AgentTrustPolicyUpdate) (buildkite.AgentTrustPolicy, *buildkite.Response, error)
}

type ListAgentTrustPoliciesArgs struct {
	ToolInput
	OrgSlug        string `json:"org_slug"`
	ClusterID      string `json:"cluster_id"`
	After          string `json:"after,omitempty" jsonschema:"Cursor from links.next; mutually exclusive with before"`
	Before         string `json:"before,omitempty" jsonschema:"Cursor from links.prev; mutually exclusive with after"`
	PerPage        int    `json:"per_page,omitempty" jsonschema:"Results per page (1-100, default 30)"`
	IncludeDeleted bool   `json:"include_deleted,omitempty"`
}

func ListAgentTrustPolicies() (mcp.Tool, mcp.ToolHandlerFor[ListAgentTrustPoliciesArgs, any], []string) {
	return mcp.Tool{
		Name:        "list_agent_trust_policies",
		Description: "List a cluster's OIDC agent trust policies with cursor links. Deleted policies are hidden unless include_deleted is true.",
		Annotations: &mcp.ToolAnnotations{Title: "List Agent Trust Policies", ReadOnlyHint: true},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args ListAgentTrustPoliciesArgs) (*mcp.CallToolResult, any, error) {
		ctx, span := trace.Start(ctx, "buildkite.ListAgentTrustPolicies")
		defer span.End()

		if args.After != "" && args.Before != "" {
			return utils.NewToolResultError("'after' and 'before' are mutually exclusive; provide at most one"), nil, nil
		}

		policies, _, err := DepsFromContext(ctx).AgentTrustPoliciesClient.List(ctx, args.OrgSlug, args.ClusterID, &buildkite.AgentTrustPoliciesListOptions{
			After: args.After, Before: args.Before, PerPage: args.PerPage, IncludeDeleted: args.IncludeDeleted,
		})
		if err != nil {
			return handleBuildkiteError(err)
		}

		return mcpTextResult(span, &policies)
	}, []string{"read_clusters"}
}

type GetAgentTrustPolicyArgs struct {
	ToolInput
	OrgSlug        string `json:"org_slug"`
	ClusterID      string `json:"cluster_id"`
	PolicyID       string `json:"policy_id" jsonschema:"Agent trust policy UUID"`
	IncludeDeleted bool   `json:"include_deleted,omitempty" jsonschema:"Include a deleted policy to inspect agent access revocation progress"`
}

func GetAgentTrustPolicy() (mcp.Tool, mcp.ToolHandlerFor[GetAgentTrustPolicyArgs, any], []string) {
	return mcp.Tool{
		Name:        "get_agent_trust_policy",
		Description: "Inspect a cluster's agent trust policy, including OIDC matching rules, queue access, signing key health and last use.",
		Annotations: &mcp.ToolAnnotations{Title: "Get Agent Trust Policy", ReadOnlyHint: true},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args GetAgentTrustPolicyArgs) (*mcp.CallToolResult, any, error) {
		ctx, span := trace.Start(ctx, "buildkite.GetAgentTrustPolicy")
		defer span.End()

		policy, _, err := DepsFromContext(ctx).AgentTrustPoliciesClient.Get(ctx, args.OrgSlug, args.ClusterID, args.PolicyID, &buildkite.AgentTrustPolicyGetOptions{IncludeDeleted: args.IncludeDeleted})
		if err != nil {
			return handleBuildkiteError(err)
		}

		return mcpTextResult(span, &policy)
	}, []string{"read_clusters"}
}

type AgentTrustPolicyFields struct {
	ToolInput
	OrgSlug             string         `json:"org_slug"`
	ClusterID           string         `json:"cluster_id"`
	OIDCClaims          map[string]any `json:"oidc_claims,omitempty" jsonschema:"Exact claim matches; {} clears matches"`
	OIDCClaimConditions *string        `json:"oidc_claim_conditions,omitempty" jsonschema:"Claim expression; null clears it"`
	Permissions         []string       `json:"permissions,omitempty" jsonschema:"Replacement permission list; [] grants no actions"`
	AllowedIPAddresses  *string        `json:"allowed_ip_addresses,omitempty" jsonschema:"Space-separated IP addresses or CIDR ranges; null removes restrictions"`
	AllowAllQueues      bool           `json:"allow_all_queues,omitempty" jsonschema:"True clears queue restrictions; false on creation requires allowed_queue_ids"`
	AllowedQueueIDs     []string       `json:"allowed_queue_ids,omitempty" jsonschema:"Replacement queue UUIDs, not keys; a nonempty list restricts access to those queues"`
	Enabled             bool           `json:"enabled,omitempty" jsonschema:"False stops new registrations without disconnecting existing agents"`
}

type CreateAgentTrustPolicyArgs struct {
	AgentTrustPolicyFields
	Name        string `json:"name"`
	OIDCIssuer  string `json:"oidc_issuer"`
	OIDCSubject string `json:"oidc_subject"`
}

type UpdateAgentTrustPolicyArgs struct {
	AgentTrustPolicyFields
	PolicyID    string `json:"policy_id" jsonschema:"Agent trust policy UUID"`
	Name        string `json:"name,omitempty"`
	OIDCIssuer  string `json:"oidc_issuer,omitempty"`
	OIDCSubject string `json:"oidc_subject,omitempty"`
}

// Use argument presence rather than the decoded zero value: false, [] and {}
// all change policy access when explicitly supplied.
func policyField[T any](value T, raw json.RawMessage) buildkite.Optional[T] {
	if raw == nil {
		return buildkite.Optional[T]{}
	}

	return buildkite.Some(value)
}

func CreateAgentTrustPolicy() (mcp.Tool, mcp.ToolHandlerFor[CreateAgentTrustPolicyArgs, any], []string) {
	return mcp.Tool{
		Name:        "create_agent_trust_policy",
		Description: "Create an OIDC agent trust policy. Scope oidc_subject to a specific repository, environment or branch. Defaults: enabled, all queues, any IP, no permissions. Buildkite fetches signing keys synchronously; a fetch failure returns 422 and saves nothing.",
		InputSchema: inputSchemaWithNullableFields[CreateAgentTrustPolicyArgs]("oidc_claim_conditions", "allowed_ip_addresses"),
		Annotations: &mcp.ToolAnnotations{Title: "Create Agent Trust Policy", DestructiveHint: new(false)},
	}, func(ctx context.Context, request *mcp.CallToolRequest, args CreateAgentTrustPolicyArgs) (*mcp.CallToolResult, any, error) {
		ctx, span := trace.Start(ctx, "buildkite.CreateAgentTrustPolicy")
		defer span.End()

		fields, err := toolRawFields(request)
		if err != nil {
			return utils.NewToolResultError(err.Error()), nil, nil
		}

		policy, _, err := DepsFromContext(ctx).AgentTrustPoliciesClient.Create(ctx, args.OrgSlug, args.ClusterID, buildkite.AgentTrustPolicyCreate{
			Name: args.Name, OIDCIssuer: args.OIDCIssuer, OIDCSubject: args.OIDCSubject,
			OIDCClaims:          policyField(args.OIDCClaims, fields["oidc_claims"]),
			OIDCClaimConditions: nullableString(args.OIDCClaimConditions, fields["oidc_claim_conditions"]),
			Permissions:         policyField(args.Permissions, fields["permissions"]),
			AllowedIPAddresses:  nullableString(args.AllowedIPAddresses, fields["allowed_ip_addresses"]),
			AllowAllQueues:      policyField(args.AllowAllQueues, fields["allow_all_queues"]),
			AllowedQueueIDs:     policyField(args.AllowedQueueIDs, fields["allowed_queue_ids"]),
			Enabled:             policyField(args.Enabled, fields["enabled"]),
		})
		if err != nil {
			return handleBuildkiteError(err)
		}

		return mcpTextResult(span, &policy)
	}, []string{"write_clusters"}
}

func UpdateAgentTrustPolicy() (mcp.Tool, mcp.ToolHandlerFor[UpdateAgentTrustPolicyArgs, any], []string) {
	return mcp.Tool{
		Name:        "update_agent_trust_policy",
		Description: "Update an agent trust policy. Omitted fields stay unchanged. Scope oidc_subject to a specific repository, environment or branch. Changing issuer or re-enabling without usable keys fetches signing keys synchronously; a fetch failure returns 422 and saves nothing.",
		InputSchema: inputSchemaWithNullableFields[UpdateAgentTrustPolicyArgs]("oidc_claim_conditions", "allowed_ip_addresses"),
		Annotations: &mcp.ToolAnnotations{Title: "Update Agent Trust Policy", DestructiveHint: new(true)},
	}, func(ctx context.Context, request *mcp.CallToolRequest, args UpdateAgentTrustPolicyArgs) (*mcp.CallToolResult, any, error) {
		ctx, span := trace.Start(ctx, "buildkite.UpdateAgentTrustPolicy")
		defer span.End()

		fields, err := toolRawFields(request)
		if err != nil {
			return utils.NewToolResultError(err.Error()), nil, nil
		}

		policy, _, err := DepsFromContext(ctx).AgentTrustPoliciesClient.Update(ctx, args.OrgSlug, args.ClusterID, args.PolicyID, buildkite.AgentTrustPolicyUpdate{
			Name:                policyField(args.Name, fields["name"]),
			OIDCIssuer:          policyField(args.OIDCIssuer, fields["oidc_issuer"]),
			OIDCSubject:         policyField(args.OIDCSubject, fields["oidc_subject"]),
			OIDCClaims:          policyField(args.OIDCClaims, fields["oidc_claims"]),
			OIDCClaimConditions: nullableString(args.OIDCClaimConditions, fields["oidc_claim_conditions"]),
			Permissions:         policyField(args.Permissions, fields["permissions"]),
			AllowedIPAddresses:  nullableString(args.AllowedIPAddresses, fields["allowed_ip_addresses"]),
			AllowAllQueues:      policyField(args.AllowAllQueues, fields["allow_all_queues"]),
			AllowedQueueIDs:     policyField(args.AllowedQueueIDs, fields["allowed_queue_ids"]),
			Enabled:             policyField(args.Enabled, fields["enabled"]),
		})
		if err != nil {
			return handleBuildkiteError(err)
		}

		return mcpTextResult(span, &policy)
	}, []string{"write_clusters"}
}
