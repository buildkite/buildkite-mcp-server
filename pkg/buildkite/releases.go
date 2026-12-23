package buildkite

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	"github.com/buildkite/buildkite-mcp-server/pkg/trace"
	"github.com/buildkite/go-buildkite/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type ReleaseArgs struct {
	ToolInput
	OrgSlug string `json:"org_slug"`
}

type ReleasesListArgs struct {
	ReleaseArgs
	After   string `json:"after,omitempty" jsonschema:"Cursor from links.next; omit before"`
	Before  string `json:"before,omitempty" jsonschema:"Cursor from links.prev; omit after"`
	PerPage int    `json:"per_page,omitempty" jsonschema:"1–100, default 30"`
}

func (a ReleasesListArgs) options() buildkite.ReleasesListOptions {
	return buildkite.ReleasesListOptions{After: a.After, Before: a.Before, PerPage: a.PerPage}
}

func (a ReleasesListArgs) validatePage() error {
	if a.After != "" && a.Before != "" {
		return errors.New("after and before are mutually exclusive")
	}
	if a.PerPage < 0 || a.PerPage > 100 {
		return errors.New("per_page must be between 1 and 100")
	}
	return nil
}

func releaseRead[A, T any](name, title, description string, read func(context.Context, *buildkite.Client, A) (T, *buildkite.Response, error)) (mcp.Tool, mcp.ToolHandlerFor[A, any], []string) {
	return mcp.Tool{Name: name, Description: description, Annotations: &mcp.ToolAnnotations{Title: title, ReadOnlyHint: true}}, func(ctx context.Context, _ *mcp.CallToolRequest, args A) (*mcp.CallToolResult, any, error) {
		ctx, span := trace.Start(ctx, "buildkite."+name)
		defer span.End()
		if page, ok := any(args).(interface{ validatePage() error }); ok {
			if err := page.validatePage(); err != nil {
				return handleBuildkiteError(err)
			}
		}
		result, _, err := read(ctx, DepsFromContext(ctx).ReleasesClient, args)
		if err != nil {
			return handleBuildkiteError(err)
		}
		return mcpTextResult(span, &result)
	}, []string{"read_releases"}
}

type ListReleaseResourcesArgs struct {
	ReleasesListArgs
	Label buildkite.ReleaseLabelFilters `json:"label,omitempty" jsonschema:"Match all supplied label key and value pairs"`
}

func ListReleaseResources() (mcp.Tool, mcp.ToolHandlerFor[ListReleaseResourcesArgs, any], []string) {
	return releaseRead("list_release_resources", "List Release Resources", "List resources, including archived registrations, with their labels and deployables", func(ctx context.Context, c *buildkite.Client, a ListReleaseResourcesArgs) (buildkite.ReleasesPage[buildkite.ReleaseResource], *buildkite.Response, error) {
		return c.Releases.ListResources(ctx, a.OrgSlug, &buildkite.ReleasesResourceListOptions{ReleasesListOptions: a.options(), Label: a.Label})
	})
}

type GetReleaseResourceArgs struct {
	ReleaseArgs
	ResourceSlug string `json:"resource_slug,omitempty" jsonschema:"Exact resource name; supply this or resource_id, never both"`
	ResourceID   string `json:"resource_id,omitempty" jsonschema:"Resource UUID"`
}

func GetReleaseResource() (mcp.Tool, mcp.ToolHandlerFor[GetReleaseResourceArgs, any], []string) {
	return releaseRead("get_release_resource", "Get Release Resource", "Read a resource's deployable, labels and archive state", func(ctx context.Context, c *buildkite.Client, a GetReleaseResourceArgs) (buildkite.ReleaseResource, *buildkite.Response, error) {
		return c.Releases.GetResource(ctx, a.OrgSlug, buildkite.ReleaseResourceRef{Name: a.ResourceSlug, ID: a.ResourceID})
	})
}

func GetReleaseResourceStatus() (mcp.Tool, mcp.ToolHandlerFor[GetReleaseResourceArgs, any], []string) {
	return releaseRead("get_release_resource_status", "Get Release Resource Status", "Read the last observed version and observation times. A null active_version_id means the resource has never been observed. Silence does not establish reachability.", func(ctx context.Context, c *buildkite.Client, a GetReleaseResourceArgs) (buildkite.ReleaseResourceStatus, *buildkite.Response, error) {
		return c.Releases.GetResourceStatus(ctx, a.OrgSlug, buildkite.ReleaseResourceRef{Name: a.ResourceSlug, ID: a.ResourceID})
	})
}

