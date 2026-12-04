package buildkite

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidatePathIdentifierArguments(t *testing.T) {
	required := []string{"org_slug", "pipeline_slug"}
	for name, tc := range map[string]struct {
		arguments string
		rejected  string // the argument the error names, or "" when the call passes
	}{
		"RejectsEmptyRequiredIdentifier": {arguments: `{"org_slug":"acme","pipeline_slug":""}`, rejected: "pipeline_slug"},
		"AllowsEmptyOptionalIdentifier":  {arguments: `{"org_slug":"acme","pipeline_slug":"web","build_number":""}`},
		// update_pipeline and update_cluster send null to clear an ID.
		"AllowsNullIdentifier":               {arguments: `{"org_slug":"acme","pipeline_slug":"web","cluster_id":null}`},
		"AllowsSlashInNonIdentifierArgument": {arguments: `{"org_slug":"acme","pipeline_slug":"web","branch":"feature/login"}`},
		"RejectsDotSegment":                  {arguments: `{"org_slug":"acme","pipeline_slug":"web","build_number":".."}`, rejected: "build_number"},
		"RejectsArgumentsThatAreNotAnObject": {arguments: `["org_slug","acme"]`, rejected: "arguments"},
	} {
		t.Run(name, func(t *testing.T) {
			result := ValidatePathIdentifierArguments(json.RawMessage(tc.arguments), required)
			if tc.rejected == "" {
				require.Nil(t, result)
				return
			}
			require.NotNil(t, result)
			require.True(t, result.IsError)
			require.Contains(t, getTextResult(t, result).Text, tc.rejected)
		})
	}
}
