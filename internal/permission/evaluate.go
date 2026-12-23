package permission

import (
	"cmp"
	"log/slog"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/permission/match"
)

// EvaluateResult holds the outcome of rule evaluation.
type EvaluateResult struct {
	FromSession bool // True if a session rule, not config, decided the action.
	Action      config.PermissionAction
	MatchedRule string // The pattern that produced this action (for logging).
	IsDefault   bool   // True if no rule matched, using default "ask".
	// ConfirmRule is the first confirm rule any input hit, set even when a
	// deny decided Action, so an auto-approved session still refuses.
	ConfirmRule string
}

// Evaluate walks the ordered rule list and returns the final action.
// Rules are evaluated in order; last match wins.
// configRules are from merged user+project config.
// sessionRules are ephemeral grants for the current session.
// Session grants can upgrade ask→allow but not deny or confirm.
func Evaluate(
	toolName string,
	toolInput string,
	configRules []config.PermissionRule,
	sessionRules []config.PermissionRule,
) EvaluateResult {
	configResult := evaluateRules(toolName, toolInput, configRules)

	// Walk session rules for a possible upgrade.
	sessionResult := evaluateRules(toolName, toolInput, sessionRules)

	var result EvaluateResult
	switch {
	case !configResult.matched && !sessionResult.matched:
		// No rule matched: default to ask.
		result = EvaluateResult{Action: config.PermissionAsk, IsDefault: true}
	case !sessionResult.matched:
		result = EvaluateResult{Action: configResult.action, MatchedRule: configResult.pattern}
	case !configResult.matched:
		result = EvaluateResult{Action: sessionResult.action, MatchedRule: sessionResult.pattern, FromSession: true}
	case configResult.action.Protected():
		slog.Debug("Session rule cannot override config deny or confirm",
			"tool", toolName,
			"config_pattern", configResult.pattern,
			"session_pattern", sessionResult.pattern,
		)
		result = EvaluateResult{Action: configResult.action, MatchedRule: configResult.pattern}
	default:
		result = EvaluateResult{Action: sessionResult.action, MatchedRule: sessionResult.pattern, FromSession: true}
	}
	result.ConfirmRule = cmp.Or(configResult.confirm, sessionResult.confirm)
	return result
}

// EvaluateAll evaluates multiple inputs against the rules and combines
// the results, worst outcome first: any deny wins, then any confirm,
// then any ask (or unmatched input), and only if every input is allowed
// is the overall action allow. The returned MatchedRule references the
// deciding input's rule.
//
// An empty inputs slice is evaluated as a single empty input
// (tool-name-only matching).
func EvaluateAll(
	toolName string,
	inputs []string,
	configRules []config.PermissionRule,
	sessionRules []config.PermissionRule,
) EvaluateResult {
	return evaluateAll(toolName, inputs, configRules, sessionRules, nil)
}

// evaluateAll is EvaluateAll, except that confirm rules don't apply to the
// inputs in unconfirmed.
func evaluateAll(
	toolName string,
	inputs []string,
	configRules []config.PermissionRule,
	sessionRules []config.PermissionRule,
	unconfirmed map[string]bool,
) EvaluateResult {
	if len(inputs) == 0 {
		return Evaluate(toolName, "", configRules, sessionRules)
	}
	var withoutConfirm []config.PermissionRule
	if len(unconfirmed) > 0 {
		withoutConfirm = dropConfirm(configRules)
	}

	var (
		denyResult    *EvaluateResult
		confirmResult *EvaluateResult
		askResult     *EvaluateResult
		lastResult    EvaluateResult
	)

	var confirmRule string
	for _, input := range inputs {
		rules := configRules
		if unconfirmed[input] {
			rules = withoutConfirm
		}
		result := Evaluate(toolName, input, rules, sessionRules)
		confirmRule = cmp.Or(confirmRule, result.ConfirmRule)
		slog.Debug("Permission segment evaluated",
			"tool", toolName,
			"input", input,
			"action", result.Action,
			"matched_rule", result.MatchedRule,
		)
		switch result.Action {
		case config.PermissionDeny:
			if denyResult == nil {
				denyResult = &result
			}
		case config.PermissionConfirm:
			if confirmResult == nil {
				confirmResult = &result
			}
		case config.PermissionAsk:
			if askResult == nil {
				askResult = &result
			}
		}
		lastResult = result
	}

	if denyResult != nil {
		denyResult.ConfirmRule = confirmRule
		return *denyResult
	}
	if confirmResult != nil {
		return *confirmResult
	}
	if askResult != nil {
		return *askResult
	}
	return lastResult
}

