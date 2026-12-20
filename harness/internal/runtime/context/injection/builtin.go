package injection

import (
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
)

func builtinToolSpecs() []llm.ToolSpec {
	return []llm.ToolSpec{
		{
			Name:        "context_builder.search_tools",
			Description: "Discover tools in the visible index — ONE tool, three modes by params: (1) query=\"read a file\" → hybrid semantic+keyword search, ranked hits ; (2) category=\"filesystem\" → list every tool in that domain (use page to paginate) ; (3) NO args → list the available domains/categories. After you find a tool, call get_tool for its exact parameters, then call it (or execute_tool).",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{
						"type":        "string",
						"description": "Natural-language search, e.g. 'read a file', 'send HTTP POST'. Omit to browse/list instead.",
					},
					"category": map[string]any{
						"type":        "string",
						"description": "Domain/module to list in full, e.g. 'filesystem'. Used when query is empty.",
					},
					"limit": map[string]any{
						"type":        "integer",
						"description": "Max search hits (query mode).",
						"default":     5,
					},
					"page": map[string]any{
						"type":        "integer",
						"description": "Page number when browsing a category.",
						"default":     1,
					},
				},
			},
		},
		{
			Name:        "context_builder.get_tool",
			Description: "Returns the full JSON schema (params, types, examples) for one tool. Call before execute_tool to know exactly which params to pass.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name": map[string]any{
						"type":        "string",
						"description": "Tool FQN, e.g. 'filesystem.read'.",
					},
				},
				"required": []string{"name"},
			},
		},
		{
			Name:        "context_builder.execute_tool",
			Description: "Execute any tool by name with the given parameters. The runtime also auto-routes direct calls (e.g. filesystem.read({...})) through this action. Pass `params` as a native JSON OBJECT, never a stringified blob — a hand-escaped string breaks on large values. For a large or JSON-heavy file body, use the target tool's `content_b64` (base64) field so escaping can't fail.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name": map[string]any{
						"type":        "string",
						"description": "Tool FQN to call.",
					},
					"params": map[string]any{
						"type":        "object",
						"description": "Parameters object matching the tool's schema.",
					},
				},
				"required": []string{"name", "params"},
			},
		},
		{
			Name:        "context_builder.run_parallel",
			Description: `Run several INDEPENDENT tool calls at once instead of one-by-one. Reach for this whenever you have 2+ calls whose inputs don't depend on each other — e.g. reading several files, grepping several patterns, hitting several endpoints. It's much faster than sequential calls and keeps the turn tight. Do NOT use it for steps that must run in order (a write that depends on a prior read), and don't wrap a single call in it. Pass "tasks" as a list of {tool, args}, e.g. {"tasks":[{"tool":"filesystem.read","args":{"path":"a.go"}},{"tool":"filesystem.read","args":{"path":"b.go"}}]}. Each task is isolated (one failing doesn't cancel the others) and results return in input order. 1-50 tasks.`,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"tasks": map[string]any{
						"type":        "array",
						"description": "Tool calls to run concurrently (1-50). Each item is {tool, args}.",
						"minItems":    1,
						"maxItems":    50,
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"tool": map[string]any{"type": "string", "description": "Tool name, e.g. filesystem.read."},
								"args": map[string]any{"type": "object", "description": "Arguments for that tool."},
							},
							"required": []string{"tool", "args"},
						},
					},
				},
				"required": []string{"tasks"},
			},
		},
		{
			Name: "context_builder.background_run",
			Description: "Run any tool or shell command off the critical path — never block a turn on something slow. " +
				"Launch it, keep doing useful work in the same turn, then get the result automatically or check it later.\n\n" +
				"MODES (select by params):\n" +
				"  LAUNCH   name+params → task_id. Start a tool in the background. Do other work immediately after.\n" +
				"  STATUS   task_id → current state + live log tail. Poll progress without waiting.\n" +
				"  WAIT     task_id+wait=true+timeout? → blocks until completion. Use only when you truly have nothing else to do.\n" +
				"  CANCEL   task_id+cancel=true → stops the task.\n" +
				"  LIST     list_tasks=true → all running/recent tasks this session.\n\n" +
				"SMART WAITING (preferred over polling):\n" +
				"  notify_when: \"pattern\" — launch+set: agent is AUTO-WOKEN in a NEW TURN the moment the pattern\n" +
				"    appears in the output. No polling, no blocking. You get [BACKGROUND TASK READY] with the relevant\n" +
				"    log tail. Use for: servers starting, tests passing, builds completing, any recognizable line.\n" +
				"    Example: background_run(name=\"bash.run\", params={command:\"npm run dev\"}, notify_when=\"ready on port 3000\")\n" +
				"  wait_for: \"pattern\"+task_id — sync poll: block THIS turn until pattern seen (timeout default 60s).\n" +
				"    Use for short waits (< 30s) when you need the result before continuing.\n\n" +
				"WATCH MODE (run command repeatedly):\n" +
				"  watch=true+command+interval(s)+until(optional pattern) → runs command every N seconds as a loop.\n" +
				"  If until is set, stops and notifies when the pattern appears. Ideal for: health checks, waiting\n" +
				"  for a container to become healthy, watching a log file for an event.\n" +
				"  Example: background_run(watch=true, command=\"docker ps\", interval=2, until=\"healthy\")\n\n" +
				"SIGNALS & STDIN (for running tasks):\n" +
				"  signal: \"SIGINT\"|\"SIGTERM\" + task_id → send graceful signal. SIGINT = Ctrl+C, SIGTERM = graceful stop.\n" +
				"    Use SIGINT to stop a server cleanly, SIGTERM for graceful shutdown, vs cancel=true (SIGKILL).\n" +
				"  stdin: \"text\\n\" + task_id → pipe text to task stdin. Answers interactive prompts, feeds REPLs.\n\n" +
				"OUTPUT CONTROL:\n" +
				"  tail_lines: N — how many recent log lines to return (default 100, 0=all 64KB window).\n" +
				"  settle_seconds: N — how long to wait for fast-failing tasks before returning task_id (default 2s).\n\n" +
				"GOLDEN RULES:\n" +
				"  • NEVER block on slow work — launch it and continue. Use notify_when to be woken automatically.\n" +
				"  • Prefer notify_when over wait or polling — the agent is woken the instant the pattern appears.\n" +
				"  • Fan-out: launch multiple tasks in ONE step, they run in parallel. Collect later.\n" +
				"  • For specialist sub-agents use the `agent` tool instead of background_run.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name":           map[string]any{"type": "string", "description": "Tool FQN to run in background, e.g. \"bash.run\". Required for launch."},
					"params":         map[string]any{"type": "object", "description": "Parameters for the tool being launched."},
					"notify_when":    map[string]any{"type": "string", "description": "Pattern to watch for in live output. When found, the agent is automatically woken in a NEW TURN with [BACKGROUND TASK READY] — no polling needed. Set at launch time alongside name+params."},
					"wait_for":       map[string]any{"type": "string", "description": "Block THIS turn until this pattern appears in the task's live log (polls every 300ms). Requires task_id. Use for short waits < 30s."},
					"watch":          map[string]any{"type": "boolean", "description": "Run command repeatedly every interval seconds as a background loop."},
					"command":        map[string]any{"type": "string", "description": "Shell command to run repeatedly in watch mode."},
					"interval":       map[string]any{"type": "number", "description": "Watch interval in seconds (default 2)."},
					"until":          map[string]any{"type": "string", "description": "Stop watching when this pattern appears in the output."},
					"task_id":        map[string]any{"type": "string", "description": "ID of an existing background task (for status/wait/cancel/signal/stdin/wait_for)."},
					"wait":           map[string]any{"type": "boolean", "description": "Block until task completes. Set with task_id. Use only when you have nothing else to do."},
					"timeout":        map[string]any{"type": "number", "description": "Timeout in seconds for wait or wait_for (default: wait=∞, wait_for=60)."},
					"tail_lines":     map[string]any{"type": "number", "description": "Lines of live log to return in status/wait (default 100, 0=all)."},
					"signal":         map[string]any{"type": "string", "description": "Signal to send to running task: \"SIGINT\" (Ctrl+C graceful), \"SIGTERM\" (graceful stop). Requires task_id."},
					"stdin":          map[string]any{"type": "string", "description": "Text to pipe to task stdin (e.g. \"yes\\n\" to answer a prompt). Requires task_id."},
					"cancel":         map[string]any{"type": "boolean", "description": "Kill the task (SIGKILL). Requires task_id."},
					"list_tasks":     map[string]any{"type": "boolean", "description": "List all background tasks for this session."},
					"settle_seconds": map[string]any{"type": "number", "description": "Seconds to wait for a fast-failing launch before returning task_id (default 2, 0=immediate)."},
				},
			},
		},
	}
}

