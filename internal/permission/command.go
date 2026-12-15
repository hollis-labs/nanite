package permission

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	rules "github.com/hollis-labs/libs/security/policy/permission"
	"mvdan.cc/sh/v3/syntax"
)

// Compile once per policy. Only '*' is special. A trailing space-star or
// legacy colon-star also matches the command without any arguments.
func commandMatcher(authored []rules.Rule) (rules.Matcher, error) {
	patterns := make(map[string]*regexp.Regexp)
	for _, rule := range authored {
		key := rule.Pattern
		if key == "" || patterns[key] != nil {
			continue
		}
		text := strings.TrimSpace(key)
		suffix := ""
		if strings.HasSuffix(text, ":*") || strings.HasSuffix(text, " *") {
			text = strings.TrimSpace(text[:len(text)-2])
			suffix = `(?:[ \t]+.*)?`
		}
		expr := strings.ReplaceAll(regexp.QuoteMeta(text), `\*`, ".*")
		expr = strings.ReplaceAll(expr, " ", `[ \t]+`)
		re, err := regexp.Compile("(?s)^" + expr + suffix + "$")
		if err != nil {
			return rules.Matcher{}, fmt.Errorf("command pattern: %w", err)
		}
		patterns[key] = re
	}
	return rules.Matcher{Command: func(pattern, command string) bool {
		return patterns[pattern].MatchString(strings.TrimSpace(command))
	}}, nil
}

// Match the complete text (including authored pipeline patterns) and
// check individual calls for denies and asks. A patterned allow on one
// command cannot authorize a compound script. This is a textual policy,
// without variable expansion or execution of the submitted script.
func (p RulePDP) checkBash(ctx context.Context, scope, command string, meta rules.ToolMeta) rules.CheckResult {
	check := func(s string) rules.CheckResult {
		return p.engine.Check(ctx, scope, "bash", map[string]any{"command": s}, meta)
	}
	result := check(command)
	if result.Decision == rules.DecisionDeny {
		return result
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		return rules.CheckResult{Decision: rules.DecisionDeny, Reason: "cannot parse shell command for permission check"}
	}
	simple := len(file.Stmts) == 1
	if simple {
		stmt := file.Stmts[0]
		_, call := stmt.Cmd.(*syntax.CallExpr)
		simple = call && len(stmt.Redirs) == 0 && !stmt.Background
	}
	calls := 0
	syntax.Walk(file, func(node syntax.Node) bool {
		if result.Decision == rules.DecisionDeny {
			return false
		}
		switch node.(type) {
		case *syntax.CallExpr:
			calls++
		case *syntax.BinaryCmd:
		default:
			return true
		}
		part := command[node.Pos().Offset():node.End().Offset()]
		if part != command {
			sub := check(part)
			if sub.Decision == rules.DecisionDeny || (sub.Decision == rules.DecisionAsk && sub.MatchedRule != nil) {
				result = sub
			}
		}
		return true
	})
	if (!simple || calls != 1) && result.Decision == rules.DecisionAllow && result.MatchedRule != nil && result.MatchedRule.Pattern != "" {
		return rules.CheckResult{Decision: rules.DecisionAsk, Reason: "command pattern does not authorize a compound script"}
	}
	return result
}
