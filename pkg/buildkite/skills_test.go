package buildkite

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestListSkills(t *testing.T) {
	ctx := context.Background()

	t.Run("no query returns allowlisted MCP skills only", func(t *testing.T) {
		assert := require.New(t)

		tool, handler, _ := ListSkills()
		assert.NotNil(tool)
		assert.NotNil(handler)

		request := createMCPRequest(t, map[string]any{})
		result, _, err := handler(ctx, request, ListSkillsArgs{})
		assert.NoError(err)

		textContent := getTextResult(t, result)
		var skills []skillSummary
		assert.NoError(json.Unmarshal([]byte(textContent.Text), &skills))

		names := make([]string, len(skills))
		for i, s := range skills {
			names[i] = s.Name
			assert.NotEmpty(s.Description)
		}
		assert.Equal([]string{
			"buildkite-build-failures",
		}, names)
		// Hidden aliases and non-allowlisted skills must not appear in list_skills.
		for _, excluded := range []string{
			"debug-logs-guide",
			"buildkite-pipelines",
			"buildkite-cache",
			"buildkite-agent-runtime",
			"buildkite-cli",
			"buildkite-api",
			"buildkite-migration",
			"buildkite-preflight",
		} {
			assert.NotContains(names, excluded)
		}
	})

	t.Run("query filters by substring case-insensitively", func(t *testing.T) {
		assert := require.New(t)

		_, handler, _ := ListSkills()
		request := createMCPRequest(t, map[string]any{"query": "DEBUG"})
		result, _, err := handler(ctx, request, ListSkillsArgs{Query: "DEBUG"})
		assert.NoError(err)

		textContent := getTextResult(t, result)
		assert.Contains(textContent.Text, "buildkite-build-failures")
	})

	t.Run("query matching nothing returns empty list", func(t *testing.T) {
		assert := require.New(t)

		_, handler, _ := ListSkills()
		request := createMCPRequest(t, map[string]any{"query": "nonexistent-skill-xyz"})
		result, _, err := handler(ctx, request, ListSkillsArgs{Query: "nonexistent-skill-xyz"})
		assert.NoError(err)

		textContent := getTextResult(t, result)
		assert.JSONEq(`[]`, textContent.Text)
	})

	t.Run("multi-word query matches when all tokens appear out of order", func(t *testing.T) {
		assert := require.New(t)

		_, handler, _ := ListSkills()
		request := createMCPRequest(t, map[string]any{"query": "debug build failure"})
		result, _, err := handler(ctx, request, ListSkillsArgs{Query: "debug build failure"})
		assert.NoError(err)

		textContent := getTextResult(t, result)
		assert.Contains(textContent.Text, "buildkite-build-failures")
	})

	t.Run("multi-word query with one non-matching token returns empty list", func(t *testing.T) {
		assert := require.New(t)

		_, handler, _ := ListSkills()
		request := createMCPRequest(t, map[string]any{"query": "debug nonexistent"})
		result, _, err := handler(ctx, request, ListSkillsArgs{Query: "debug nonexistent"})
		assert.NoError(err)

		textContent := getTextResult(t, result)
		assert.JSONEq(`[]`, textContent.Text)
	})
}

