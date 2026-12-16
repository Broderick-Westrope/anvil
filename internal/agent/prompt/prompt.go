package prompt

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"text/template"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/filepathext"
	"github.com/Broderick-Westrope/anvil/internal/home"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/Broderick-Westrope/anvil/internal/skills"
)

// Prompt represents a template-based prompt generator.
type Prompt struct {
	name               string
	template           string
	now                func() time.Time
	platform           string
	workingDir         string
	agentsBlock        string
	delegationWorkflow string
	agentBody          string
	appendPrompt       string
	allowedSkills      []string // nil = unrestricted, [] = none.
	availableSkills    []*skills.Skill
	hasAvailableSkills bool
	hasViewTool        bool
	hasValidateMermaid bool
}

type PromptDat struct {
	Provider      string
	Model         string
	Config        config.Config
	WorkingDir    string
	IsGitRepo     bool
	Platform      string
	Date          string
	GitStatus     string
	ContextFiles  []ContextFile
	AvailSkillXML string
	HasViewTool   bool
	// HasValidateMermaid reports whether the agent has the
	// validate_mermaid tool.
	HasValidateMermaid bool
	// AgentsBlock is an optional XML/markdown block describing available agents for orchestrator prompts.
	AgentsBlock string
	// DelegationWorkflow is an optional block describing when and how to delegate tasks to specialist agents.
	DelegationWorkflow string
	// AgentBody is an optional block describing the specialist agent's role and capabilities, injected into specialist prompts.
	AgentBody string
	// AppendPrompt is optional text appended at the end of the prompt, after skills and context files.
	AppendPrompt string
	// Diagrams reports whether the UI may render Mermaid fences as
	// diagrams (config.ConfigStore.DiagramsEnabled).
	Diagrams bool
	// SecretMasking reports whether credentials reach the model as
	// placeholders (config.ConfigStore.SecretsAtStartup).
	SecretMasking bool
}

type ContextFile struct {
	Path    string
	Content string
	info    os.FileInfo
}

type Option func(*Prompt)

func WithTimeFunc(fn func() time.Time) Option {
	return func(p *Prompt) {
		p.now = fn
	}
}

func WithPlatform(platform string) Option {
	return func(p *Prompt) {
		p.platform = platform
	}
}

func WithWorkingDir(workingDir string) Option {
	return func(p *Prompt) {
		p.workingDir = workingDir
	}
}

func WithAgentsBlock(block string) Option {
	return func(p *Prompt) {
		p.agentsBlock = block
	}
}

func WithDelegationWorkflow(workflow string) Option {
	return func(p *Prompt) {
		p.delegationWorkflow = workflow
	}
}

func WithAgentBody(body string) Option {
	return func(p *Prompt) {
		p.agentBody = body
	}
}

func WithAppendPrompt(appendPrompt string) Option {
	return func(p *Prompt) {
		p.appendPrompt = appendPrompt
	}
}

// WithAllowedSkills sets the per-agent skill allow-list. nil means
// unrestricted (all skills); an empty slice means no skills.
func WithAllowedSkills(allowed []string) Option {
	return func(p *Prompt) {
		p.allowedSkills = allowed
	}
}

// WithAvailableSkills sets the already-discovered skill set to expose in the
// prompt. Use this when a higher-level coordinator owns skill discovery.
func WithAvailableSkills(available []*skills.Skill) Option {
	return func(p *Prompt) {
		p.availableSkills = available
		p.hasAvailableSkills = true
	}
}

func WithViewToolAvailable(available bool) Option {
	return func(p *Prompt) {
		p.hasViewTool = available
	}
}

func WithValidateMermaidAvailable(available bool) Option {
	return func(p *Prompt) {
		p.hasValidateMermaid = available
	}
}

func NewPrompt(name, promptTemplate string, opts ...Option) (*Prompt, error) {
	p := &Prompt{
		name:               name,
		template:           promptTemplate,
		now:                time.Now,
		hasViewTool:        true,
		hasValidateMermaid: true,
	}
	for _, opt := range opts {
		opt(p)
	}
	return p, nil
}

func (p *Prompt) Build(ctx context.Context, provider, model string, store *config.ConfigStore) (string, error) {
	t, err := template.New(p.name).Parse(p.template)
	if err != nil {
		return "", fmt.Errorf("parsing template: %w", err)
	}
	var sb strings.Builder
	d, err := p.promptData(ctx, provider, model, store)
	if err != nil {
		return "", err
	}
	if err := t.Execute(&sb, d); err != nil {
		return "", fmt.Errorf("executing template: %w", err)
	}

	return sb.String(), nil
}

func processFile(filePath string) *ContextFile {
	info, err := os.Stat(filePath)
	if err != nil {
		return nil
	}
	content, err := os.ReadFile(filePath)
	if err != nil {
		return nil
	}
	return &ContextFile{
		Path:    filePath,
		Content: string(content),
		info:    info,
	}
}

func processContextPath(p string, store *config.ConfigStore) []ContextFile {
	var contexts []ContextFile
	fullPath := filepathext.SmartJoin(store.WorkingDir(), p)
	info, err := os.Stat(fullPath)
	if err != nil {
		return contexts
	}
	if info.IsDir() {
		filepath.WalkDir(fullPath, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() {
				if result := processFile(path); result != nil {
					contexts = append(contexts, *result)
				}
			}
			return nil
		})
	} else {
		result := processFile(fullPath)
		if result != nil {
			contexts = append(contexts, *result)
		}
	}
	return contexts
}

func dropSameFiles(files []ContextFile) []ContextFile {
	var kept []ContextFile
	for _, file := range files {
		if slices.ContainsFunc(kept, func(other ContextFile) bool { return os.SameFile(file.info, other.info) }) {
			continue
		}
		kept = append(kept, file)
	}
	return kept
}