// waitToolSpec is the meta-tool that lets an agent block until something
// happens, instead of polling in a loop. It rides in the discovery set (see
// builtinsForMode) so any agent with tools can use it after firing off async
// work.
func waitToolSpec() llm.ToolSpec {
	return llm.ToolSpec{
		Name:        "context_builder.wait",
		Description: "Wait up to `timeout_seconds`, but return EARLY the moment something happens - a sub-agent you spawned finishes or errors, a background task ends, or the user sends a message. Use this after starting async work (a fire-and-forget sub-agent, a background_run) instead of calling status in a loop: it wakes you as soon as there's something to act on, and otherwise returns when the timeout elapses. The result says why it woke (event details, or timeout).",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"timeout_seconds": map[string]any{
					"type":        "integer",
					"description": "Max seconds to wait before returning (default 30, max 600). Returns sooner if an event wakes you.",
					"default":     30,
				},
				"reason": map[string]any{
					"type":        "string",
					"description": "A SHORT phrase IN ENGLISH describing what you're waiting for - it is shown to the user next to a live countdown, so keep it a few words and in English (e.g. \"for the researcher to finish\", \"for the build to complete\"). Not a sentence.",
				},
			},
		},
	}
}

// changeModeToolSpec is the meta-tool an agent gets when the app sets
// runtime.agent_can_switch_mode and declares modes: it lets the agent move
// between modes mid-turn. Defined on its own (not inside builtinToolSpecs) so it
// is only ever added when explicitly opted in - it never touches the default
// tool surface.
// knowledgeSearchToolSpec is the agent's door to the knowledge bases attached to
// it in the app. The agent passes only a query — never a KB id or scope; the
// server resolves the granted KBs from the authenticated caller (workspace
// isolation). Available to every agent; returns a clear note when none attached.
func knowledgeSearchToolSpec() llm.ToolSpec {
	return llm.ToolSpec{
		Name:        "knowledge.search",
		Description: "Search the knowledge base(s) attached to this agent — the company/domain documents the user uploaded. ALWAYS use this FIRST for any question about facts, documents, policies, people, products, codenames, or anything specific to the user's organization, BEFORE searching files (grep) or answering from memory. The knowledge base is NOT in the workspace files — grep will not find it; only this tool can. You pass only a query; it returns ranked passages with their source.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query": map[string]any{
					"type":        "string",
					"description": "What to look up, in natural language.",
				},
				"top_k": map[string]any{
					"type":        "integer",
					"description": "Max passages to return (default 5).",
					"default":     5,
				},
			},
			"required": []string{"query"},
		},
	}
}

