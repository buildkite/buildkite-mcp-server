package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/buildkite/buildkite-mcp-server/pkg/buildkite"
	buildkiteapi "github.com/buildkite/go-buildkite/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAgentTrustPolicyRequests(t *testing.T) {
	const base = "/v2/organizations/acme/clusters/cluster-1/agent-trust-policies"
	const policy = `{"id":"p1","enabled":false,"signing_keys":{"usable":false,"last_error":"key fetch failed"}}`
	for _, tc := range []struct {
		tool, method, suffix, args, response, want string
	}{
		{"list_agent_trust_policies", "GET", "?after=a%2Bb&include_deleted=true&per_page=7", `{"after":"a+b","include_deleted":true,"per_page":7}`, `{"items":[],"links":{"next":"?after=xyz"}}`, "?after=xyz"},
		{"list_agent_trust_policies", "GET", "?before=start", `{"before":"start"}`, `{"items":[]}`, `"items": []`},
		{"get_agent_trust_policy", "GET", "/p1?include_deleted=true", `{"include_deleted":true}`, policy, "key fetch failed"},
		{"create_agent_trust_policy", "POST", "", `{"name":"Deploy","oidc_issuer":"https://issuer.example","oidc_subject":"repo:acme/web:environment:prod"}`, policy, `"id": "p1"`},
		{"create_agent_trust_policy", "POST", "", `{"name":"CI","oidc_issuer":"https://issuer.example","oidc_subject":"repo:acme/web:*","oidc_claim_conditions":"claims.repository_owner_id == \"123\"","allow_all_queues":false,"allowed_queue_ids":["queue-1"],"enabled":false}`, policy, `"enabled": false`},
		{"update_agent_trust_policy", "PATCH", "/p1", `{"enabled":false}`, policy, `"enabled": false`},
		{"update_agent_trust_policy", "PATCH", "/p1", `{"allowed_ip_addresses":null,"oidc_claim_conditions":null,"permissions":[],"allowed_queue_ids":[],"allow_all_queues":false}`, policy, `"id": "p1"`},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, tc.method, r.Method)
				assert.Equal(t, base+tc.suffix, r.RequestURI)
				if tc.method != "GET" {
					body, err := io.ReadAll(r.Body)
					assert.NoError(t, err)
					assert.JSONEq(t, tc.args, string(body))
				}

				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tc.response)
			}))
			defer api.Close()
			client, err := buildkiteapi.NewOpts(buildkiteapi.WithBaseURL(api.URL + "/"))
			require.NoError(t, err)
			session := connectTestSession(t, NewMCPServer("test", buildkite.ToolDependencies{AgentTrustPoliciesClient: client.AgentTrustPolicies}))
			args := map[string]any{"org_slug": "acme", "cluster_id": "cluster-1"}
			if tc.tool == "get_agent_trust_policy" || tc.tool == "update_agent_trust_policy" {
				args["policy_id"] = "p1"
			}

			require.NoError(t, json.Unmarshal([]byte(tc.args), &args))
			result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: tc.tool, Arguments: args})
			require.NoError(t, err)
			text := result.Content[0].(*mcp.TextContent).Text
			require.False(t, result.IsError, text)
			require.Contains(t, text, tc.want)
		})
	}
}

func TestAgentTrustPolicyErrors(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "GET", r.Method)
		assert.Empty(t, r.URL.RawQuery)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}))
	defer api.Close()
	client, err := buildkiteapi.NewOpts(buildkiteapi.WithBaseURL(api.URL + "/"))
	require.NoError(t, err)
	session := connectTestSession(t, NewMCPServer("test", buildkite.ToolDependencies{AgentTrustPoliciesClient: client.AgentTrustPolicies}, WithToolsets("clusters")))
	for _, tc := range []struct{ tool, args, want string }{
		{"list_agent_trust_policies", `{}`, "Not Found"},
		{"list_agent_trust_policies", `{"after":"a","before":"b"}`, "mutually exclusive"},
		{"create_agent_trust_policy", `{"name":"CI","oidc_issuer":"https://issuer.example"}`, "oidc_subject"},
		{"create_agent_trust_policy", `{"name":"CI","oidc_issuer":"https://issuer.example","oidc_subject":"build","oidc_claims":{"repo":"web"}}`, "oidc_claims"},
		{"update_agent_trust_policy", `{"policy_id":"p1","enabled":true,"oidc_claims":{"repo":"web"}}`, "oidc_claims"},
		{"update_agent_trust_policy", `{"policy_id":"p1","permissions":null}`, "permissions"},
	} {
		args := map[string]any{"org_slug": "acme", "cluster_id": "cluster-1"}
		require.NoError(t, json.Unmarshal([]byte(tc.args), &args))
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: tc.tool, Arguments: args})
		require.NoError(t, err)
		require.True(t, result.IsError)
		require.Contains(t, result.Content[0].(*mcp.TextContent).Text, tc.want)
	}
}
