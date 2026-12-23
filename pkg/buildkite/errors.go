package buildkite

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/buildkite/buildkite-mcp-server/pkg/utils"
	"github.com/buildkite/go-buildkite/v5"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ErrUnauthorized is returned when the Buildkite API responds with HTTP 401.
// It is a *jsonrpc.Error so the MCP SDK passes it through the middleware chain
// rather than converting it to a tool result body. Library consumers can use
// errors.Is to detect this and trigger a reauth flow.
//
// The error code 401 is a positive, non-standard JSON-RPC code (conventional
// codes are negative). It is chosen deliberately for HTTP semantic alignment;
// jsonrpc.Error.Is compares by code value only, so detection via errors.Is is
// unaffected by the sign.
//
// Do not modify the fields of this value; treat it as a read-only sentinel.
var ErrUnauthorized = &jsonrpc.Error{
	Code:    http.StatusUnauthorized,
	Message: "buildkite: unauthorized",
}

func isBuildkiteUnauthorized(err error) bool {
	if errors.Is(err, ErrUnauthorized) {
		return true
	}

	var errResp *buildkite.ErrorResponse
	return errors.As(err, &errResp) && errResp.Response != nil && errResp.Response.StatusCode == http.StatusUnauthorized
}

func buildkiteRateLimitError(err error) *buildkite.ErrorResponse {
	var errResp *buildkite.ErrorResponse
	if errors.As(err, &errResp) && errResp.Response != nil && errResp.Response.StatusCode == http.StatusTooManyRequests {
		return errResp
	}
	return nil
}

// handleBuildkiteError converts a Buildkite API error into tool handler return values.
// On a 401 it returns (nil, nil, ErrUnauthorized) so the error propagates as a
// JSON-RPC error and can be intercepted by middleware. On other errors it returns
// a tool result error so the tool call succeeds at the JSON-RPC level but with an
// error body.
func handleBuildkiteError(err error) (*mcp.CallToolResult, any, error) {
	if isBuildkiteUnauthorized(err) {
		return nil, nil, ErrUnauthorized
	}
	if rateLimit := buildkiteRateLimitError(err); rateLimit != nil {
		return utils.NewToolResultError(rateLimitedMessage(rateLimit)), nil, nil
	}

	if errResp, ok := errors.AsType[*buildkite.ErrorResponse](err); ok {
		if errResp.RawBody != nil {
			return utils.NewToolResultError(string(errResp.RawBody)), nil, nil
		}
		if errResp.Message != "" {
			return utils.NewToolResultError(errResp.Message), nil, nil
		}
	}
	return utils.NewToolResultError(err.Error()), nil, nil
}

// partialResultErrorMessage keeps backoff guidance when a tool returns data
// alongside an error rather than returning an MCP tool error.
func partialResultErrorMessage(err error) string {
	if rateLimit := buildkiteRateLimitError(err); rateLimit != nil {
		return rateLimitedMessage(rateLimit)
	}
	return err.Error()
}

// rateLimitedMessage explains a 429 to the agent. It prefers the API's
// message, which names the exceeded limit and its reset time; RateLimit-Reset
// reports the organization's window even when a per-user limit was exceeded.
func rateLimitedMessage(errResp *buildkite.ErrorResponse) string {
	detail := "Retry in a minute."
	if errResp.Message != "" {
		detail = errResp.Message
	} else {
		// HEAD responses have no message. Retry-After identifies the wait for
		// endpoint-specific limits such as job log chunks. Without it, wait
		// for the longer of the organization and user windows.
		reset, err := strconv.Atoi(errResp.Response.Header.Get("Retry-After"))
		if err != nil || reset < 0 {
			reset = -1
			for _, header := range []string{"RateLimit-Reset", "RateLimit-User-Reset"} {
				if secs, err := strconv.Atoi(errResp.Response.Header.Get(header)); err == nil && secs >= 0 {
					reset = max(reset, secs)
				}
			}
		}
		if reset >= 0 {
			detail = fmt.Sprintf("The limit resets in %d seconds.", reset)
		}
	}
	return "Buildkite API rate limit exceeded (HTTP 429). " + detail +
		" If available, use get_rate_limit with the affected org_slug to inspect quota without consuming it." +
		" To stay under the limit, make fewer, broader calls, such as filtered list calls with a larger per_page, rather than one call per build or job."
}