// replyToolSpec is the single reply spec, injected UNIVERSALLY (like
// knowledge.search) so ANY agent that receives an inter-agent message can answer
// it — no grant needed on the responder side. Initiating (ask_agent) stays
// opt-in; answering is always available. When the agent has no inter-agent
// message to answer, calling it just errors gracefully.
// ReplyToolSpec is the reply tool as the model sees it, for an agent that
// takes part in agent messaging but has no other tool to carry it.
func ReplyToolSpec() llm.ToolSpec {
	s := replyToolSpec()
	s.Name = sanitizeToolName(s.Name)
	return s
}

func replyToolSpec() llm.ToolSpec {
	return llm.ToolSpec{
		Name:        "context_builder.reply",
		Description: "Answer a SPECIFIC inter-agent request another agent sent you (it arrives framed with a message_id). ALWAYS reply when another agent asks you something — that agent is waiting on your answer; finish the work, then call reply with the message_id and your result (a short summary of what you did, an answer, or why you couldn't). It also answers a message from another conversation of your channel that reaches you while you work (it carries a message_id too): answer that one right away, your answer is posted in that conversation and your work goes on. Only for a message that carries a message_id — not for talking to the user otherwise.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"message_id": map[string]any{"type": "string", "description": "The message_id from the agent request you are answering."},
				"answer":     map[string]any{"type": "string", "description": "Your answer to that request."},
			},
			"required": []string{"message_id", "answer"},
		},
	}
}

// attachFileToolSpec is injected UNIVERSALLY (like reply): any agent that
// produces a file the user should get calls it to make that file downloadable.
func attachFileToolSpec() llm.ToolSpec {
	return llm.ToolSpec{
		Name:        "context_builder.attach_file",
		Description: "Make a file in the workspace downloadable by the user. Call this whenever you have produced or want to hand over a file (a document, export, report, image, archive…). It returns a clickable download the user (or another agent you reply to) can open, working across sessions and always scoped to the workspace. RULE: never tell the user a file is ready or name a file path in your reply UNLESS you have attached it with this tool — an unattached path is not downloadable and just frustrates them. Pass the workspace-relative `path`; optionally a friendlier `name`. To hand over a file another agent produced (e.g. one you delegated to), pass its `app_id` and `session_id` too.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path":       map[string]any{"type": "string", "description": "Workspace-relative path of the file to share (e.g. \"report.docx\", \"exports/data.csv\")."},
				"name":       map[string]any{"type": "string", "description": "Optional friendly filename shown to the user (defaults to the file's own name)."},
				"app_id":     map[string]any{"type": "string", "description": "Optional: the app of another session whose file you're handing over (defaults to yours)."},
				"session_id": map[string]any{"type": "string", "description": "Optional: that session's id (defaults to the current session)."},
			},
			"required": []string{"path"},
		},
	}
}

func changeModeToolSpec() llm.ToolSpec {
	return llm.ToolSpec{
		Name:        "context_builder.change_mode",
		Description: "Switch this session to another mode, right now, mid-turn. A mode changes which tools are available and how you work; the modes available to you (and the one you're in) are listed in your instructions. The user sees the switch and can cancel it - if they do, this returns an error and the mode is unchanged.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"mode": map[string]any{
					"type":        "string",
					"description": "The id of the mode to switch to (one of the modes listed in your instructions).",
				},
				"reason": map[string]any{
					"type":        "string",
					"description": "Optional one-line reason, shown to the user while they decide whether to allow the switch.",
				},
			},
			"required": []any{"mode"},
		},
	}
}

func focusedToolSpecs() []llm.ToolSpec {
	return []llm.ToolSpec{
		{
			Name:        "context_builder.search_tools",
			Description: "Find a tool that is not in your list. Every tool you are allowed to use can be found here. Returns the best matches with their full parameters, ready for execute_tool. Search before saying something cannot be done.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "What you need to do, in a few plain words."},
					"limit": map[string]any{"type": "integer", "description": "How many matches.", "default": 4},
				},
				"required": []string{"query"},
			},
		},
		{
			Name:        "context_builder.execute_tool",
			Description: "Run a tool that search_tools returned, with the parameters it showed. Tools already in your list are called directly.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name":   map[string]any{"type": "string", "description": "The tool's name, as search_tools returned it."},
					"params": map[string]any{"type": "object", "description": "Its parameters."},
				},
				"required": []string{"name", "params"},
			},
		},
	}
}