type ListReleaseObservationsArgs struct {
	ReleasesListArgs
	Resource   string `json:"resource,omitempty" jsonschema:"Exact resource name; omit resource_id"`
	ResourceID string `json:"resource_id,omitempty" jsonschema:"Resource UUID; omit resource"`
	Type       string `json:"type,omitempty" jsonschema:"Supported event: ResourceVersionObserved"`
}

func ListReleaseObservations() (mcp.Tool, mcp.ToolHandlerFor[ListReleaseObservationsArgs, any], []string) {
	return releaseRead("list_release_observations", "List Release Observations", "Browse version observations newest first across the organization or by descending sequence for one resource", func(ctx context.Context, c *buildkite.Client, a ListReleaseObservationsArgs) (buildkite.ReleasesPage[buildkite.ReleaseResourceObservation], *buildkite.Response, error) {
		return c.Releases.ListResourceObservations(ctx, a.OrgSlug, &buildkite.ReleasesResourceObservationListOptions{ReleasesListOptions: a.options(), Resource: a.Resource, ResourceID: a.ResourceID, Type: a.Type})
	})
}

type GetReleaseGridArgs struct {
	ReleaseArgs
	Rows      []string `json:"rows" jsonschema:"1–3 levels, outermost first. Each is comma-separated label keys with optional preferred values after a colon, e.g. environment:staging,production"`
	Columns   string   `json:"columns" jsonschema:"One level in the same syntax as rows"`
	Filter    []string `json:"filter,omitempty" jsonschema:"Up to 20 conditions, all required: key:is:a,b, key:is_not:a,b, key:exists or key:not_exists"`
	Open      []string `json:"open,omitempty" jsonschema:"Up to 50 slash-separated row paths to expand"`
	Unmatched []string `json:"unmatched,omitempty" jsonschema:"Up to 50 row paths to expand for missing labels. Use an empty string for the outermost level."`
}

func GetReleaseGrid() (mcp.Tool, mcp.ToolHandlerFor[GetReleaseGridArgs, any], []string) {
	return releaseRead("get_release_grid", "Get Release Grid", "Group active resources by labels to compare observed versions. Percent-encode individual label keys and values before joining them with separators. Requires grid access.", func(ctx context.Context, c *buildkite.Client, a GetReleaseGridArgs) (json.RawMessage, *buildkite.Response, error) {
		// The SDK does not yet expose the grid endpoint.
		q := url.Values{"rows[]": a.Rows, "columns": {a.Columns}, "filter[]": a.Filter, "open[]": a.Open, "unmatched[]": a.Unmatched}
		req, err := c.NewRequest(ctx, http.MethodGet, "v2/organizations/"+url.PathEscape(a.OrgSlug)+"/releases/grid?"+q.Encode(), nil)
		if err != nil {
			return nil, nil, err
		}
		var grid json.RawMessage
		resp, err := c.Do(req, &grid)
		return grid, resp, err
	})
}

func ListReleaseDeployables() (mcp.Tool, mcp.ToolHandlerFor[ReleasesListArgs, any], []string) {
	return releaseRead("list_release_deployables", "List Release Deployables", "List generic and OCI image deployables, including archived registrations", func(ctx context.Context, c *buildkite.Client, a ReleasesListArgs) (buildkite.ReleasesPage[buildkite.ReleaseDeployable], *buildkite.Response, error) {
		opt := a.options()
		return c.Releases.ListDeployables(ctx, a.OrgSlug, &opt)
	})
}

type GetReleaseDeployableArgs struct {
	ReleaseArgs
	ReleaseDeployableSelector
}

type ReleaseDeployableSelector struct {
	DeployableSlug string `json:"deployable_slug,omitempty" jsonschema:"Exact deployable name; supply this or deployable_id, never both"`
	DeployableID   string `json:"deployable_id,omitempty" jsonschema:"Deployable UUID"`
}

func GetReleaseDeployable() (mcp.Tool, mcp.ToolHandlerFor[GetReleaseDeployableArgs, any], []string) {
	return releaseRead("get_release_deployable", "Get Release Deployable", "Read a deployable's type and archive state", func(ctx context.Context, c *buildkite.Client, a GetReleaseDeployableArgs) (buildkite.ReleaseDeployable, *buildkite.Response, error) {
		return c.Releases.GetDeployable(ctx, a.OrgSlug, buildkite.ReleaseDeployableRef{Name: a.DeployableSlug, ID: a.DeployableID})
	})
}

