package buildkite

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/buildkite/buildkite-mcp-server/pkg/trace"
	"github.com/buildkite/buildkite-mcp-server/pkg/utils"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type ListHostedAgentIncidentsArgs struct {
	ToolInput
	From string `json:"from" jsonschema:"RFC 3339 wait start (details.lifecycle.runnable_at, not scheduled_at)"`
	To   string `json:"to" jsonschema:"RFC 3339 started_at, ended_at or observed_at for a job still waiting, at most 24 hours after from"`
}

type publicIncident struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	URL        string    `json:"url"`
	Status     string    `json:"status"`
	Started    time.Time `json:"started_at,omitzero"`
	Created    time.Time `json:"created_at"`
	Resolved   time.Time `json:"resolved_at,omitzero"`
	Components []struct {
		Name string `json:"name"`
	} `json:"components,omitempty"`
	Updates []struct {
		Display time.Time `json:"display_at,omitzero"`
		Body    string    `json:"body"`
	} `json:"incident_updates"`
}

type incidentSource struct {
	Host     string           `json:"host"`
	Checked  time.Time        `json:"checked_at"`
	Updated  time.Time        `json:"page_updated_at,omitzero"`
	Oldest   time.Time        `json:"oldest_record_created_at,omitzero"`
	Coverage string           `json:"coverage"`
	Reports  []publicIncident `json:"nearby_reports"`
}

func readIncidents(ctx context.Context, client *http.Client, host string, from, to time.Time) incidentSource {
	source := incidentSource{Host: host, Checked: time.Now().UTC(), Coverage: "unavailable"}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host+"/api/v2/incidents.json", nil)
	if err != nil {
		return source
	}
	resp, err := client.Do(req)
	if err != nil {
		return source
	}
	defer resp.Body.Close()
	var feed struct {
		Page struct {
			Updated time.Time `json:"updated_at"`
		} `json:"page"`
		Incidents []publicIncident `json:"incidents"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&feed) != nil || feed.Incidents == nil {
		return source
	}
	source.Updated = feed.Page.Updated
	source.Coverage = "recent reports only; publication may lag"
	source.Reports = []publicIncident{}
	for _, report := range feed.Incidents {
		if source.Oldest.IsZero() || report.Created.Before(source.Oldest) {
			source.Oldest = report.Created
		}
		// A retrospective can be created after resolution. Update times help find
		// candidates; only the publisher's account establishes actual impact.
		first, last := report.Created, report.Created
		include := func(t time.Time) {
			if !t.IsZero() && t.Before(first) {
				first = t
			}
			if t.After(last) {
				last = t
			}
		}
		include(report.Started)
		include(report.Resolved)
		for _, update := range report.Updates {
			include(update.Display)
		}
		if first.After(to.Add(time.Hour)) || (!report.Resolved.IsZero() && last.Before(from.Add(-time.Hour))) {
			continue
		}
		report.URL = "https://" + host + "/incidents/" + url.PathEscape(report.ID)
		source.Reports = append(source.Reports, report)
	}
	if source.Oldest.IsZero() || from.Before(source.Oldest) {
		source.Coverage = "incomplete: requested start predates available history or feed is empty"
	}
	return source
}

func ListHostedAgentIncidents() (mcp.Tool, mcp.ToolHandlerFor[ListHostedAgentIncidentsArgs, any], []string) {
	// Public feeds must not receive Buildkite credentials or forwarded headers.
	client := &http.Client{Timeout: 5 * time.Second}
	tool := mcp.Tool{
		Name:        "list_hosted_agent_incidents",
		Annotations: &mcp.ToolAnnotations{Title: "List Hosted Agent Incidents", ReadOnlyHint: true},
		Description: "Find public Buildkite and Namespace incident reports near a hosted job's wait. Use get_job_diagnostics for the wait window and platform. Results include unrelated reports within an hour on either side. " +
			"Cite the publisher's updates for impact times, platforms and exclusions. Report overlap only: timing cannot establish even a likely cause for this job. State incomplete or unavailable coverage. " +
			"If nothing matches, say no matching report was found in the sources checked; reports can appear later. Do not infer normal capacity or recommend changing limits from status reports.",
	}
	return tool, func(ctx context.Context, _ *mcp.CallToolRequest, args ListHostedAgentIncidentsArgs) (*mcp.CallToolResult, any, error) {
		ctx, span := trace.Start(ctx, "buildkite.ListHostedAgentIncidents")
		defer span.End()
		from, fromErr := time.Parse(time.RFC3339, args.From)
		to, toErr := time.Parse(time.RFC3339, args.To)
		if fromErr != nil || toErr != nil || to.Before(from) || to.Sub(from) > 24*time.Hour {
			return utils.NewToolResultError("Provide RFC 3339 from and to in order, at most 24 hours apart"), nil, nil
		}
		results := []incidentSource{
			readIncidents(ctx, client, "www.buildkitestatus.com", from, to),
			readIncidents(ctx, client, "namespace-status.com", from, to),
		}
		return mcpTextResult(span, results)
	}, nil
}