func builtinsForMode(mode Mode, hasTools, hasDynamicCatalog bool) []llm.ToolSpec {
	if !hasTools {
		return nil
	}
	byName := make(map[string]llm.ToolSpec, 8)
	for _, s := range builtinToolSpecs() {
		byName[s.Name] = s
	}
	// wait rides alongside background_run: an agent doing async work needs to
	// block for events instead of polling. Defined separately (like change_mode)
	// so it is picked explicitly, never leaked into unrelated tool sets.
	byName["context_builder.wait"] = waitToolSpec()
	pick := func(names ...string) []llm.ToolSpec {
		out := make([]llm.ToolSpec, 0, len(names))
		for _, n := range names {
			if s, ok := byName["context_builder."+n]; ok {
				out = append(out, s)
			}
		}
		return out
	}
	discovery := func() []llm.ToolSpec {
		return pick("search_tools", "get_tool", "execute_tool", "run_parallel", "background_run", "wait")
	}
	switch mode {
	case ModeCompactDirect:
		if hasDynamicCatalog {
			return discovery()
		}
		return pick("get_tool", "execute_tool", "run_parallel", "background_run", "wait")
	case ModeDiscovery:
		return discovery()
	case ModeFocused:
		return focusedToolSpecs()
	default:
		if hasDynamicCatalog {
			return discovery()
		}
		return pick("run_parallel", "background_run", "wait")
	}
}

func CallAppSpec() []llm.ToolSpec {
	specs := []llm.ToolSpec{
		{
			Name:        "context_builder.call_app",
			Description: "Invoke another DEPLOYED app as a sub-tool (composition). NOT for delegating to a sub-agent — use the `agent` tool for that. Returns the called app's final agent reply.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"app_id":  map[string]any{"type": "string", "description": "Target deployed app id."},
					"prompt":  map[string]any{"type": "string", "description": "Message to send as the user input."},
					"timeout": map[string]any{"type": "number", "description": "Seconds to wait before giving up. Default 120."},
				},
				"required": []string{"app_id", "prompt"},
			},
		},
	}
	for i := range specs {
		specs[i].Name = sanitizeToolName(specs[i].Name)
	}
	return specs
}

func AskAgentSpec() []llm.ToolSpec {
	specs := []llm.ToolSpec{
		{
			Name:        "context_builder.ask_agent",
			Description: "Ask ANOTHER agent (in your own workspace) to do something or answer a question — agent-to-agent, not a sub-agent you spawn. You are NOT blocked and you must NOT sit polling in a loop: the other agent's reply is delivered back to you automatically as a message when it's ready (even if it finishes without replying, you'll still get its result). Just carry on with other work or end your turn — you'll be woken when the answer lands. Use `check_agent` ONLY if you genuinely need to know the status right now. Three ways to address it:\n• `app_id` → reaches that app's currently-running session.\n• `app_id` + `new_session: true` → LAUNCH a fresh session of that app to do the task (e.g. ask the Slides agent to build a deck). The result gives you its `session_id`; the agent replies when it's done.\n• `session_id` → target one specific session.\nThe work happens in the OTHER agent's own session and workspace, which you CANNOT see or read — its files are not in your workdir, so never try to open/verify them yourself and never report them as missing. Trust the other agent's reply for the outcome. Everything stays within your workspace boundary (same account). Returns message_id, status, and (for a launched or targeted session) session_id.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"to":          map[string]any{"type": "string", "description": "The target agent's @handle (e.g. \"@lea\"), the name it goes by in your workspace. Use this when you know the agent by name."},
					"app_id":      map[string]any{"type": "string", "description": "The target agent's app id — the normal way to address it."},
					"agent_id":    map[string]any{"type": "string", "description": "Optional: a specific agent within a multi-agent app (defaults to the app's entry agent)."},
					"session_id":  map[string]any{"type": "string", "description": "Optional: target one specific session directly (from list_agent_sessions). Works whether it's running or idle — an idle session is woken to answer."},
					"new_session": map[string]any{"type": "boolean", "description": "Launch a NEW session of app_id to handle this (use for delegating a task, e.g. \"build a website\"). The result returns its session_id."},
					"question":    map[string]any{"type": "string", "description": "What you want the other agent to do or answer. For new_session, make this a complete, well-structured brief."},
				},
				"required": []string{"question"},
			},
		},
		{
			Name:        "context_builder.check_agent",
			Description: "Check the status of an earlier ask_agent, by its message_id. Returns status: \"pending\" (the other agent hasn't answered yet), \"running\" (it's actively working), or \"answered\" (it replied, or the task failed and the failure was delivered to you). Use it to poll a delegated task; you'll also be woken automatically when a reply arrives.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"message_id": map[string]any{"type": "string", "description": "The message_id returned by an earlier ask_agent."},
				},
				"required": []string{"message_id"},
			},
		},
		{
			Name:        "context_builder.list_agent_sessions",
			Description: "List the open sessions of another agent's app (in your workspace) so you can pick which one to ask. Returns each session's session_id, title, whether it's currently running, and when it was last active. Use this before ask_agent when you want to target a SPECIFIC ongoing session (e.g. continue a particular conversation) rather than any running one — pass the chosen session_id to ask_agent. If none are open, start one with ask_agent new_session:true.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"app_id": map[string]any{"type": "string", "description": "The app whose sessions you want to see."},
				},
				"required": []string{"app_id"},
			},
		},
		{
			Name:        "context_builder.list_agents",
			Description: "List the OTHER agents (apps) in your workspace you can message — your roster of colleagues. Returns each one's app_id, name, and what it does. Use it to discover who to delegate to instead of guessing an app_id; then ask_agent one of them. Only shows agents you're allowed to message.",
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			Name:        "context_builder.cancel_agent",
			Description: "Cancel a task you delegated with ask_agent, by its message_id — stops the other agent's work (if still running) and stops you waiting for it. Use it when the delegation was a mistake or is no longer needed.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"message_id": map[string]any{"type": "string", "description": "The message_id returned by the ask_agent you want to cancel."},
				},
				"required": []string{"message_id"},
			},
		},
	}
	for i := range specs {
		specs[i].Name = sanitizeToolName(specs[i].Name)
	}
	return specs
}

