package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/buildkite/buildkite-mcp-server/pkg/buildkite"
	api "github.com/buildkite/go-buildkite/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func releasesSession(t *testing.T, handler http.HandlerFunc) *mcp.ClientSession {
	t.Helper()
	upstream := httptest.NewServer(handler)
	t.Cleanup(upstream.Close)
	client, err := api.NewClient(api.WithBaseURL(upstream.URL + "/"))
	require.NoError(t, err)
	server := NewMCPServer("test", buildkite.ToolDependencies{ReleasesClient: client}, WithToolsets("releases"), WithReadOnly(true))
	s, c := mcp.NewInMemoryTransports()
	ss, err := server.Connect(t.Context(), s, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "test"}, nil).Connect(t.Context(), c, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func TestReleasesReadToolsThroughMCP(t *testing.T) {
	const (
		id          = "019a1dd8-a49b-70c5-99b8-b8f9f0ed6824"
		versionID   = "019a1dda-a210-7b03-b4a6-5fcd44828b31"
		at          = `"2026-11-08T00:00:00Z"`
		identity    = `"id":"` + id + `","graphql_id":"opaque","url":"https://api.buildkite.com/current","id_url":"https://api.buildkite.com/by-id/` + id + `","created_at":` + at
		resource    = `{` + identity + `,"name":"api.prod","deployable":{"id":"019a1ddb-a210-7b03-b4a6-5fcd44828b31","graphql_id":"opaque","name":"api"},"labels":{"region":"au"},"archived_at":null}`
		status      = `{"resource":"api.prod","resource_id":"` + id + `","active_version_id":"` + versionID + `","sequence":1,"first_seen_at":` + at + `,"last_seen_at":` + at + `}`
		unseen      = `{"resource":"api.prod","resource_id":"` + id + `","active_version_id":null,"sequence":null,"first_seen_at":null,"last_seen_at":null}`
		observation = `{"id":"019a1ddd-a210-7b03-b4a6-5fcd44828b31","graphql_id":"opaque","resource":"api.prod","resource_id":"` + id + `","sequence":1,"event_id":"019a1ddc-a210-7b03-b4a6-5fcd44828b31","type":"ResourceVersionObserved","version_id":"` + versionID + `","occurred_at":` + at + `,"recorded_at":` + at + `}`
		grid        = `{"resource_count":0,"columns":[],"total_columns":0,"rows":[],"total_rows":0,"unmatched":{"resource_count":0,"breakdown":[]},"blank_labels":[]}`
		deployable  = `{` + identity + `,"name":"api","type":"generic","archived_at":null}`
		publication = `"id":"` + versionID + `","graphql_id":"opaque","url":"https://api.buildkite.com/version","id_url":"https://api.buildkite.com/version","created_at":` + at + `,"tag":null,"source_url":null,"source_build":null,"pull_requests":[],"created_by":null,"yanked":false,"yanked_at":null,"yank_reason":null`
		generic     = `{` + publication + `,"type":"generic","identifier":null}`
		image       = `{` + publication + `,"type":"oci_image","digest":"sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`
		label       = `{` + identity + `,"key":"region","value_type":"enum","allowed_values":["au","us"],"description":null,"updated_at":` + at + `}`
		dashboard   = `{"id":"` + id + `","name":"Production","layout":{"rows":[],"widgets":{}},"filters":[],"url":"https://api.buildkite.com/current","web_url":"https://buildkite.com/current","created_at":` + at + `,"updated_at":` + at + `}`
	)
	page := func(item string) string {
		return `{"items":[` + item + `],"links":{"self":"https://api.buildkite.com/current","next":"https://api.buildkite.com/current?after=next-cursor"}}`
	}
	type args = map[string]any
	for _, tt := range []struct {
		tool  string
		input args
		path  string
		query url.Values
		body  string
	}{
		{"list_release_resources", args{"label": args{"region": "au +", "empty": ""}, "after": "a+b", "per_page": 2}, "releases/resources", url.Values{"label[region]": {"au +"}, "label[empty]": {""}, "after": {"a+b"}, "per_page": {"2"}}, page(resource)},
		{"get_release_resource", args{"resource_slug": "api.prod"}, "releases/resources/api.prod", nil, resource},
		{"get_release_resource", args{"resource_id": id}, "releases/resources/by-id/" + id, nil, resource},
		{"get_release_resource_status", args{"resource_slug": "api.prod"}, "releases/resources/api.prod/status", nil, status},
		{"get_release_resource_status", args{"resource_id": id}, "releases/resources/by-id/" + id + "/status", nil, unseen},
		{"list_release_observations", args{}, "releases/observations", nil, page(observation)},
		{"list_release_observations", args{"resource": "api.prod"}, "releases/observations", url.Values{"resource": {"api.prod"}}, page(observation)},
		{"list_release_observations", args{"resource_id": id, "type": "ResourceVersionObserved", "before": "prev"}, "releases/observations", url.Values{"resource_id": {id}, "type": {"ResourceVersionObserved"}, "before": {"prev"}}, page(observation)},
		{"get_release_grid", args{"rows": []string{"service", "shard,channel"}, "columns": "env:prod,dev", "filter": []string{"team:is:a%2Cb"}, "open": []string{"api/01"}, "unmatched": []string{""}}, "releases/grid", url.Values{"rows[]": {"service", "shard,channel"}, "columns": {"env:prod,dev"}, "filter[]": {"team:is:a%2Cb"}, "open[]": {"api/01"}, "unmatched[]": {""}}, grid},
		{"list_release_deployables", args{}, "deployables", nil, page(deployable)},
		{"get_release_deployable", args{"deployable_slug": "api"}, "deployables/api", nil, deployable},
		{"get_release_deployable", args{"deployable_id": id}, "deployables/by-id/" + id, nil, deployable},
		{"list_release_deployable_versions", args{"deployable_slug": "api", "before": "prior"}, "deployables/api/versions", url.Values{"before": {"prior"}}, page(generic)},
		{"list_release_deployable_versions", args{"deployable_id": id}, "deployables/by-id/" + id + "/versions", nil, page(generic)},
		{"get_release_deployable_version", args{"version_id": versionID}, "deployable-versions/by-id/" + versionID, nil, image},
		{"list_release_labels", args{}, "labels", nil, page(label)},
		{"get_release_label", args{"label_slug": "region"}, "labels/region", nil, label},
		{"get_release_label", args{"label_id": id}, "labels/by-id/" + id, nil, label},
		{"list_release_dashboards", args{"after": "next"}, "dashboards", url.Values{"after": {"next"}}, page(dashboard)},
		{"get_release_dashboard", args{"dashboard_id": id}, "dashboards/by-id/" + id, nil, dashboard},
	} {
		t.Run(tt.tool, func(t *testing.T) {
			session := releasesSession(t, func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodGet, r.Method)
				assert.Equal(t, "/v2/organizations/acme/"+tt.path, r.URL.Path)
				assert.Equal(t, tt.query.Encode(), r.URL.Query().Encode())
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprint(w, tt.body)
			})
			tt.input["org_slug"] = "acme"
			result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: tt.tool, Arguments: tt.input})
			require.NoError(t, err)
			require.False(t, result.IsError, "%v", result.Content)
			require.Len(t, result.Content, 1)
			require.JSONEq(t, tt.body, result.Content[0].(*mcp.TextContent).Text)
		})
	}
}

