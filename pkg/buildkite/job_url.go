package buildkite

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

var (
	buildNumberPattern = regexp.MustCompile(`^[1-9][0-9]*$`)
	jobUUIDPattern     = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

type jobURLTarget struct {
	org, pipeline, buildNumber, jobID, stepID, stepKey string
}

func parseJobURL(rawURL string) (jobURLTarget, error) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || !strings.EqualFold(u.Host, "buildkite.com") || u.User != nil {
		return jobURLTarget{}, fmt.Errorf("url must be an absolute buildkite.com job or step URL")
	}

	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	if len(parts) >= 6 && parts[0] == "organizations" && parts[2] == "pipelines" {
		parts = append([]string{parts[1]}, parts[3:]...)
	}
	if len(parts) < 4 || parts[0] == "" || parts[1] == "" || parts[2] != "builds" || !buildNumberPattern.MatchString(parts[3]) {
		return jobURLTarget{}, fmt.Errorf("url must include the organization, pipeline, and numeric build number")
	}

	target := jobURLTarget{org: parts[0], pipeline: parts[1], buildNumber: parts[3]}
	query := u.Query()
	fragmentID, _, _ := strings.Cut(u.Fragment, "/")
	switch {
	case len(parts) >= 6 && parts[4] == "jobs" && jobUUIDPattern.MatchString(parts[5]):
		target.jobID = parts[5]
	case query.Get("jid") != "":
		target.jobID = query.Get("jid")
		if !jobUUIDPattern.MatchString(target.jobID) {
			return jobURLTarget{}, fmt.Errorf("url jid must be a job UUID")
		}
	case jobUUIDPattern.MatchString(fragmentID):
		target.jobID = fragmentID
	case query.Get("sid") != "":
		target.stepID = query.Get("sid")
		if !jobUUIDPattern.MatchString(target.stepID) {
			return jobURLTarget{}, fmt.Errorf("url sid must be a step UUID")
		}
	case len(parts) >= 6 && jobUUIDPattern.MatchString(parts[5]) && (parts[4] == "table" || parts[4] == "canvas" || parts[4] == "waterfall"):
		target.stepID = parts[5]
	case query.Get("key") != "":
		target.stepKey = query.Get("key")
	default:
		return jobURLTarget{}, fmt.Errorf("url does not identify a job or step; provide a job or step URL, or pass job_id or step_id with the build fields")
	}
	return target, nil
}