// expandPath expands ~ and environment variables in file paths.
func expandPath(path string, store *config.ConfigStore) string {
	path = home.Long(path)
	// Handle environment variable expansion using the same pattern as config
	if strings.HasPrefix(path, "$") {
		if expanded, err := store.Resolver().ResolveValue(path); err == nil {
			path = expanded
		}
	}

	return path
}

func (p *Prompt) promptData(ctx context.Context, provider, model string, store *config.ConfigStore) (PromptDat, error) {
	workingDir := cmp.Or(p.workingDir, store.WorkingDir())
	platform := cmp.Or(p.platform, runtime.GOOS)

	// Context files keep the order of context_paths so the system prompt is
	// identical across runs and its prompt cache stays valid.
	var contextFiles []ContextFile
	seenPaths := map[string]bool{}

	cfg := store.Config()
	for _, pth := range cfg.Options.ContextPaths {
		expanded := expandPath(pth, store)
		pathKey := strings.ToLower(expanded)
		if seenPaths[pathKey] {
			continue
		}
		seenPaths[pathKey] = true
		contextFiles = append(contextFiles, processContextPath(expanded, store)...)
	}
	contextFiles = dropSameFiles(contextFiles)

	// Discover and load skills metadata.
	var availSkillXML string
	var allSkills []*skills.Skill
	if p.hasAvailableSkills {
		allSkills = append(allSkills, p.availableSkills...)
	} else {
		// Start with builtin skills.
		allSkills = skills.DiscoverBuiltin()
		builtinNames := make(map[string]bool, len(allSkills))
		for _, s := range allSkills {
			builtinNames[s.Name] = true
		}

		// Discover user skills from configured paths.
		if len(cfg.Options.SkillsPaths) > 0 {
			expandedPaths := make([]string, 0, len(cfg.Options.SkillsPaths))
			for _, pth := range cfg.Options.SkillsPaths {
				expandedPaths = append(expandedPaths, expandPath(pth, store))
			}
			for _, userSkill := range skills.Discover(expandedPaths) {
				if builtinNames[userSkill.Name] {
					slog.Warn("User skill overrides builtin skill", "name", userSkill.Name)
				}
				allSkills = append(allSkills, userSkill)
			}
		}

		// Deduplicate: user skills override builtins with the same name.
		allSkills = skills.Deduplicate(allSkills)

		// Filter out disabled skills.
		allSkills = skills.Filter(allSkills, cfg.Options.DisabledSkills)
	}

	// Apply per-agent skill allow-list (nil = unrestricted, [] = none).
	allSkills = skills.FilterByAllowList(allSkills, p.allowedSkills)

	if len(allSkills) > 0 {
		availSkillXML = skills.ToPromptXML(allSkills)
	}

	isGit := isGitRepo(store.WorkingDir())
	data := PromptDat{
		Provider:           provider,
		Model:              model,
		Config:             *cfg,
		WorkingDir:         filepath.ToSlash(workingDir),
		IsGitRepo:          isGit,
		Platform:           platform,
		Date:               p.now().Format("1/2/2006"),
		AvailSkillXML:      availSkillXML,
		HasViewTool:        p.hasViewTool,
		HasValidateMermaid: p.hasValidateMermaid,
		AgentsBlock:        p.agentsBlock,
		DelegationWorkflow: p.delegationWorkflow,
		AgentBody:          p.agentBody,
		AppendPrompt:       p.appendPrompt,
		Diagrams:           store.DiagramsEnabled(),
		SecretMasking:      store.SecretsAtStartup().MaskingEnabled(),
	}
	if isGit {
		var err error
		data.GitStatus, err = getGitStatus(ctx, store.WorkingDir())
		if err != nil {
			return PromptDat{}, err
		}
	}

	data.ContextFiles = contextFiles
	return data, nil
}

func isGitRepo(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, ".git"))
	return err == nil
}

func getGitStatus(ctx context.Context, dir string) (string, error) {
	sh := shell.NewShell(&shell.Options{
		WorkingDir: dir,
	})
	branch, err := getGitBranch(ctx, sh)
	if err != nil {
		return "", err
	}
	status, err := getGitStatusSummary(ctx, sh)
	if err != nil {
		return "", err
	}
	commits, err := getGitRecentCommits(ctx, sh)
	if err != nil {
		return "", err
	}
	return branch + status + commits, nil
}

func getGitBranch(ctx context.Context, sh *shell.Shell) (string, error) {
	out, _, err := sh.Exec(ctx, "git branch --show-current 2>/dev/null")
	if err != nil {
		return "", nil
	}
	out = strings.TrimSpace(out)
	if out == "" {
		return "", nil
	}
	return fmt.Sprintf("Current branch: %s\n", out), nil
}

func getGitStatusSummary(ctx context.Context, sh *shell.Shell) (string, error) {
	out, _, err := sh.Exec(ctx, "git status --short 2>/dev/null | head -20")
	if err != nil {
		return "", nil
	}
	out = strings.TrimSpace(out)
	if out == "" {
		return "Status: clean\n", nil
	}
	return fmt.Sprintf("Status:\n%s\n", out), nil
}

func getGitRecentCommits(ctx context.Context, sh *shell.Shell) (string, error) {
	out, _, err := sh.Exec(ctx, "git log --oneline -n 3 2>/dev/null")
	if err != nil || out == "" {
		return "", nil
	}
	out = strings.TrimSpace(out)
	return fmt.Sprintf("Recent commits:\n%s\n", out), nil
}

func (p *Prompt) Name() string {
	return p.name
}
