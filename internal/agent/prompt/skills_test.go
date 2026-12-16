package prompt

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/skills"
	"github.com/stretchr/testify/require"
)

func TestPromptBuildUsesProvidedAvailableSkills(t *testing.T) {
	t.Parallel()

	workingDir := t.TempDir()
	store, err := config.Init(workingDir, "", false)
	require.NoError(t, err)

	p, err := NewPrompt("test", "{{.AvailSkillXML}}", WithAvailableSkills([]*skills.Skill{
		{
			Name:          "plugin-skill",
			Description:   "From a plugin",
			SkillFilePath: "/tmp/plugin/skills/plugin-skill/SKILL.md",
			Source:        "plugin:demo",
		},
	}))
	require.NoError(t, err)

	built, err := p.Build(context.Background(), "test-provider", "test-model", store)
	require.NoError(t, err)
	require.Contains(t, built, "<name>plugin-skill</name>")
	require.False(t, strings.Contains(built, "<type>builtin</type>"))
}

func TestSkillsUsageAvailability(t *testing.T) {
	t.Parallel()
	base, err := os.ReadFile("../templates/base.md.tpl")
	require.NoError(t, err)
	for _, catalog := range []bool{false, true} {
		for _, available := range []bool{false, true} {
			t.Run(fmt.Sprintf("catalog=%t/view=%t", catalog, available), func(t *testing.T) {
				t.Parallel()
				store, err := config.Init(t.TempDir(), t.TempDir(), false)
				require.NoError(t, err)
				store.Config().Options.ContextPaths = nil
				var skillsList []*skills.Skill
				if catalog {
					skillsList = []*skills.Skill{{Name: "example", Description: "Example skill", SkillFilePath: "/private/example/SKILL.md"}}
				}
				p, err := NewPrompt("test", string(base)+`{{template "skills_and_context" .}}`, WithAvailableSkills(skillsList), WithViewToolAvailable(available))
				require.NoError(t, err)
				built, err := p.Build(t.Context(), "test", "test", store)
				require.NoError(t, err)
				require.Equal(t, catalog, strings.Contains(built, "</available_skills>"))
				require.Equal(t, available, strings.Contains(built, "<skills_usage>"))
				require.NotContains(t, built, "<location>")
				require.NotContains(t, built, "/private/example")
				require.Contains(t, built, "A skill supplies context for the task you were given.")
				require.Contains(t, built, "never authorizes delegation, pushes or pull requests")
				if available {
					require.Contains(t, built, "`skill_name` set to the exact `<name>` (case sensitive)")
					require.Contains(t, built, "not listed above")
					require.Contains(t, built, "directory of the returned location")
					require.Contains(t, built, "do not try to execute their scripts")
				}
			})
		}
	}
}

func TestSkillsViewAvailableByDefault(t *testing.T) {
	t.Parallel()
	store, err := config.Init(t.TempDir(), t.TempDir(), false)
	require.NoError(t, err)
	p, err := NewPrompt("test", "{{.HasViewTool}}", WithAvailableSkills(nil))
	require.NoError(t, err)
	built, err := p.Build(t.Context(), "test", "test", store)
	require.NoError(t, err)
	require.Equal(t, "true", built)
}

func TestPromptBuildKeepsContextPathOrder(t *testing.T) {
	t.Parallel()

	workingDir := t.TempDir()
	names := []string{"ZETA.md", "alpha.md", "Mid.md", "beta.md"}
	for _, name := range names {
		require.NoError(t, os.WriteFile(filepath.Join(workingDir, name), []byte("content of "+name), 0o644))
	}
	store, err := config.Init(workingDir, t.TempDir(), false)
	require.NoError(t, err)
	store.Config().Options.ContextPaths = []string{"ZETA.md", "alpha.md", "zeta.md", "Mid.md", "beta.md"}

	p, err := NewPrompt("test", `{{range .ContextFiles}}{{.Content}};{{end}}`, WithAvailableSkills(nil))
	require.NoError(t, err)

	built, err := p.Build(t.Context(), "test", "test", store)
	require.NoError(t, err)
	require.Equal(t, "content of ZETA.md;content of alpha.md;content of Mid.md;content of beta.md;", built)
}

func TestPromptBuildSendsLinkedContextFilesOnce(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		link  func(target, link string) error
		paths []string
		want  string
	}{
		"link listed first": {
			link:  os.Symlink,
			paths: []string{"AGENTS.md", "CLAUDE.md", "other.md"},
			want:  "AGENTS.md:shared;other.md:other;",
		},
		"hard link": {
			link:  os.Link,
			paths: []string{"AGENTS.md", "CLAUDE.md", "other.md"},
			want:  "AGENTS.md:shared;other.md:other;",
		},
		"target listed first": {
			link:  os.Symlink,
			paths: []string{"CLAUDE.md", "AGENTS.md", "other.md"},
			want:  "CLAUDE.md:shared;other.md:other;",
		},
		"directory holding a linked file": {
			link:  os.Symlink,
			paths: []string{"CLAUDE.md", "docs", "other.md"},
			want:  "CLAUDE.md:shared;other.md:other;",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			workingDir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(workingDir, "CLAUDE.md"), []byte("shared"), 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(workingDir, "other.md"), []byte("other"), 0o644))
			if err := tt.link(filepath.Join(workingDir, "CLAUDE.md"), filepath.Join(workingDir, "AGENTS.md")); err != nil {
				t.Skipf("links unavailable: %v", err)
			}
			require.NoError(t, os.Mkdir(filepath.Join(workingDir, "docs"), 0o755))
			require.NoError(t, tt.link(filepath.Join(workingDir, "CLAUDE.md"), filepath.Join(workingDir, "docs", "AGENTS.md")))
			store, err := config.Init(workingDir, t.TempDir(), false)
			require.NoError(t, err)
			store.Config().Options.ContextPaths = tt.paths

			p, err := NewPrompt("test", `{{range .ContextFiles}}{{.Path}}:{{.Content}};{{end}}`, WithAvailableSkills(nil))
			require.NoError(t, err)

			built, err := p.Build(t.Context(), "test", "test", store)
			require.NoError(t, err)
			require.Equal(t, tt.want, strings.ReplaceAll(built, workingDir+string(filepath.Separator), ""))
		})
	}
}

func TestPromptBuildKeepsContextFilesThatDifferOnlyInCase(t *testing.T) {
	t.Parallel()

	workingDir := t.TempDir()
	upper := filepath.Join(workingDir, "AGENTS.md")
	lower := filepath.Join(workingDir, "agents.md")
	require.NoError(t, os.WriteFile(upper, []byte("upper"), 0o644))
	require.NoError(t, os.WriteFile(lower, []byte("lower"), 0o644))
	upperInfo, err := os.Stat(upper)
	require.NoError(t, err)
	lowerInfo, err := os.Stat(lower)
	require.NoError(t, err)
	if os.SameFile(upperInfo, lowerInfo) {
		t.Skip("the filesystem folds case")
	}
	store, err := config.Init(workingDir, t.TempDir(), false)
	require.NoError(t, err)
	store.Config().Options.ContextPaths = []string{"AGENTS.md", "agents.md"}

	p, err := NewPrompt("test", `{{range .ContextFiles}}{{.Content}};{{end}}`, WithAvailableSkills(nil))
	require.NoError(t, err)

	built, err := p.Build(t.Context(), "test", "test", store)
	require.NoError(t, err)
	require.Equal(t, "upper;lower;", built)
}