// dropConfirm returns rules without their confirm rules and sub-rules.
func dropConfirm(rules []config.PermissionRule) []config.PermissionRule {
	var kept []config.PermissionRule
	for _, rule := range rules {
		if len(rule.SubRules) == 0 {
			if rule.Action != config.PermissionConfirm {
				kept = append(kept, rule)
			}
			continue
		}
		var subs []config.PermissionSubRule
		for _, sub := range rule.SubRules {
			if sub.Action != config.PermissionConfirm {
				subs = append(subs, sub)
			}
		}
		if len(subs) > 0 {
			rule.SubRules = subs
			kept = append(kept, rule)
		}
	}
	return kept
}

// ruleResult holds the intermediate result of evaluating a rule list.
type ruleResult struct {
	matched bool
	action  config.PermissionAction
	pattern string
	// confirm is the first confirm rule that matched, if any.
	confirm string
}

// evaluateRules walks rules in order, returning the last matching result,
// except that a later allow or ask never lifts an earlier confirm: a
// grant appended to the config, or a project config's rule, can't remove
// the prompt a confirm rule promised. Only a later deny outranks it.
//
// Note: when a rule's tool pattern matches but none of its sub-rules
// match the input, the rule is treated as not matched — any earlier
// match (e.g. a broad "*": "allow") stands. To make a tool's sub-rules
// exhaustive, include a catch-all sub-rule such as "*": "ask".
func evaluateRules(toolName, toolInput string, rules []config.PermissionRule) ruleResult {
	var result ruleResult
	hit := func(action config.PermissionAction, pattern string) {
		result.matched, result.action, result.pattern = true, action, pattern
		if action == config.PermissionConfirm && result.confirm == "" {
			result.confirm = pattern
		}
	}

	for _, rule := range rules {
		toolMatched, err := match.Match(rule.ToolPattern, toolName)
		if err != nil {
			slog.Debug("Pattern match error", "pattern", rule.ToolPattern, "input", toolName, "error", err)
			continue
		}
		if !toolMatched {
			continue
		}

		if len(rule.SubRules) > 0 {
			// Walk sub-rules; last matching sub-rule wins.
			for _, sub := range rule.SubRules {
				inputMatched, err := match.Match(sub.InputPattern, toolInput)
				if err != nil {
					slog.Debug("Pattern match error", "pattern", sub.InputPattern, "input", toolInput, "error", err)
					continue
				}
				if !inputMatched {
					continue
				}
				hit(sub.Action, rule.ToolPattern+":"+sub.InputPattern)
				slog.Debug("Permission sub-rule matched",
					"tool", toolName,
					"input", toolInput,
					"tool_pattern", rule.ToolPattern,
					"input_pattern", sub.InputPattern,
					"action", sub.Action,
				)
			}
		} else {
			hit(rule.Action, rule.ToolPattern)
			slog.Debug("Permission rule matched",
				"tool", toolName,
				"pattern", rule.ToolPattern,
				"action", rule.Action,
			)
		}
	}

	if result.confirm != "" && !result.action.Protected() {
		result.action, result.pattern = config.PermissionConfirm, result.confirm
	}
	return result
}