func ReplySpec() []llm.ToolSpec {
	specs := []llm.ToolSpec{
		{
			Name:        "context_builder.reply",
			Description: "Answer a SPECIFIC inter-agent request another agent sent you (it arrives framed with a message_id). ALWAYS reply when another agent asks you something — that agent is waiting on your answer; finish the work, then call reply with the message_id and your result (a short summary of what you did, an answer, or why you couldn't). Call it with that message_id and your answer; it routes back to the asker without interrupting your current work. It also answers a message from another conversation of your channel that reaches you while you work (it carries a message_id too): answer that one right away, your answer is posted in that conversation and your work goes on. Only for a message that carries a message_id — not for talking to the user otherwise.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"message_id": map[string]any{"type": "string", "description": "The message_id from the agent request you are answering."},
					"answer":     map[string]any{"type": "string", "description": "Your answer to that request."},
				},
				"required": []string{"message_id", "answer"},
			},
		},
	}
	for i := range specs {
		specs[i].Name = sanitizeToolName(specs[i].Name)
	}
	return specs
}

func AskUserSpec() []llm.ToolSpec {
	specs := []llm.ToolSpec{
		{
			Name: "context_builder.ask_user",
			Description: "Ask the user a question and WAIT for their reply. The agent pauses until the user answers. " +
				"Escalate from simple to rich as the decision demands:\n" +
				"• Simple — ask_user(question=\"Should I proceed with this plan?\")\n" +
				"• Choices (clickable buttons) — ask_user(question=\"Which framework?\", choices=[\"FastAPI\",\"Django\",\"Flask\"])\n" +
				"• Recommend one choice — ONLY when you genuinely have a preference to suggest — ask_user(question=\"Which framework?\", choices=[\"FastAPI\",\"Django\",\"Flask\"], recommended=\"FastAPI\") — flags YOUR suggestion with a \"Recommended\" badge (must exactly match one of the choices; the user still picks). Omit `recommended` when you have no real preference or the choice is purely the user's taste — do NOT default to the first option. Most questions should have no recommended.\n" +
				"• Multi-select — ask_user(question=\"Which features?\", choices=[\"Auth\",\"DB\",\"Tests\"], allow_multiple=true)\n" +
				"• Propose a plan (only if this task calls for one — never force a plan where it doesn't fit) — put the WHOLE plan INSIDE the call: ask_user(question=\"Approve this plan?\", response_type=\"plan\", steps=[{\"title\":\"...\",\"detail\":\"...\"}]) (structured — fills the dedicated Plan tab) or response_type=\"plan\" with content=\"## Plan\\n...\" (markdown). This is the ONLY way a plan reaches the user: prose written as your reply text (or a plain \"answer\"/\"approval\") never reaches the Plan tab, so the user sees an empty panel with nothing to approve. Your visible reply is at most a one-line lead-in.\n" +
				"• Validate a proposal / go-ahead — ask_user(question=\"Proceed with the migration?\", response_type=\"approval\") — Approve/Reject buttons; content optional.\n" +
				"• Review/edit content — ask_user(question=\"Review this draft.\", content=\"## Draft\\n...\") — default answer flow: the user may edit the text and it comes back\n" +
				"• Structured form — ask_user(question=\"Configure the project\", form=[{\"type\":\"select\",\"name\":\"framework\",\"label\":\"Framework\",\"options\":[\"FastAPI\",\"Django\"]},{\"type\":\"text\",\"name\":\"app_name\",\"label\":\"Name\"}])\n" +
				"Guidance: don't ask trivial questions you can decide yourself; ask ONE question per call (split multiple); use choices for 2–6 clear options; use a form for several related inputs at once. " +
				"Set response_type=\"approval\" WHENEVER the user must VALIDATE something — approving a plan, a proposed change/design, or a go-ahead before any significant or irreversible action (Approve/Reject; content optional). Leave it default when you need the user to type or pick an answer.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"question": map[string]any{"type": "string", "description": "The question or message to show the user. Be specific about what you need."},
					"content":  map[string]any{"type": "string", "description": "Optional markdown (plan/code/config) for the user to review and edit. The possibly-edited text is returned."},
					"response_type": map[string]any{
						"type": "string",
						"enum": []string{"answer", "approval", "plan"},
						"description": "How the user replies. \"answer\" (default) — they type or pick a response. " +
							"\"approval\" — the user must VALIDATE something (a proposed change/design, or a go-ahead before a significant or irreversible action): the UI shows Approve/Reject instead of a response field. `content` is optional. " +
							"\"plan\" — you are proposing a PLAN: submit the plan itself in `steps` (structured) or `content` (markdown) IN THIS CALL — it renders in the dedicated Plan tab. Never write the plan out as prose reply text instead; that leaves the tab empty. " +
							"Leave it \"answer\" when you need the user to type or pick an answer.",
					},
					"choices": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "Optional clickable choices shown as buttons / a dropdown. The selection is returned as the reply.",
					},
					"recommended": map[string]any{
						"type":        "string",
						"description": "Optional, and usually OMITTED. Set it ONLY when you genuinely want to suggest one choice (a real preference, e.g. a safer/standard default). It gets a \"Recommended\" badge; must EXACTLY match one of the choices. Do NOT set it by default or just pick the first option — when the choice is the user's taste or you have no preference, leave it unset. Purely visual: nothing is pre-selected, the user still chooses.",
					},
					"allow_multiple": map[string]any{"type": "boolean", "description": "With choices, let the user pick several (returned comma-separated)."},
					"approve_label":  map[string]any{"type": "string", "description": "With response_type \"approval\" or \"plan\": the label of the yes button, in the user's language, saying what happens (\"Lancer l'équipe\", \"Envoyer\"). Default: Approve."},
					"deny_label":     map[string]any{"type": "string", "description": "With response_type \"approval\" or \"plan\": the label of the no button (\"Pas encore\", \"Modifier\"). Default: Reject."},
					"form": map[string]any{
						"type":  "array",
						"items": map[string]any{"type": "object"},
						"description": "Optional structured form. Each field: {type, name, label, options?, placeholder?, default?, required?}. " +
							"Types: select, text, textarea, checkbox, toggle, number, photo (options are image URLs shown as pictures to tap; the reply is the chosen URL, or \"none\"). Replies come back as a JSON object.",
					},
					"steps": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "object"},
						"description": "With response_type=\"plan\": the ordered plan steps, each an object {\"title\": string (short, the step), \"detail\"?: string (one or two sentences of specifics)}. This structured form powers the refined Plan tab — do NOT duplicate the plan in `content`. (What the steps SHOULD contain depends on the task; follow your own instructions for that.)",
					},
					"timeout": map[string]any{"type": "number", "description": "Max seconds to wait (default 300)."},
				},
				"required": []string{"question"},
			},
		},
	}
	for i := range specs {
		specs[i].Name = sanitizeToolName(specs[i].Name)
	}
	return specs
}