func TestReleasesMCPRejectsInvalidSelectorsAndCursors(t *testing.T) {
	session := releasesSession(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected API request: %s", r.URL)
		w.WriteHeader(500)
	})
	type args = map[string]any
	for _, tt := range []struct {
		tool  string
		input args
	}{
		{"get_release_resource", args{}},
		{"get_release_deployable", args{"deployable_slug": "api", "deployable_id": "other"}},
		{"get_release_label", args{"label_slug": "region", "label_id": "other"}},
		{"list_release_observations", args{"resource": "prod", "resource_id": "other"}},
		{"list_release_resources", args{"after": "a", "before": "b"}},
		{"list_release_dashboards", args{"per_page": 101}},
	} {
		t.Run(tt.tool, func(t *testing.T) {
			tt.input["org_slug"] = "acme"
			result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: tt.tool, Arguments: tt.input})
			require.NoError(t, err)
			require.True(t, result.IsError)
		})
	}
}

func TestReleasesMCPPreservesAPIErrors(t *testing.T) {
	for _, status := range []int{401, 403, 404, 422} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			const body = `{"message":"Releases access denied","errors":[{"field":"resource","code":"not_found"}]}`
			session := releasesSession(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_, _ = fmt.Fprint(w, body)
			})
			result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_release_resources", Arguments: map[string]any{"org_slug": "acme"}})
			if status == 401 {
				require.ErrorContains(t, err, "unauthorized")
				return
			}
			require.NoError(t, err)
			require.True(t, result.IsError)
			require.JSONEq(t, body, result.Content[0].(*mcp.TextContent).Text)
		})
	}
}