type ListReleaseDeployableVersionsArgs struct {
	ReleasesListArgs
	ReleaseDeployableSelector
}

func ListReleaseDeployableVersions() (mcp.Tool, mcp.ToolHandlerFor[ListReleaseDeployableVersionsArgs, any], []string) {
	return releaseRead("list_release_deployable_versions", "List Release Deployable Versions", "List a deployable's published versions, including provenance and yank state", func(ctx context.Context, c *buildkite.Client, a ListReleaseDeployableVersionsArgs) (buildkite.ReleasesPage[buildkite.ReleaseDeployableVersion], *buildkite.Response, error) {
		opt := a.options()
		return c.Releases.ListVersions(ctx, a.OrgSlug, buildkite.ReleaseDeployableRef{Name: a.DeployableSlug, ID: a.DeployableID}, &opt)
	})
}

type GetReleaseDeployableVersionArgs struct {
	ReleaseArgs
	VersionID string `json:"version_id" jsonschema:"Version UUID from active_version_id, version_id or a listed version"`
}

func GetReleaseDeployableVersion() (mcp.Tool, mcp.ToolHandlerFor[GetReleaseDeployableVersionArgs, any], []string) {
	return releaseRead("get_release_deployable_version", "Get Release Deployable Version", "Read one publication by UUID, including its generic identifier or OCI image digest", func(ctx context.Context, c *buildkite.Client, a GetReleaseDeployableVersionArgs) (buildkite.ReleaseDeployableVersion, *buildkite.Response, error) {
		return c.Releases.GetVersion(ctx, a.OrgSlug, buildkite.ReleaseVersionRef{ID: a.VersionID})
	})
}

func ListReleaseLabels() (mcp.Tool, mcp.ToolHandlerFor[ReleasesListArgs, any], []string) {
	return releaseRead("list_release_labels", "List Release Labels", "List organization label definitions and allowed values for resource filters", func(ctx context.Context, c *buildkite.Client, a ReleasesListArgs) (buildkite.ReleasesPage[buildkite.ReleaseLabel], *buildkite.Response, error) {
		opt := a.options()
		return c.Releases.ListLabels(ctx, a.OrgSlug, &opt)
	})
}

type GetReleaseLabelArgs struct {
	ReleaseArgs
	LabelSlug string `json:"label_slug,omitempty" jsonschema:"Exact label key; supply this or label_id, never both"`
	LabelID   string `json:"label_id,omitempty" jsonschema:"Label UUID"`
}

func GetReleaseLabel() (mcp.Tool, mcp.ToolHandlerFor[GetReleaseLabelArgs, any], []string) {
	return releaseRead("get_release_label", "Get Release Label", "Read a label definition and its allowed values", func(ctx context.Context, c *buildkite.Client, a GetReleaseLabelArgs) (buildkite.ReleaseLabel, *buildkite.Response, error) {
		return c.Releases.GetLabel(ctx, a.OrgSlug, buildkite.ReleaseLabelRef{Key: a.LabelSlug, ID: a.LabelID})
	})
}

func ListReleaseDashboards() (mcp.Tool, mcp.ToolHandlerFor[ReleasesListArgs, any], []string) {
	return releaseRead("list_release_dashboards", "List Release Dashboards", "List saved Releases dashboards, newest first", func(ctx context.Context, c *buildkite.Client, a ReleasesListArgs) (buildkite.ReleasesPage[buildkite.ReleaseDashboard], *buildkite.Response, error) {
		return c.Releases.ListDashboards(ctx, a.OrgSlug, &buildkite.ReleasesDashboardListOptions{ReleasesListOptions: a.options()})
	})
}

type GetReleaseDashboardArgs struct {
	ReleaseArgs
	DashboardID string `json:"dashboard_id" jsonschema:"Dashboard UUID"`
}

func GetReleaseDashboard() (mcp.Tool, mcp.ToolHandlerFor[GetReleaseDashboardArgs, any], []string) {
	return releaseRead("get_release_dashboard", "Get Release Dashboard", "Read a saved dashboard's layout and filters", func(ctx context.Context, c *buildkite.Client, a GetReleaseDashboardArgs) (buildkite.ReleaseDashboard, *buildkite.Response, error) {
		return c.Releases.GetDashboard(ctx, a.OrgSlug, buildkite.ReleaseDashboardRef{ID: a.DashboardID})
	})
}