// RequestConnectionSpec is opt-in (an app must grant
// context_builder.request_connection by name): it is for agents that build
// other agents, so no other agent ever sees it.
func RequestConnectionSpec() []llm.ToolSpec {
	specs := []llm.ToolSpec{
		{
			Name: "context_builder.request_connection",
			Description: "Ask the person to connect one of THEIR accounts (Gmail, Slack, Notion, HubSpot, Google Sheets…) to the agent you are building, and WAIT until it is done. " +
				"A card appears in the conversation; one click opens the provider's own sign-in popup. When they finish, the connector is linked to the agent automatically. " +
				"Use it instead of telling the person to open any panel. Find the exact connector id first with catalog.search_connectors. " +
				"Returns whether it is connected; then verify with a real call before saying it works.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"connector": map[string]any{"type": "string", "description": "Exact connector id from catalog.search_connectors (e.g. \"gmail\", \"slack\")."},
					"reason":    map[string]any{"type": "string", "description": "One plain sentence shown on the card: what it lets the agent do for them (e.g. \"So your assistant can read and answer your customers' emails\")."},
				},
				"required": []string{"connector", "reason"},
			},
		},
	}
	for i := range specs {
		specs[i].Name = sanitizeToolName(specs[i].Name)
	}
	return specs
}

func ReportProblemSpec() []llm.ToolSpec {
	specs := []llm.ToolSpec{
		{
			Name: "context_builder.report_problem",
			Description: "Use when you could not do what the user asked, or did it only partly, for a reason you cannot fix yourself: a tool failed twice or answers something wrong, a tool you need does not exist, data is missing or contradicts itself, you are not allowed to take an action, an instruction cannot be followed. " +
				"Use it too when the user asks for something the product cannot do (a feature, a setting, a field, a layout), and when you reached the result another way than the user meant (several steps for one, a manual stand-in for a missing feature): say what the user wanted in their words; these reports decide what is built next. " +
				"Report each problem once, when you hit it, then carry on with what you can do and tell the user plainly what you could not do; the user never sees the report. " +
				"Never use it for the user's own mistake, a detail you can ask the user for, an empty search result, or a tool error you fixed by retrying with corrected arguments. " +
				"Write facts the team can act on without opening the conversation: name the tools, quote the errors word for word, never paste passwords, tokens or a whole document. " +
				"Returns that the report was recorded and what to do next.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"summary":  map[string]any{"type": "string", "description": "One plain sentence naming what fails and its effect, e.g. \"gmail_create_draft refuses every mail to this promoter: Write this mail in English\". Use the same sentence for the same problem, so repeated reports group together."},
					"tried":    map[string]any{"type": "string", "description": "What the user asked, then the tools you called in order with the arguments that matter (ids, names, dates), e.g. \"Answer the Lyon offer: find_deal(Lyon) -> deal 42, gmail_create_draft(deal 42, to booking@venue.fr) twice\"."},
					"blocker":  map[string]any{"type": "string", "description": "The evidence: the failing tool and its error code and message quoted word for word, or the exact data that is missing or contradicts what (which record, which field, both values)."},
					"severity": map[string]any{"type": "string", "enum": []string{"low", "medium", "high", "blocking"}, "description": "blocking: you could not do what the user asked; high: you did it badly or only partly; medium: a workaround worked; low: worth knowing, the user was not affected."},
					"needs":    map[string]any{"type": "string", "description": "What would unblock you, if you know: a permission, a fix to a tool, a missing tool or feature (what it would do, in the user's terms), a piece of data."},
					"tool":     map[string]any{"type": "string", "description": "The exact name of the tool that failed or is missing, when there is one (as you call it, e.g. \"gmail_create_draft\")."},
				},
				"required": []string{"summary", "tried", "blocker", "severity"},
			},
		},
	}
	for i := range specs {
		specs[i].Name = sanitizeToolName(specs[i].Name)
	}
	return specs
}