func TestLoadSkill(t *testing.T) {
	ctx := context.Background()

	t.Run("canonical name returns body without frontmatter plus companion manifest", func(t *testing.T) {
		assert := require.New(t)

		tool, handler, _ := LoadSkill()
		assert.NotNil(tool)
		assert.NotNil(handler)

		request := createMCPRequest(t, map[string]any{"skill_name": "buildkite-build-failures"})
		result, _, err := handler(ctx, request, LoadSkillArgs{SkillName: "buildkite-build-failures"})
		assert.NoError(err)
		assert.False(result.IsError)

		textContent := getTextResult(t, result)
		assert.NotContains(textContent.Text, "---\nname:")
		assert.Contains(textContent.Text, "Companion files")
		assert.Contains(textContent.Text, "references/log-tools.md")
		assert.Contains(textContent.Text, "## Soft Failures")
		assert.Contains(textContent.Text, "`soft_failed: true`")
	})

	t.Run("legacy debug-logs-guide alias resolves to buildkite-build-failures", func(t *testing.T) {
		assert := require.New(t)

		_, handler, _ := LoadSkill()
		request := createMCPRequest(t, map[string]any{"skill_name": "debug-logs-guide"})
		result, _, err := handler(ctx, request, LoadSkillArgs{SkillName: "debug-logs-guide"})
		assert.NoError(err)
		assert.False(result.IsError)

		textContent := getTextResult(t, result)
		assert.Contains(textContent.Text, "# Buildkite Build Failures")
		assert.Contains(textContent.Text, "references/log-tools.md")
	})

	t.Run("file parameter loads companion reference file", func(t *testing.T) {
		assert := require.New(t)

		_, handler, _ := LoadSkill()
		request := createMCPRequest(t, map[string]any{
			"skill_name": "buildkite-build-failures",
			"file":       "references/log-tools.md",
		})
		result, _, err := handler(ctx, request, LoadSkillArgs{
			SkillName: "buildkite-build-failures",
			File:      "references/log-tools.md",
		})
		assert.NoError(err)
		assert.False(result.IsError)

		textContent := getTextResult(t, result)
		assert.Contains(textContent.Text, "# Log Tools Reference")
	})

	t.Run("path traversal and unsafe paths are rejected", func(t *testing.T) {
		_, handler, _ := LoadSkill()
		for _, badPath := range []string{
			"../buildkite-cli/SKILL.md",
			"/etc/passwd",
			".",
			"references\\log-tools.md",
			"references/../SKILL.md",
		} {
			t.Run(badPath, func(t *testing.T) {
				assert := require.New(t)
				request := createMCPRequest(t, map[string]any{
					"skill_name": "buildkite-build-failures",
					"file":       badPath,
				})
				result, _, err := handler(ctx, request, LoadSkillArgs{
					SkillName: "buildkite-build-failures",
					File:      badPath,
				})
				assert.NoError(err)
				assert.True(result.IsError)
				textContent := getTextResult(t, result)
				assert.Contains(textContent.Text, "invalid file path")
			})
		}
	})

	t.Run("unknown companion file lists valid companion files", func(t *testing.T) {
		assert := require.New(t)

		_, handler, _ := LoadSkill()
		request := createMCPRequest(t, map[string]any{
			"skill_name": "buildkite-build-failures",
			"file":       "references/missing.md",
		})
		result, _, err := handler(ctx, request, LoadSkillArgs{
			SkillName: "buildkite-build-failures",
			File:      "references/missing.md",
		})
		assert.NoError(err)
		assert.True(result.IsError)

		textContent := getTextResult(t, result)
		assert.Contains(textContent.Text, "references/log-tools.md")
	})

	t.Run("non-allowlisted skill from upstream repo is rejected", func(t *testing.T) {
		assert := require.New(t)

		_, handler, _ := LoadSkill()
		request := createMCPRequest(t, map[string]any{"skill_name": "buildkite-cli"})
		result, _, err := handler(ctx, request, LoadSkillArgs{SkillName: "buildkite-cli"})
		assert.NoError(err)
		assert.True(result.IsError)

		textContent := getTextResult(t, result)
		assert.Contains(textContent.Text, "buildkite-build-failures")
	})

	t.Run("unknown name returns error mentioning valid names", func(t *testing.T) {
		assert := require.New(t)

		_, handler, _ := LoadSkill()
		request := createMCPRequest(t, map[string]any{"skill_name": "nonexistent-skill"})
		result, _, err := handler(ctx, request, LoadSkillArgs{SkillName: "nonexistent-skill"})
		assert.NoError(err)
		assert.True(result.IsError)

		textContent := getTextResult(t, result)
		assert.Contains(textContent.Text, "buildkite-build-failures")
	})
}

func TestHandleDebugLogsGuideResource(t *testing.T) {
	assert := require.New(t)

	res, err := HandleDebugLogsGuideResource(context.Background(), &mcp.ReadResourceRequest{
		Params: &mcp.ReadResourceParams{URI: "buildkite://debug-logs-guide"},
	})
	assert.NoError(err)
	assert.Len(res.Contents, 1)
	assert.Equal("buildkite://debug-logs-guide", res.Contents[0].URI)
	assert.Equal("text/markdown", res.Contents[0].MIMEType)
	assert.NotContains(res.Contents[0].Text, "---\nname:")
	assert.Contains(res.Contents[0].Text, "# Buildkite Build Failures")
	assert.Contains(res.Contents[0].Text, "references/log-tools.md")
}
