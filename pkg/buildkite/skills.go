package buildkite

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/buildkite/buildkite-mcp-server/pkg/trace"
	"github.com/buildkite/buildkite-mcp-server/pkg/utils"
	bkskills "github.com/buildkite/skills"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/attribute"
	"gopkg.in/yaml.v3"
)

type allowedSkill struct {
	Name    string
	Aliases []string
}

// allowedMCPSkills is the fail-closed allowlist of skills exposed from
// github.com/buildkite/skills. Non-MCP and CLI-only skills (such as
// buildkite-cli, buildkite-api, buildkite-migration, and buildkite-preflight)
// are omitted so agents do not attempt terminal-only workflows in MCP sessions.
var allowedMCPSkills = []allowedSkill{
	{Name: "buildkite-build-failures", Aliases: []string{"debug-logs-guide"}},
	{Name: "buildkite-pipelines"},
	{Name: "buildkite-cache"},
	{Name: "buildkite-agent-runtime"},
}

type skillCompanionFile struct {
	Path  string
	Lines int
	Chars int
}

type loadedSkill struct {
	Name        string
	Description string
	Body        string
	Files       []skillCompanionFile
	FileSet     map[string]struct{}
}

type skillCatalog struct {
	skills  []*loadedSkill
	byName  map[string]*loadedSkill
	byAlias map[string]*loadedSkill
}

type skillFrontmatter struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
}

var loadSkillCatalog = sync.OnceValue(func() *skillCatalog {
	catalog, err := buildSkillCatalog(bkskills.FS(), allowedMCPSkills)
	if err != nil {
		panic(fmt.Sprintf("load embedded skills: %v", err))
	}
	return catalog
})

func buildSkillCatalog(root fs.FS, allowed []allowedSkill) (*skillCatalog, error) {
	catalog := &skillCatalog{
		skills:  make([]*loadedSkill, 0, len(allowed)),
		byName:  make(map[string]*loadedSkill, len(allowed)),
		byAlias: make(map[string]*loadedSkill),
	}

	for _, entry := range allowed {
		raw, err := fs.ReadFile(root, path.Join(entry.Name, "SKILL.md"))
		if err != nil {
			return nil, fmt.Errorf("read %s/SKILL.md: %w", entry.Name, err)
		}

		meta, body, err := parseSkillMarkdown(string(raw))
		if err != nil {
			return nil, fmt.Errorf("parse %s/SKILL.md: %w", entry.Name, err)
		}
		if meta.Name != entry.Name {
			return nil, fmt.Errorf("skill %q frontmatter name %q does not match directory", entry.Name, meta.Name)
		}

		files, fileSet, err := collectCompanionFiles(root, entry.Name)
		if err != nil {
			return nil, fmt.Errorf("list companion files for %s: %w", entry.Name, err)
		}

		s := &loadedSkill{
			Name:        meta.Name,
			Description: meta.Description,
			Body:        body,
			Files:       files,
			FileSet:     fileSet,
		}
		catalog.skills = append(catalog.skills, s)
		catalog.byName[s.Name] = s
		for _, alias := range entry.Aliases {
			catalog.byAlias[alias] = s
		}
	}

	return catalog, nil
}

func parseSkillMarkdown(raw string) (skillFrontmatter, string, error) {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	rest, ok := strings.CutPrefix(normalized, "---\n")
	if !ok {
		return skillFrontmatter{}, "", fmt.Errorf("missing opening frontmatter delimiter")
	}
	header, body, ok := strings.Cut(rest, "\n---\n")
	if !ok {
		return skillFrontmatter{}, "", fmt.Errorf("missing closing frontmatter delimiter")
	}

	var meta skillFrontmatter
	if err := yaml.Unmarshal([]byte(header), &meta); err != nil {
		return skillFrontmatter{}, "", fmt.Errorf("decode frontmatter: %w", err)
	}
	meta.Name = strings.TrimSpace(meta.Name)
	meta.Description = strings.Join(strings.Fields(meta.Description), " ")
	if meta.Name == "" || meta.Description == "" {
		return skillFrontmatter{}, "", fmt.Errorf("frontmatter must include non-empty name and description")
	}

	return meta, strings.TrimLeft(body, "\n"), nil
}

func collectCompanionFiles(root fs.FS, skillName string) ([]skillCompanionFile, map[string]struct{}, error) {
	var files []skillCompanionFile
	fileSet := make(map[string]struct{})

	err := fs.WalkDir(root, skillName, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel := strings.TrimPrefix(p, skillName+"/")
		if rel == "SKILL.md" {
			return nil
		}
		data, err := fs.ReadFile(root, p)
		if err != nil {
			return err
		}
		text := strings.ReplaceAll(string(data), "\r\n", "\n")
		files = append(files, skillCompanionFile{
			Path:  rel,
			Lines: strings.Count(text, "\n") + 1,
			Chars: len(text),
		})
		fileSet[rel] = struct{}{}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}

	slices.SortFunc(files, func(a, b skillCompanionFile) int {
		return strings.Compare(a.Path, b.Path)
	})
	return files, fileSet, nil
}

