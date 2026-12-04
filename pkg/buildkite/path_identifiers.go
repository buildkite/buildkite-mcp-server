package buildkite

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/buildkite/buildkite-mcp-server/pkg/utils"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var pathIdentifierPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// validatePathIdentifiers checks identifiers that go into a request path,
// keyed by argument name, such as "org_slug". go-buildkite parses formatted
// paths as URLs, so delimiters and dot segments in an identifier can redirect
// a request to another API endpoint.
func validatePathIdentifiers(identifiers map[string]string) *mcp.CallToolResult {
	// Sort so the error names the same argument on every call.
	for _, name := range slices.Sorted(maps.Keys(identifiers)) {
		value := identifiers[name]
		if !pathIdentifierPattern.MatchString(value) || value == "." || value == ".." {
			return utils.NewToolResultError(fmt.Sprintf("'%s' may contain only letters, digits, '-', '_' and '.', and must not be '.' or '..'; got %q", name, value))
		}
	}
	return nil
}

// isPathIdentifier reports whether a tool argument holds a slug, ID, UUID or
// build number, which tools put into request paths.
func isPathIdentifier(name string) bool {
	return strings.HasSuffix(name, "_slug") || strings.HasSuffix(name, "_id") ||
		strings.HasSuffix(name, "_uuid") || strings.HasSuffix(name, "build_number")
}

// ValidatePathIdentifierArguments checks a tool call's raw arguments and
// returns an error result when a path identifier argument could redirect the
// call's API request. required lists the tool's required arguments: an empty
// required identifier is rejected, because it leaves an empty path segment,
// while an empty optional one passes, because it means omitted.
func ValidatePathIdentifierArguments(arguments json.RawMessage, required []string) *mcp.CallToolResult {
	if len(arguments) == 0 {
		return nil
	}
	var args map[string]any
	// The SDK has already parsed the arguments, so this fails only if its parser
	// and encoding/json disagree; reject rather than skip the check.
	if err := json.Unmarshal(arguments, &args); err != nil {
		return utils.NewToolResultError(fmt.Sprintf("arguments must be a JSON object: %v", err))
	}
	identifiers := map[string]string{}
	for name, value := range args {
		if s, ok := value.(string); ok && isPathIdentifier(name) && (s != "" || slices.Contains(required, name)) {
			identifiers[name] = s
		}
	}
	return validatePathIdentifiers(identifiers)
}