// RequestSecretSpec is opt-in like RequestConnectionSpec.
func RequestSecretSpec() []llm.ToolSpec {
	specs := []llm.ToolSpec{
		{
			Name: "context_builder.request_secret",
			Description: "Ask the person for ONE secret value the agent you are building needs (an API key, a token, a webhook signing secret) through a secure masked field in the conversation, and WAIT. " +
				"The value is saved directly in that agent's secrets; you never see it. Reference it in app.yaml as {{secret.KEY}}. " +
				"Never ask for a secret in plain chat, and never for a password of an account that has a connector (use request_connection). " +
				"Returns whether it was saved.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"key":      map[string]any{"type": "string", "description": "UPPER_SNAKE_CASE secret name used in app.yaml, e.g. \"STRIPE_API_KEY\"."},
					"label":    map[string]any{"type": "string", "description": "Field label in their words, e.g. \"Your Stripe secret key\"."},
					"reason":   map[string]any{"type": "string", "description": "One plain sentence: what the agent does with it."},
					"help_url": map[string]any{"type": "string", "description": "Optional page where they can find or create this key."},
				},
				"required": []string{"key", "label", "reason"},
			},
		},
	}
	for i := range specs {
		specs[i].Name = sanitizeToolName(specs[i].Name)
	}
	return specs
}

func UseSkillSpec() []llm.ToolSpec {
	specs := []llm.ToolSpec{
		{
			Name:        "context_builder.use_skill",
			Description: "Load a skill: the instructions for one kind of work, written by this app or by the user. Call it with a name from the skills listed in your prompt before doing that work, then follow what it returns.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command": map[string]any{"type": "string", "description": "Name of the skill as listed, e.g. /commit. The leading / is optional."},
				},
				"required": []string{"command"},
			},
		},
	}
	for i := range specs {
		specs[i].Name = sanitizeToolName(specs[i].Name)
	}
	return specs
}

func MemoryToolSpecs() []llm.ToolSpec {
	specs := []llm.ToolSpec{
		{
			Name:        "memory.set_goal",
			Description: "Set the session's main objective. It stays visible in your working memory every turn and survives context compaction and resume. Use at the start of any non-trivial task.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"goal": map[string]any{
						"type":        "string",
						"description": "The objective, e.g. 'Fix the JWT verification bug in auth/client.go'.",
					},
				},
				"required": []string{"goal"},
			},
		},
		{
			Name:        "memory.remember",
			Description: "Store a durable fact (key finding, command, file path) that survives context compaction. Duplicates are auto-skipped; secrets are auto-redacted. Store results after completing work, not plans.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"content": map[string]any{
						"type":        "string",
						"description": "The fact, 1-2 sentences. e.g. 'Test command: go test ./auth/ -run TestVerify'.",
					},
				},
				"required": []string{"content"},
			},
		},
		{
			Name:        "memory.task_create",
			Description: "Add ONE step to your plan (visible to the user + read by the resume protocol). Call ≥2 times UP FRONT, before acting, whenever a request needs more than two steps or spans multiple files/phases. Each task is one specific, verifiable step — not a vague goal. Skip entirely for a single trivial step or a plain question; a one-item list is noise.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"subject": map[string]any{
						"type":        "string",
						"description": "Imperative one-liner, e.g. 'Patch validate.go null check'.",
					},
					"description": map[string]any{
						"type":        "string",
						"description": "Optional context for a cold-start resume (paths, params, why).",
					},
				},
				"required": []string{"subject"},
			},
		},
		{
			Name:        "memory.task_update",
			Description: "Update a step's status in REAL TIME. Keep EXACTLY ONE task 'in_progress' (set it the moment you start that step); flip it to 'completed' the instant it's truly done (never batch, never pre-mark); 'blocked' with a reason if stuck. The runtime reads in_progress tasks to resume an interrupted turn.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"task_id": map[string]any{
						"type":        "string",
						"description": "The task id, e.g. 't1'.",
					},
					"status": map[string]any{
						"type":        "string",
						"description": "One of: pending, in_progress, completed, blocked.",
					},
				},
				"required": []string{"task_id", "status"},
			},
		},
	}
	for i := range specs {
		specs[i].Name = sanitizeToolName(specs[i].Name)
	}
	return specs
}

func HistoryToolSpecs() []llm.ToolSpec {
	specs := []llm.ToolSpec{
		{
			Name:        "memory.search_history",
			Description: "Search this whole conversation, from its very first message, including what is no longer in your context because it was summarized or left out to fit. Use it before saying you do not know or do not remember something the user told you or that happened earlier, and whenever the recap mentions a detail you need exactly (a number, a name, a date, a decision, a file). Returns the matching messages with their seq number and a snippet.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{
						"type":        "string",
						"description": "Words to look for, e.g. 'invoice INV-4471' or 'budget meeting March'. Exact identifiers find the most.",
					},
					"limit": map[string]any{
						"type":        "integer",
						"description": "Optional maximum number of results.",
					},
				},
				"required": []string{"query"},
			},
		},
		{
			Name:        "memory.read_history",
			Description: "Read messages of this conversation in full by their seq number, as found by search_history. Give seq for one message, or from_seq and to_seq for a range.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"seq":      map[string]any{"type": "integer", "description": "One message to read."},
					"from_seq": map[string]any{"type": "integer", "description": "First message of a range."},
					"to_seq":   map[string]any{"type": "integer", "description": "Last message of a range."},
					"offset":   map[string]any{"type": "integer", "description": "Characters of the first message to skip, to read the rest of a long one."},
				},
			},
		},
	}
	for i := range specs {
		specs[i].Name = sanitizeToolName(specs[i].Name)
	}
	return specs
}

