package expr

import (
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/tidert/tidert/runtime/internal/application/compiler/diagnostic"
	"github.com/tidert/tidert/runtime/internal/application/compiler/position"
)

func ResolveInTree(file string, root *yaml.Node, engine *Engine, bag *diagnostic.Bag) {
	walkNode(file, root, "", engine, bag)
}

func walkNode(file string, n *yaml.Node, field string, engine *Engine, bag *diagnostic.Bag) {
	if n == nil {
		return
	}
	switch n.Kind {
	case yaml.DocumentNode, yaml.SequenceNode:
		for _, c := range n.Content {
			walkNode(file, c, field, engine, bag)
		}
	case yaml.MappingNode:
		for i := 1; i < len(n.Content); i += 2 {
			walkNode(file, n.Content[i], n.Content[i-1].Value, engine, bag)
		}
	case yaml.ScalarNode:
		if !strings.Contains(n.Value, "{{") {
			return
		}
		resolved, err := engine.ResolveStringIn(n.Value, field)
		if err != nil {
			bag.Add(diagnostic.Errorf(
				codeFor(err),
				position.Pos{File: file, Line: n.Line, Column: n.Column},
				"%v", err,
			))
			return
		}
		spliceResolved(n, resolved)
	}
}

func spliceResolved(n *yaml.Node, resolved string) {
	if structuralYAML(resolved) {
		var sub yaml.Node
		if err := yaml.Unmarshal([]byte(resolved), &sub); err == nil && len(sub.Content) > 0 {
			line, col := n.Line, n.Column
			*n = *sub.Content[0]
			n.Line, n.Column = line, col
			return
		}
	}
	n.Value = resolved
	n.Tag = ""
	n.Style = 0
}

func structuralYAML(s string) bool {
	t := strings.TrimSpace(s)
	if t == "" {
		return false
	}
	// Nested placeholders must stay scalar until the next resolve pass.
	if strings.Contains(t, "{{") {
		return false
	}
	// Flow / block sequences.
	if strings.HasPrefix(t, "- ") ||
		strings.HasPrefix(t, "-\n") ||
		strings.HasPrefix(t, "[") {
		return true
	}
	// Flow mappings: {key: value}
	if strings.HasPrefix(t, "{") {
		return true
	}
	// Block mappings (fragments/main_brain.yaml): require a real "key:" line AND
	// enough structure that we don't mis-parse single-line prose like "Note: …".
	var keys int
	for _, line := range strings.Split(t, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		idx := strings.IndexByte(line, ':')
		if idx <= 0 {
			continue
		}
		key := line[:idx]
		if strings.ContainsAny(key, " \t{}[]`'\"") {
			continue
		}
		keys++
	}
	return keys >= 2 || (keys == 1 && strings.Count(t, "\n") >= 1 && looksIndentedMap(t))
}

func looksIndentedMap(s string) bool {
	for _, line := range strings.Split(s, "\n") {
		if len(line) > 0 && (line[0] == ' ' || line[0] == '\t') {
			trimmed := strings.TrimSpace(line)
			if trimmed != "" && !strings.HasPrefix(trimmed, "#") {
				return true
			}
		}
	}
	return false
}

func codeFor(err error) diagnostic.Code {
	s := err.Error()
	switch {
	case strings.Contains(s, "unknown namespace"):
		return diagnostic.CodeUnknownNamespace
	case strings.Contains(s, "exceeded max depth"):
		return diagnostic.CodePlaceholderCycle
	case strings.Contains(s, "prompts/"):
		return diagnostic.CodeMissingPromptFile
	case strings.Contains(s, "skills/"):
		return diagnostic.CodeMissingSkillFile
	case strings.Contains(s, "asset"):
		return diagnostic.CodeMissingAssetFile
	case strings.Contains(s, "include:"):
		return diagnostic.CodeMissingIncludeFile
	case strings.Contains(s, "unresolved"):
		return diagnostic.CodeMissingEnvVar
	default:
		return diagnostic.CodeBadPlaceholderSyntax
	}
}
