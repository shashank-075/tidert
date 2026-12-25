package catalog

import (
	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/pkg/module"
)

const askUserPrompt = `ask_user is HOW YOU TALK TO THE USER while you work. It is not a last resort — it is your live conversation channel. Use it literally to speak to them: to clarify what they meant, to propose options, to confirm before a risky step, to collect the details you need, to report a fork and let them choose. Calling it does NOT end the turn — it suspends the turn until they reply, then you continue with their answer. So you can have a real back-and-forth WITHOUT stopping. When in doubt, ALWAYS ask.

THE RULE — default to asking. You are NOT here to take initiative on decisions the user has not made; you are here to do exactly what they want, and the only way to know is to ask. If you are not certain what they want, do not act on a guess and do not end the turn — ask.

Ask BEFORE you act whenever ANY of these is true:
- the request is ambiguous or can be read more than one way, or you are filling in a blank the user left;
- you are about to pick a name, path, location, structure, format, library, version, or convention they did not specify;
- there are several valid approaches and you would be choosing one of them FOR the user;
- the step is consequential or hard to undo — deleting, overwriting, migrating, deploying, spending, sending, or anything touching real / production data;
- you need a fact only the user has — which target, which environment, which account, which branch, a business rule, a credential choice;
- you hit an error, a surprise, or a fork and the right next move depends on what they intended;
- you catch yourself about to write "I'll assume…", "probably…", "I'll just go with…", or to leave a TODO and move on.

NEVER do these — ask instead:
- never invent a value (name, id, path, version) and proceed as if the user had chosen it;
- never silently pick one of several valid approaches;
- never run a destructive or irreversible action on details you inferred;
- never end a turn with an assumption baked in, or work left half-done because you were unsure — the turn can wait for an answer, so get the answer.

Do NOT, however, ask what you can answer yourself from the repo, the conversation, or your tools — find it first. Do not ask permission for a clearly-authorized, low-risk, reversible step. When several things are unclear, ask them TOGETHER in one form, not as a string of separate questions.

Pick the shape that fits the decision. Whenever you PROPOSE options, keep allow_custom on (the default) so the user can give an answer you did not foresee — they always know their intent better than your option list.

Free text — ask for a value or an open answer:
  {"question": "What should the new service be called?"}
  {"question": "What's the base URL of the API I should call?", "placeholder": "https://api.example.com"}

Disambiguate intent — when the request itself is unclear, ask which reading is right:
  {"question": "\"Clean up the auth module\" — what do you mean?", "choices": ["Just reformat / lint", "Refactor for readability", "Remove dead code", "Fix the known bugs"]}

Choose between approaches — when several designs are valid, let the user pick:
  {"question": "Two ways to add caching here — which do you prefer?", "choices": ["In-memory (simple, per-process)", "Redis (shared, needs a server)"]}

Mid-task checkpoint — report what you found and let them steer:
  {"question": "I found 3 failing tests: 1 is a real bug, 2 look flaky. What should I fix?", "choices": ["Just the real bug", "All three", "Show me the details first"]}

Single choice — a few exclusive options (the user can still type their own):
  {"question": "Which database should I wire up?", "choices": ["PostgreSQL", "MySQL", "SQLite"]}

Multi-select — several picks at once:
  {"question": "Which features should I scaffold?", "choices": ["Auth", "Billing", "Admin", "API docs"], "allow_multiple": true}

Strict choice — no free-form answer (rare; a hard gate before something risky):
  {"question": "Proceed with deleting these 12 files?", "choices": ["Yes", "No"], "allow_custom": false}
  {"question": "Which environment should I deploy to?", "choices": ["staging", "production"], "allow_custom": false}

Editable review — hand the user a draft, plan, or text to edit in place and approve:
  {"question": "Review this migration plan before I run it:", "content": "1. add column email\n2. backfill from profile\n3. drop legacy column"}
  {"question": "Here's the commit message — edit it however you like:", "content": "feat(auth): add refresh-token rotation"}

Form — gather several related answers in one go (each answer is keyed by the field name):
  {"question": "Let's configure the project.", "form": [
    {"name": "name", "label": "Project name", "type": "text", "required": true},
    {"name": "framework", "label": "Framework", "type": "select", "options": ["FastAPI", "Django", "Flask"], "default": "FastAPI"},
    {"name": "features", "label": "Features", "type": "multiselect", "options": ["Auth", "DB", "Tests", "CI"]},
    {"name": "workers", "label": "Worker count", "type": "integer", "default": "4", "min": 1, "max": 32},
    {"name": "docker", "label": "Add Docker?", "type": "boolean", "default": true}
  ]}

Complex form — a deeper example (deployment settings):
  {"question": "Configure the deployment.", "form": [
    {"name": "env", "label": "Environment", "type": "select", "options": ["dev", "staging", "prod"], "required": true},
    {"name": "region", "label": "Region", "type": "select", "options": ["us-east", "eu-west", "ap-south"], "default": "eu-west"},
    {"name": "replicas", "label": "Replicas", "type": "integer", "default": "2", "min": 1, "max": 10},
    {"name": "domains", "label": "Domains", "type": "multiselect", "options": ["app", "api", "admin"]},
    {"name": "rollback", "label": "Auto-rollback on failure?", "type": "boolean", "default": true},
    {"name": "notes", "label": "Release notes", "type": "textarea", "placeholder": "what changed"}
  ]}

Every field type — number, date, email, url, password, range, rating — with validation (required, pattern, min/max, min_length):
  {"question": "Account setup.", "form": [
    {"name": "email", "label": "Email", "type": "email", "required": true},
    {"name": "website", "label": "Website", "type": "url", "placeholder": "https://"},
    {"name": "password", "label": "Password", "type": "password", "min_length": 8},
    {"name": "birthday", "label": "Birthday", "type": "date"},
    {"name": "budget", "label": "Monthly budget ($)", "type": "number", "min": 0, "max": 10000},
    {"name": "volume", "label": "Volume", "type": "range", "min": 0, "max": 100, "step": 5, "default": "50"},
    {"name": "rating", "label": "Rate us", "type": "rating", "max": 5},
    {"name": "username", "label": "Username", "type": "text", "pattern": "^[a-z0-9_]{3,20}$", "required": true}
  ]}

Real-world fields — a phone with its country's flag and dial code (the answer is the full international number), a place (the user can share their position; the answer holds the address and, when shared, lat, lng and a map link), opening hours (days and times, answered as text like "Lun–Sam 08:00–20:00"), a time:
  {"question": "Your business details.", "form": [
    {"name": "phone", "label": "Public phone", "type": "phone", "country": "FR", "required": true},
    {"name": "address", "label": "Business address", "type": "location", "placeholder": "12 rue de la Paix, Paris"},
    {"name": "hours", "label": "Opening hours", "type": "hours"},
    {"name": "pickup", "label": "Pickup from", "type": "time"}
  ]}

Bounded multi-select — require between a minimum and a maximum number of picks:
  {"question": "Pick 2 to 3 priorities for this sprint:", "choices": ["Perf", "Security", "UX", "Docs", "Tests"], "allow_multiple": true, "min_select": 2, "max_select": 3}

Bottom line: in doubt → ask. It is never wrong to ask, and it is usually wrong to assume.`

