package buildkite

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestHostedIncidentWindow(t *testing.T) {
	const feed = `{"page":{"updated_at":"2026-12-18T00:00:00Z"},"incidents":[
		{"id":"late","created_at":"2026-12-17T21:00:00Z","resolved_at":"2026-12-17T20:50:00Z",
		 "incident_updates":[{"display_at":"2026-12-17T19:31:00Z","body":"Delays in one region"}]},
		{"id":"outside","created_at":"2026-12-17T20:34:01Z","resolved_at":"2026-12-17T20:40:00Z"},
		{"id":"boundary","created_at":"2026-12-17T18:00:00Z","resolved_at":"2026-12-17T18:30:00Z"},
		{"id":"old","created_at":"2026-12-17T17:00:00Z","resolved_at":"2026-12-17T18:29:59Z"},
		{"id":"ongoing","created_at":"2026-12-16T01:00:00Z","resolved_at":null,"components":[{"name":"Linux"}]}
	]}`
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		require.Equal(t, http.MethodGet, r.Method)
		require.Equal(t, "https://namespace-status.com/api/v2/incidents.json", r.URL.String())
		require.Empty(t, r.Header.Get("Authorization"))
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(feed))}, nil
	})}
	from := time.Date(2026, 12, 17, 19, 30, 0, 0, time.UTC)
	got := readIncidents(t.Context(), client, "namespace-status.com", from, from.Add(4*time.Minute))
	require.Len(t, got.Reports, 3)
	require.Equal(t, "https://namespace-status.com/incidents/late", got.Reports[0].URL)
	require.Equal(t, "Delays in one region", got.Reports[0].Updates[0].Body)
	require.Equal(t, "boundary", got.Reports[1].ID)
	require.Equal(t, "Linux", got.Reports[2].Components[0].Name)
	require.Equal(t, "2026-12-16T01:00:00Z", got.Oldest.Format(time.RFC3339))
	before := from.Add(-72 * time.Hour)
	missing := readIncidents(t.Context(), client, "namespace-status.com", before, before.Add(time.Minute))
	require.Contains(t, missing.Coverage, "incomplete")
	require.Equal(t, []publicIncident{}, missing.Reports)
}

func TestHostedIncidentRetrospectives(t *testing.T) {
	const feed = `{"incidents":[
		{"id":"backdated","created_at":"2026-10-19T15:45:00Z","started_at":"2026-10-19T15:45:00Z","resolved_at":"2026-10-19T15:45:00Z",
		 "incident_updates":[{"display_at":"2026-10-19T15:45:00Z","created_at":"2026-10-19T17:39:44.928Z"}]},
		{"id":"published-late","created_at":"2026-11-16T17:19:37Z","resolved_at":"2026-11-16T09:20:00Z",
		 "incident_updates":[{"display_at":"2026-11-16T09:20:00Z","created_at":"2026-11-16T17:19:37Z"},
		                     {"display_at":"2026-11-16T08:00:00Z","created_at":"2026-11-16T17:19:37Z"},
		                     {"display_at":"2026-11-16T02:10:00Z","created_at":"2026-11-16T17:19:37Z"},
		                     {"display_at":"2026-11-16T00:56:00Z","created_at":"2026-11-16T17:19:37Z"}]},
		{"id":"inverted","created_at":"2026-09-28T01:30:00Z","started_at":"2026-09-30T06:30:46.969Z","resolved_at":"2026-09-28T01:30:00Z",
		 "incident_updates":[{"display_at":"2026-09-28T01:30:00Z","created_at":"2026-09-30T06:30:47.115Z"}]}
	]}`
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(feed))}, nil
	})}
	for _, tc := range []struct{ name, start, want string }{
		{"near update publication", "2026-10-19T17:00:00Z", "backdated"},
		{"between recovery and publication", "2026-11-16T13:00:00Z", ""},
		{"between resolution and inverted start", "2026-09-29T12:00:00Z", ""},
		{"between updates before recovery", "2026-11-16T05:00:00Z", "published-late"},
		{"near actual publication", "2026-11-16T17:15:00Z", "published-late"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			from, err := time.Parse(time.RFC3339, tc.start)
			require.NoError(t, err)
			got := readIncidents(t.Context(), client, "www.buildkitestatus.com", from, from.Add(5*time.Minute))
			if tc.want == "" {
				require.Equal(t, []publicIncident{}, got.Reports)
				return
			}
			require.Len(t, got.Reports, 1)
			require.Equal(t, tc.want, got.Reports[0].ID)
		})
	}
}

func TestHostedIncidentFeedUnavailable(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
	}{
		{503, `{"incidents":[]}`}, {200, `{"incidents":`}, {200, `{}`},
	} {
		client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
		})}
		now := time.Now()
		got := readIncidents(t.Context(), client, "www.buildkitestatus.com", now, now)
		require.Equal(t, "unavailable", got.Coverage)
		require.Nil(t, got.Reports)
	}
}

func TestHostedIncidentInvalidWindow(t *testing.T) {
	_, handler, _ := ListHostedAgentIncidents()
	for _, to := range []string{"invalid", "2026-12-17T08:00:00+01:00", "2026-12-18T08:00:01Z"} {
		result, _, err := handler(t.Context(), nil, ListHostedAgentIncidentsArgs{From: "2026-12-17T08:00:00Z", To: to})
		require.NoError(t, err)
		require.True(t, result.IsError, to)
	}
}
