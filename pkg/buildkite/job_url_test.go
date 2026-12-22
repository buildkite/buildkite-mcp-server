package buildkite

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseJobURL(t *testing.T) {
	const (
		base = "https://buildkite.com/acme/web/builds/19"
		job  = "0190f2a1-0000-4000-8000-000000000001"
		step = "0190f2a1-0000-4000-8000-000000000002"
	)
	for _, tt := range []struct {
		name, url, jobID, stepID, stepKey, wantErr string
	}{
		{name: "classic job fragment", url: base + "#" + job, jobID: job},
		{name: "classic log lines", url: base + "#" + job + "/L12-L20", jobID: job},
		{name: "list step output", url: base + "/list?sid=" + step + "&tab=output", stepID: step},
		{name: "canvas job", url: base + "/canvas?jid=" + job + "#/L10", jobID: job},
		{name: "waterfall step", url: base + "/waterfall?sid=" + step, stepID: step},
		{name: "nested view", url: base + "/steps/waterfall?jid=" + job, jobID: job},
		{name: "jid over sid", url: base + "/list?sid=" + step + "&jid=" + job, jobID: job},
		{name: "job fragment over sid", url: base + "/list?sid=" + step + "#" + job, jobID: job},
		{name: "step key", url: base + "/table?key=integration-tests", stepKey: "integration-tests"},
		{name: "legacy job route", url: "https://buildkite.com/organizations/acme/pipelines/web/builds/19/jobs/" + job, jobID: job},
		{name: "legacy table step path", url: base + "/table/" + step, stepID: step},
		{name: "legacy canvas step path", url: base + "/canvas/" + step, stepID: step},
		{name: "legacy waterfall step path", url: base + "/waterfall/" + step, stepID: step},
		{name: "bad host", url: "https://buildkite.com.example/acme/web/builds/19#" + job, wantErr: "absolute buildkite.com"},
		{name: "missing build number", url: "https://buildkite.com/acme/web/builds/list?sid=" + step, wantErr: "numeric build number"},
		{name: "no job or step", url: base + "/list#annotations", wantErr: "does not identify a job or step"},
		{name: "invalid job ID", url: base + "/list?jid=not-a-uuid", wantErr: "jid must be a job UUID"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseJobURL(tt.url)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, jobURLTarget{
				org: "acme", pipeline: "web", buildNumber: "19", jobID: tt.jobID, stepID: tt.stepID, stepKey: tt.stepKey,
			}, got)
		})
	}
}
