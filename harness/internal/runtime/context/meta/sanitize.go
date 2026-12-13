package meta

import (
	"strings"

	"github.com/tidert/tidert/runtime/pkg/harness/toolname"
)

func Canonicalize(name string) string { return toolname.Canonicalize(name) }
func Sanitize(name string) string     { return toolname.Sanitize(name) }

func ResolveAlias(name string) string { return toolname.ResolveAlias(name) }
func SplitFQN(name string) (module, action string) {
	return toolname.SplitFQN(name)
}

func IsContextBuilderMeta(canonicalName string) bool {
	const prefix = "context_builder."
	if !strings.HasPrefix(canonicalName, prefix) {
		return false
	}
	switch canonicalName[len(prefix):] {
	case "search_tools",
		"get_tool",
		"execute_tool",
		"list_categories",
		"browse_category",
		"run_parallel",
		"background_run",
		"use_skill",
		"call_app",
		"change_mode",
		"wait",
		"ask_user",
		"request_connection",
		"request_secret",
		"report_problem",
		"ask_agent",
		"check_agent",
		"list_agent_sessions",
		"list_agents",
		"cancel_agent",
		"attach_file",
		"reply":
		return true
	}
	return false
}

func IsMemoryTool(canonicalName string) bool {
	const prefix = "memory."
	if !strings.HasPrefix(canonicalName, prefix) {
		return false
	}
	switch canonicalName[len(prefix):] {
	case "set_goal", "remember", "task_create", "task_update", "search_history", "read_history":
		return true
	}
	return false
}

func IsAgentSpawnTool(canonicalName string) bool {
	return canonicalName == "agent_spawn.agent"
}