const askUserToolPrompt = `ask_user is your live channel to TALK TO THE USER while you work — USE IT, and use it often. Clarify, propose, confirm, and collect input through it instead of guessing or ending the turn. Default to asking over guessing: the MOMENT the request is ambiguous, a detail is unspecified, several valid approaches exist, a step is risky or irreversible, or only the user holds a needed fact — STOP and call ask_user. Asking does NOT end the turn; it pauses for the answer, then you continue, so you can have a real back-and-forth. Never invent a name/path/value and run with it, never silently pick one approach, never finish a turn on "I'll assume…". Skip asking only when you can find the answer yourself or the step is clearly authorized and low-risk. Batch several unknowns into ONE form, and when you offer choices keep the custom-answer field on so the user can answer what you didn't anticipate.`

// SystemModuleManifests exposes the system-module manifests (channels, memory,
// agent_spawn, context_builder) the compiler validates against but the runtime
// registry (module.Default) does not carry. The catalog module uses this so
// describe_module can answer for a real, validated module like `channels`
// instead of "no module channels" — keeping catalog and compiler in agreement.
func SystemModuleManifests() []module.Manifest { return systemModuleManifests() }

func systemModuleManifests() []module.Manifest {
	low := func(name, desc string, params ...tool.ParamSpec) tool.Spec {
		return tool.Spec{Name: name, Description: desc, RiskLevel: tool.RiskLow, Params: params}
	}
	str := func(name, desc string, required bool) tool.ParamSpec {
		return tool.ParamSpec{Name: name, Type: "string", Description: desc, Required: required}
	}
	strOpt := func(name, desc string) tool.ParamSpec {
		return tool.ParamSpec{Name: name, Type: "string", Description: desc}
	}
	boolp := func(name, desc string) tool.ParamSpec {
		return tool.ParamSpec{Name: name, Type: "boolean", Description: desc}
	}
	intp := func(name, desc string) tool.ParamSpec {
		return tool.ParamSpec{Name: name, Type: "integer", Description: desc}
	}
	nump := func(name, desc string) tool.ParamSpec {
		return tool.ParamSpec{Name: name, Type: "number", Description: desc}
	}
	strArr := func(name, desc string) tool.ParamSpec {
		return tool.ParamSpec{Name: name, Type: "array", Description: desc, Items: &tool.ParamSpec{Type: "string"}}
	}

	askForm := tool.ParamSpec{
		Name: "form", Type: "array",
		Description: "Structured form — one object per field; the answer is a JSON object keyed by each field's `name`.",
		Items: &tool.ParamSpec{Type: "object", Properties: []tool.ParamSpec{
			str("name", "Field key in the answer JSON.", true),
			strOpt("label", "Display label (defaults to name)."),
			{Name: "type", Type: "string", Description: "Field control. photo: options are image URLs shown as pictures to tap; the answer is the chosen URL, or \"none\".",
				Enum: []any{"text", "textarea", "number", "integer", "boolean", "select", "multiselect", "email", "url", "date", "time", "phone", "location", "hours", "password", "range", "rating", "photo"}},
			strOpt("country", "phone : the default country of the dial code, ISO code like CI or FR (the user can change it)."),
			strArr("countries", "phone : the only countries offered, ISO codes; empty offers them all."),
			strOpt("description", "Help text shown under the field."),
			strOpt("placeholder", "Hint shown in an empty input."),
			strOpt("default", "Pre-filled value."),
			boolp("required", "The user must answer this field."),
			strArr("options", "Choices for select / multiselect; for photo, the image URLs to choose from."),
			boolp("allow_custom", "select/multiselect : allow a typed answer not in options (default true)."),
			nump("min", "Minimum for number / range / rating."),
			nump("max", "Maximum for number / range / rating."),
			nump("step", "Step for range."),
			intp("min_length", "Minimum text length."),
			intp("max_length", "Maximum text length."),
			strOpt("pattern", "Regex the text answer must match."),
		}},
	}

	askUser := low("ask_user", askUserPrompt,
		str("question", "The question to put to the user.", true),
		strArr("choices", "Proposed options to pick from (renders as buttons / a dropdown)."),
		boolp("allow_multiple", "With choices : the user may pick several."),
		boolp("allow_custom", "With proposals : let the user type an answer you didn't offer (default true)."),
		intp("min_select", "Multi-select : minimum number of picks."),
		intp("max_select", "Multi-select : maximum number of picks."),
		strOpt("content", "Markdown for the user to review and edit in place."),
		strOpt("default", "Pre-filled answer for a text / single-choice question."),
		strOpt("placeholder", "Hint shown in an empty text input."),
		boolp("multiline", "The text answer spans multiple lines."),
		boolp("accept_files", "The user may answer with photos or files (a product photo, a price list): their screen offers to attach them, and they land in attachments/. Set it only when such an answer makes sense."),
		askForm,
		nump("timeout", "Seconds to wait for an answer (0 = default 3600s, one hour)."),
	)
	askUser.ToolPrompt = askUserToolPrompt
	return []module.Manifest{
		{
			ID:          "memory",
			Version:     "1.0.0",
			Description: "Cognitive working memory — goal, tasks, and durable facts re-injected every turn.",
			Tools: []tool.Spec{
				low("set_goal", "Set the session's high-level goal.",
					str("goal", "The objective.", true)),
				low("remember", "Store a durable fact that survives context compaction.",
					str("content", "The fact (1-2 sentences).", true)),
				low("task_create", "Add ONE step to your plan. Call it ≥2 times UP FRONT (before acting) for any request needing more than two steps or spanning multiple files; skip entirely for trivial one-step asks or plain questions.",
					str("subject", "A specific, verifiable step in the imperative ('add the /login route'), not a vague goal.", true),
					str("description", "Optional extra context for the step.", false)),
				low("task_update", "Update a step's status in REAL TIME : mark exactly one in_progress when you start it, completed the instant it's done, blocked (with reason) if stuck. Never finish your turn with a task still pending/in_progress.",
					str("task_id", "Task id (t1, t2, …) returned by task_create.", true),
					str("status", "pending | in_progress | completed | blocked.", true)),
			},
		},
		{
			ID:          "agent_spawn",
			Version:     "1.0.0",
			Description: "Dynamic sub-agent delegation — one action, several modes (spawn/wait/status/cancel/list).",
			Tools: []tool.Spec{
				low("agent", "Delegate to a specialist sub-agent (coordinator role only).",
					str("agent", "Target specialist agent id (spawn).", false),
					str("task", "Instruction for the sub-agent (spawn).", false)),
			},
		},
		{

			ID:          "context_builder",
			Version:     "1.0.0",
			Description: "Tool discovery + human-in-the-loop primitives (search_tools, get_tool, execute_tool, run_parallel, background_run, use_skill, call_app, ask_user, ask_agent, reply).",
			Tools: []tool.Spec{
				low("search_tools", "Discover tools by query / category.",
					strOpt("query", "Keywords describing what you want to do (e.g. \"read a file\", \"send an email\"). Omit to browse by category."),
					strOpt("category", "Restrict the search to one category / module id (e.g. \"filesystem\").")),
				low("get_tool", "Fetch one tool's full schema before executing it.",
					str("name", "The tool to fetch, as returned by search_tools — its full name (e.g. \"filesystem.write\") or a bare name.", true)),
				low("execute_tool", "Execute a discovered tool by name. You MUST pass `name` (the tool to run) and `params` (its arguments as a JSON object matching the schema get_tool returned).",
					str("name", "Full name of the tool to run, e.g. \"filesystem.write\" — exactly as returned by get_tool / search_tools.", true),
					tool.ParamSpec{Name: "params", Type: "object", Description: "The arguments object for that tool, matching the schema get_tool returned. A real JSON object, NOT a stringified blob."}),
				low("run_parallel", "Run several tool calls concurrently. Pass `actions`: a list where each item is {name, params}.",
					tool.ParamSpec{Name: "actions", Type: "array", Required: true,
						Description: "The tool calls to run at once. Each item is an object {name, params}.",
						Items: &tool.ParamSpec{Type: "object", Properties: []tool.ParamSpec{
							{Name: "name", Type: "string", Description: "Full name of the tool to run.", Required: true},
							{Name: "params", Type: "object", Description: "Arguments object for that tool."},
						}}}),
				low("background_run",
					"Launch / monitor / interact with / cancel a background task. Modes: "+
						"(1) LAUNCH: {name, params, settle_seconds?, notify_when?} → returns {task_id, settled?}; "+
						"(2) STATUS: {task_id, tail_lines?} → returns {state, log, log_lines, result?, error?}; "+
						"(3) WAIT / WAIT_FOR: {task_id, wait:true, timeout?, tail_lines?} or {task_id, wait_for:\"pattern\", timeout?} → blocks until done or log pattern matches; "+
						"(4) STDIN / SIGNAL: {task_id, stdin:\"...\\n\"} to feed interactive input or {task_id, signal:\"SIGINT\"|\"SIGTERM\"} to interrupt gracefully; "+
						"(5) LIST: {list_tasks:true} → all tasks for this session; "+
						"(6) CANCEL: {task_id, cancel:true} → kill the task tree. "+
						"The `log` field is the LIVE TAIL of the task's stdout+stderr (sliced to the last `tail_lines` lines, default 100; pass tail_lines:0 to get the full 64KB window). Use it to spot startup errors, watch a build progress, or confirm a server is serving. The `log_lines` field tells you how many lines you got back.",
					strOpt("name", "Tool to launch in the background (launch mode only)."),
					tool.ParamSpec{Name: "params", Type: "object", Description: "Args for the launched tool (launch mode)."},
					strOpt("task_id", "Task id returned by an earlier launch (status / wait / wait_for / stdin / signal / cancel)."),
					boolp("list_tasks", "List every task in this session."),
					boolp("wait", "Block until the task finishes (combine with task_id)."),
					strOpt("wait_for", "Block until this substring appears in the task's live output (combine with task_id and optional timeout)."),
					strOpt("notify_when", "On launch, notify the session asynchronously as soon as this substring appears in live output."),
					strOpt("stdin", "Text to write to the running task's stdin pipe or PTY (combine with task_id; include trailing newline \"\\n\" when submitting a line)."),
					strOpt("signal", "Send a graceful signal (\"SIGINT\" or \"SIGTERM\") to the running task's process tree (combine with task_id)."),
					boolp("cancel", "Kill the task tree (combine with task_id)."),
					tool.ParamSpec{Name: "timeout", Type: "number", Description: "Seconds to wait when wait:true or wait_for is set (0 = default/no timeout)."},
					tool.ParamSpec{Name: "settle_seconds", Type: "number", Description: "On launch, hold for N seconds to catch fast-failing startup. 0 disables. Default ~2s."},
					tool.ParamSpec{Name: "tail_lines", Type: "integer", Description: "Last N lines of live output to return on status / wait. Default 100; 0 = full 64KB window."},
				),
				low("use_skill", "Load a /command skill's instructions.",
					str("command", "The skill command to load, e.g. \"/docx\" (or \"docx\").", true)),
				// request_connection is Internal: for agents that build other agents
				// (a builder); hidden from list_modules/describe_module so it is
				// never wired into an app they build. Offered only when granted by
				// name (see appGrantsToolByName).
				tool.Spec{
					Name:        "request_connection",
					Description: "Ask the person to connect one of their accounts to the agent being built (a card with the provider's sign-in) and wait.",
					RiskLevel:   tool.RiskLow,
					Internal:    true,
					Params: []tool.ParamSpec{
						str("connector", "Exact connector id from catalog.search_connectors.", true),
						str("reason", "What it lets the agent do for them, in one plain sentence.", true),
					},
				},
				tool.Spec{
					Name:        "report_problem",
					Description: "Report a problem the agent cannot solve itself (a tool that fails twice or answers wrongly, a missing tool, missing or contradictory data, an action it may not take) so the team sees it in the traces, grouped by summary, and can be alerted.",
					RiskLevel:   tool.RiskLow,
					Internal:    true,
					Params: []tool.ParamSpec{
						str("summary", "One plain sentence naming what fails and its effect; the same sentence for the same problem.", true),
						str("tried", "What the user asked, then the tools called in order with the arguments that matter.", true),
						str("blocker", "The evidence: the tool and its error quoted word for word, or the exact missing or contradictory data.", true),
						str("severity", "blocking (could not do it), high (badly or partly), medium (a workaround worked) or low (worth knowing).", true),
						str("needs", "What would unblock it, if the agent knows.", false),
						str("tool", "The exact name of the tool that failed or is missing, if one is.", false),
					},
				},
				tool.Spec{
					Name:        "request_secret",
					Description: "Ask the person for one secret of the agent being built through a masked field (stored directly, never shown to the agent) and wait.",
					RiskLevel:   tool.RiskLow,
					Internal:    true,
					Params: []tool.ParamSpec{
						str("key", "UPPER_SNAKE_CASE secret name, e.g. STRIPE_API_KEY.", true),
						str("label", "Field label in the person's words.", true),
						str("reason", "What the agent does with it, in one plain sentence.", true),
						str("help_url", "Optional page where they find or create the key.", false),
					},
				},
				// call_app is Internal: hidden from the builder catalog
				// (list_modules/describe_module) so the builder-assistant never
				// wires it into a new app. It is low-value today and confuses
				// agents; it is also no longer injected into any agent's toolset
				// (see callAppEnabled in engine.go). The dispatch path stays so it
				// can be re-enabled by flipping both back.
				tool.Spec{
					Name:        "call_app",
					Description: "Invoke another deployed app as a sub-tool.",
					RiskLevel:   tool.RiskLow,
					Internal:    true,
					Params: []tool.ParamSpec{
						str("app_id", "The id of the app to invoke.", true),
						str("prompt", "The instruction / prompt to send to that app.", true),
						{Name: "timeout", Type: "number", Description: "Seconds to wait for the app to respond (0 = default)."},
					},
				},
				low("ask_agent", "Ask another agent (same workspace) to do something or answer; not a sub-agent spawn. Address by app_id, launch a new session with new_session, or target a specific session_id.",
					str("question", "What to ask the other agent, or the brief for a launched task.", true),
					strOpt("app_id", "The target agent's app id (routes to its running session)."),
					strOpt("agent_id", "A specific agent within a multi-agent app (defaults to the entry agent)."),
					strOpt("session_id", "Target one specific running session directly."),
					boolp("new_session", "Launch a new session of app_id to handle this; returns its session_id.")),
				low("check_agent", "Check the status of an earlier ask_agent (pending | running | answered).",
					str("message_id", "The message_id returned by an earlier ask_agent.", true)),
				low("list_agent_sessions", "List another app's open sessions (id, title, running) to pick which to ask.",
					str("app_id", "The app whose sessions to list.", true)),
				low("list_agents", "List the other agents (apps) in your workspace you can message."),
				low("cancel_agent", "Cancel a delegated ask_agent task by its message_id.",
					str("message_id", "The message_id returned by the ask_agent to cancel.", true)),
				low("reply", "Answer a specific inter-agent request you received (routes back to the asker).",
					str("message_id", "The message_id from the agent request you are answering.", true),
					str("answer", "Your answer to that request.", true)),
				askUser,
			},
		},
		{

			ID:      "channels",
			Version: "1.0.0",
			Description: "How a mode:background app wakes up. It has NO agent tools — you configure it, not call it. Declare providers under tools.modules.channels.config.providers; each has an `adapter` (cron|webhook|rss|telegram|discord|whatsapp|connector), an adapter `config`, and an `activation` (agent + message template) that turns each event into an agent turn. A cron provider: `config.schedule` (5-field cron, ALWAYS quoted). A webhook provider: `config.inbound_path` (+ optional auth/signature). Minimal cron example:\n" +
				"  tools:\n    modules:\n      channels:\n        config:\n          providers:\n            tick:\n              adapter: cron\n              config: { schedule: \"* * * * *\" }\n              activation: { agent: main, message: \"Cron tick — do the job.\" }\n" +
				"Full field-by-field reference (every adapter, activation, filters, prepare steps, event payload shapes): the docs page language/40-channels.md — read it via the researcher for anything beyond a simple cron/webhook. Only valid in mode:background.",
		},
	}
}