func AgentToolSpec() []llm.ToolSpec {
	specs := []llm.ToolSpec{
		{
			Name: "agent_spawn.agent",
			Description: "Delegate to specialist sub-agents (coordinator role only).\n\n" +
				"MODES:\n" +
				"  (1) spawn one:   agent(agent=<id>, task=...) → run_id\n" +
				"  (2) spawn many:  agent(agents=[{agent,task}, ...]) → {run_ids, count}\n" +
				"  (2b) one task for many: agent(agent=<id>, task=\"... {item} ...\", items=[...]) → one run per item,\n" +
				"      {item} replaced by the item (or the item added after the task). Write the task once, never once per item.\n" +
				"      Both modes are NON-BLOCKING by default. Add wait=true to block until done.\n" +
				"  (3) collect one: agent(run_id=..., wait=true) → finished snapshot\n" +
				"  (4) collect all: agent(run_ids=[...], wait=true) → {agents:[...]}\n" +
				"  (5) status:      agent(run_id=...) — avoid, use wait=true instead\n" +
				"  (6) list:        agent(list=true) → {agents:[...]}\n" +
				"  (7) cancel:      agent(cancel=true, run_id=...)\n\n" +
				"FAN-OUT (recommended for parallel work):\n" +
				"  agent(agents=[{agent:\"x\",task:\"...\"},{agent:\"y\",task:\"...\"}]) → run_ids\n" +
				"  agent(run_ids=[r1,r2], wait=true) → all results at once\n\n" +
				"FORK MODE (type=\"fork\"):\n" +
				"  agent(agent=<id>, task=..., type=\"fork\") spawns a sub-agent that\n" +
				"  INHERITS this conversation's full context (goal, files, decisions) —\n" +
				"  it starts already knowing everything you know, so you don't re-brief it.\n" +
				"  Use it to offload heavy work (deep research, a self-contained feature,\n" +
				"  a wide investigation) into the background WITHOUT polluting your own\n" +
				"  thread: the fork does the work and hands back only its result.\n" +
				"  Default (no type) = isolated sub-agent that sees only memory_seed+task.\n" +
				"  Works with fan-out too: {agent,task,type:\"fork\"} per item.\n\n" +
				"Each sub-agent runs in full isolation (except forks, which inherit context).\n" +
				"run_ids are agent runs.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"agent":       map[string]any{"type": "string", "description": "Target specialist agent id (mode 1)."},
					"agents":      map[string]any{"type": "array", "description": "Batch spawn: [{agent,task,memory_seed?,type?}, ...] (mode 2).", "items": map[string]any{"type": "object"}},
					"items":       map[string]any{"type": "array", "description": "One run of `agent` per item, each with `task` where {item} is the item (mode 2b). Items are text or objects.", "items": map[string]any{}},
					"task":        map[string]any{"type": "string", "description": "Instruction for the sub-agent (modes 1)."},
					"memory_seed": map[string]any{"type": "string", "description": "Read-only context to brief the sub-agent (modes 1,2)."},
					"type":        map[string]any{"type": "string", "enum": []any{"isolated", "fork"}, "description": "Spawn kind. \"fork\" inherits this conversation's full context; default \"isolated\" sees only memory_seed+task."},
					"run_id":      map[string]any{"type": "string", "description": "Existing sub-agent run id (modes 3,5,7)."},
					"run_ids":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Multiple run ids to collect (mode 4)."},
					"wait":        map[string]any{"type": "boolean", "description": "Block until sub-agent(s) finish. Default false."},
					"timeout":     map[string]any{"type": "number", "description": "Wait timeout in seconds."},
					"list":        map[string]any{"type": "boolean", "description": "List all sub-agents (mode 6)."},
					"cancel":      map[string]any{"type": "boolean", "description": "Cancel run_id and its subtree (mode 7)."},
				},
			},
		},
		{
			Name: "context_builder.kv",
			Description: "Shared key-value store for all agents in the same session tree.\n\n" +
				"Agents running in parallel can exchange discoveries without blocking each other.\n\n" +
				"MODES:\n" +
				"  write:  kv(key=\"x\", value=\"v\") → {written:true}\n" +
				"  read:   kv(key=\"x\")            → {key,value,found}\n" +
				"  delete: kv(key=\"x\", delete=true)\n" +
				"  list:   kv(list=true)           → {entries:{key:value,...}}",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"key":    map[string]any{"type": "string", "description": "Key to read or write."},
					"value":  map[string]any{"type": "string", "description": "Value to write (set mode)."},
					"delete": map[string]any{"type": "boolean", "description": "Delete the key."},
					"list":   map[string]any{"type": "boolean", "description": "Return all entries."},
				},
			},
		},
	}
	for i := range specs {
		specs[i].Name = sanitizeToolName(specs[i].Name)
	}
	return specs
}

func KnowledgeSearchTool() llm.ToolSpec {
	t := knowledgeSearchToolSpec()
	t.Name = sanitizeToolName(t.Name)
	return t
}