func (c *skillCatalog) resolve(name string) *loadedSkill {
	if s, ok := c.byName[name]; ok {
		return s
	}
	return c.byAlias[name]
}

func (c *skillCatalog) canonicalNames() []string {
	names := make([]string, len(c.skills))
	for i, s := range c.skills {
		names[i] = s.Name
	}
	return names
}

func formatSkillDocument(s *loadedSkill) string {
	if len(s.Files) == 0 {
		return s.Body
	}
	var b strings.Builder
	b.WriteString("Companion files (pass as `file` to `load_skill`):\n")
	for _, f := range s.Files {
		fmt.Fprintf(&b, "- %s (%d lines, %d chars)\n", f.Path, f.Lines, f.Chars)
	}
	b.WriteString("\n")
	b.WriteString(s.Body)
	return b.String()
}

type skillSummary struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// matchesAllTokens reports whether every token is a substring of haystack.
// An empty token list matches everything.
func matchesAllTokens(haystack string, tokens []string) bool {
	for _, t := range tokens {
		if !strings.Contains(haystack, t) {
			return false
		}
	}
	return true
}

type ListSkillsArgs struct {
	ToolInput
	Query string `json:"query,omitempty" jsonschema:"Optional case-insensitive filter over skill name and description"`
}

func ListSkills() (mcp.Tool, mcp.ToolHandlerFor[ListSkillsArgs, any], []string) {
	return mcp.Tool{
		Name:        "list_skills",
		Description: "List available skill guides that document usage patterns, pitfalls, and workflows for Buildkite MCP tools",
		Annotations: &mcp.ToolAnnotations{
			Title:        "List Skill Guides",
			ReadOnlyHint: true,
		},
	}, func(ctx context.Context, request *mcp.CallToolRequest, args ListSkillsArgs) (*mcp.CallToolResult, any, error) {
		_, span := trace.Start(ctx, "buildkite.ListSkills")
		defer span.End()

		span.SetAttributes(attribute.String("query", args.Query))

		catalog := loadSkillCatalog()
		results := []skillSummary{}
		tokens := strings.Fields(strings.ToLower(args.Query))
		for _, s := range catalog.skills {
			haystack := strings.ToLower(s.Name + " " + s.Description)
			if matchesAllTokens(haystack, tokens) {
				results = append(results, skillSummary{Name: s.Name, Description: s.Description})
			}
		}

		return mcpTextResult(span, results)
	}, []string{}
}

type LoadSkillArgs struct {
	ToolInput
	SkillName string `json:"skill_name" jsonschema:"Name of the skill to load, as returned by list_skills"`
	File      string `json:"file,omitempty" jsonschema:"Optional companion file path within the skill (for example, references/log-tools.md); omit to load SKILL.md"`
}

func LoadSkill() (mcp.Tool, mcp.ToolHandlerFor[LoadSkillArgs, any], []string) {
	return mcp.Tool{
		Name:        "load_skill",
		Description: "Load the full content of a skill guide by name, or a companion reference or example file within that skill",
		Annotations: &mcp.ToolAnnotations{
			Title:        "Load Skill Guide",
			ReadOnlyHint: true,
		},
	}, func(ctx context.Context, request *mcp.CallToolRequest, args LoadSkillArgs) (*mcp.CallToolResult, any, error) {
		_, span := trace.Start(ctx, "buildkite.LoadSkill")
		defer span.End()

		catalog := loadSkillCatalog()
		match := catalog.resolve(args.SkillName)

		span.SetAttributes(
			attribute.String("skill_name", args.SkillName),
			attribute.String("file", args.File),
			attribute.Bool("matched", match != nil),
		)

		if match == nil {
			return utils.NewToolResultError(fmt.Sprintf("unknown skill %q, valid skills are: %s", args.SkillName, strings.Join(catalog.canonicalNames(), ", "))), nil, nil
		}

		if args.File == "" || args.File == "SKILL.md" {
			return utils.NewToolResultText(formatSkillDocument(match)), nil, nil
		}

		if !fs.ValidPath(args.File) || args.File == "." || strings.Contains(args.File, "\\") {
			return utils.NewToolResultError(fmt.Sprintf("invalid file path %q for skill %q", args.File, match.Name)), nil, nil
		}

		if _, ok := match.FileSet[args.File]; !ok {
			if len(match.Files) == 0 {
				return utils.NewToolResultError(fmt.Sprintf("unknown file %q for skill %q (this skill has no companion files)", args.File, match.Name)), nil, nil
			}
			valid := make([]string, len(match.Files))
			for i, f := range match.Files {
				valid[i] = f.Path
			}
			return utils.NewToolResultError(fmt.Sprintf("unknown file %q for skill %q, valid companion files are: %s", args.File, match.Name, strings.Join(valid, ", "))), nil, nil
		}

		content, err := fs.ReadFile(bkskills.FS(), path.Join(match.Name, args.File))
		if err != nil {
			return utils.NewToolResultError(fmt.Sprintf("failed to read file %q for skill %q: %v", args.File, match.Name, err)), nil, nil
		}

		return utils.NewToolResultText(string(content)), nil, nil
	}, []string{}
}
