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
