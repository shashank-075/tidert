---
id: grammar
title: YAML grammar
---

The formal grammar of the `schema_version: 1` TideRT YAML
language. This page is the **structural** companion to
[App Configuration](02-app-config.md); it lists every block, every
accepted shape, and every type, in canonical form. For per-field
semantics and worked examples, follow the per-block links.

Every field, with what it accepts and what it does, is in the
[app.yaml reference](app-yaml-reference.md).

> **Notation.** The blocks below use a record-style sugar built on
> top of EBNF: `{ ... }` enumerates the *fields* of an object (not
> "repetition" as in strict EBNF), and `[ ... ]` marks a field as
> optional. Lists use `[Item, ...]`. This is intentional · the
> grammar describes YAML records, not a token stream.

## Top level

```ebnf
AppDefinition  ::= {
                     [ schema_version: 1 ],                 # 2 is its former number: accepted with a warning
                     app: AppMeta,
                     [ runtime: RuntimeBlock ],
                     [ agents: [AgentDefinition, ...] ],
                     [ tools: ToolsBlock ],
                     [ security: SecurityBlock ],
                     [ ui: UIBlock ],
                     [ dev: DevBlock ],
                     [ flow: FlowConfig ],
                     [ templates: [TemplateBlock, ...] ],
                     [ requirements: [Requirement, ...] ],
                     [ context: ContextBlock ],
                     [ documents: [DocumentDecl, ...] ],
                     [ docs: DocsBlock ],
                     # Legacy flat-shape aliases (rewritten before validate):
                     [ modules: map ],
                     [ capabilities: CapabilitiesConfig ]
                   }
```

Unknown top-level keys are a compile error. The eight blocks
`app` / `runtime` / `agents` / `tools` / `security` / `ui` /
`dev` / `flow` are the usual surface; `templates`, `requirements`, `context`, `documents`, and `docs` are also
first-class on `AppDefinition` in the Go schema.

`app:` is the only required block. The others default to empty
or to a default-instance model.

## `app:` AppMeta

```ebnf
AppMeta  ::= {
               app_id: string,
               name: string,
               [ version: string ],                   # MAJOR.MINOR.PATCH
               description: string,                   # default ""
               author: string,                        # default ""
               tags: [string, ...],                   # default []
               icon: string,                          # default ""
               color: string,                         # default ""
               category: string,                      # default "general"
               quick_prompts: [QuickPrompt, ...]      # default []
             }
QuickPrompt  ::= { label: string, message: string, [icon: string] }
```

See [App Configuration -> app](02-app-config.md#app) for
field semantics.

## `runtime:` RuntimeBlock

```ebnf
RuntimeBlock ::= {
                   [ mode: ("one_shot" | "conversation"
                            | "background" | "voice") ],     # default "conversation"; "pipeline" is refused
                   [ entry_agent: string ],
                   [ max_turns: int >= 1 ],                   # applied only when runtime.modes is declared
                   [ timeout: float > 0 ],                    # applied only when runtime.modes is declared
                   [ session_mode: ("mono" | "multi") ],      # no effect
                   [ max_sessions_per_user: int >= 0 ],       # default 0 (unlimited)
                   [ session_titles: bool ],                  # default true (one model call titles each conversation)
                   [ max_concurrent_activations: int >= 1 ],  # default 0 (unlimited)
                   [ workdir: string ],                       # default ""
                   [ workdir_mode: ("none" | "required"
                                   | "fixed" | "auto") ],     # default "auto"

                   [ direct_modules: [string, ...] ],         # no effect
                   [ tool_injection: ("direct" | "compact_direct"
                                     | "discovery" | "focused") ], # default: chosen by the runtime
                   [ context: ContextConfig ],                # default-instance
                   [ hooks: [HookConfig, ...] ],              # default []
                   [ middleware: [dict, ...] ],               # default []
                   [ input: InputConfig ],                    # mode=one_shot only
                   [ output: OutputConfig ],                  # mode=one_shot only
                   [ payload_schema: PayloadSchemaConfig ]    # no effect
                 }
ContextConfig ::= {
                    [ max_tokens: int [0, 2_000_000] ],       # default 0 (auto)
                    [ output_reserved: int ],                  # default 4096
                    [ strategy: ("truncate" | "summarize") ],  # default "summarize"
                    [ keep_recent: int ],                      # default 6
                    [ compression_trigger: float [0, 1] ],     # default 0.95
                    [ compaction_target: float ],              # default 0.30
                    [ summary_max_tokens: int ],               # default 2048
                    [ auto_compact: bool ],                    # default true
                    [ summary_brain: AgentBrain ],             # default null
                    [ memory: ("session" | "shared") ]         # default "session"
                  }
```

See [App Configuration -> runtime](02-app-config.md#runtime).

## `agents:` AgentDefinition list

```ebnf
AgentDefinition ::= {
                      id: string,                              # required
                      [ role: string ],                        # default "" (unset); open text - worker/coordinator/specialist/assistant are just the suggested ones. Only the exact value "coordinator" changes behavior.
                      brain: AgentBrain,                       # required
                      [ system_prompt: string ],               # default ""
                      [ plan_first: bool ],                    # default true
                      [ specialty: string ],                   # default ""
                      [ delegate_to: [(string | {id: string, [instructions: string]}), ...] ],  # default []; bare id or {id, instructions} per entry, mixable
                      [ capabilities: [string, ...] ],         # default []  (skill names)
                      [ modules: [(string | dict), ...] ],     # default []  (per-agent restriction)
                      [ pool: AgentPoolConfig ],
                      [ instructions: InstructionsBlock ],
                      [ hooks: [HookConfig, ...] ]
                    }
AgentBrain ::= {
                 [ provider_id: string ],                       # reference mode
                 [ provider: string ],                          # a known provider name, checked - see the app.yaml reference
                 [ model: string ],
                 [ models: [string, ...] ],                     # extra models a live session may switch to
                 [ kind: string ],                               # "image" | "video" for a media-generation brain
                 [ backend: ("openai_compat" | "anthropic"
                            | "github_copilot") ],              # default "openai_compat"
                 [ config: dict ],
                 [ credential: (string | dict) ],
                 [ temperature: float ],
                 [ max_tokens: int ],
                 [ top_p: float ],
                 [ reasoning_effort: string ],                  # provider-specific, e.g. "minimal".."high"
                 [ timeout: float ],
                 [ context: ContextConfig ],
                 [ fallback: AgentBrain ],                      # recursive
                 [ vision: bool ],
                 [ image_detail: ("auto" | "low" | "high") ],   # default "auto"
                 [ max_images_per_turn: int [0, 100] ]          # default: no limit (0)
               }
```

See [Agents](03-agents.md#brain) for backend selection and the
credential vs inline-config tradeoff.

## `tools:` ToolsBlock

```ebnf
ToolsBlock ::= {
                 [ modules: { string -> ModuleBlock } ],
                 [ capabilities: CapabilitiesConfig ]
               }
ModuleBlock ::= {
                  [ config: dict ],                            # default {}
                  [ setup: [SetupStep, ...] ],                 # default []
                  [ constraints: dict ],                       # default {}
                  [ middleware: [dict, ...] ],                 # default []
                  [ credential: (string | dict) ]              # default null
                }
SetupStep ::= { action: string, [ params: dict ] }
CapabilitiesConfig ::= {
                         [ default_policy: ("auto" | "approve" | "block") ],   # default "approve"; no capabilities block at all: every call runs
                         [ max_risk_level: ("low" | "medium" | "high") ],      # default "medium"
                         [ grant: [CapabilityGrant, ...] ],
                         [ approve: [CapabilityGrant, ...] ],
                         [ deny: [CapabilityGrant, ...] ],
                         [ approval_timeout: int [30, 3600] ],                 # default 3600
                         [ approval_on_message: "wait" | "answer" ],           # default wait
                         [ hidden_modules: [string, ...] ],
                         [ hidden_actions: [CapabilityGrant, ...] ],
                         [ visitors: { [ allow: [CapabilityGrant, ...] ], [ functions: [string, ...] ] } ],
                         [ max_data_classification: string ],
                         [ rate_limits: { string: int } ]
                       }
CapabilityGrant ::= { module: string, [ tools: [string, ...] ], [ actions: [string, ...] ], [ reason: string ] }
```

See [App Configuration -> tools](02-app-config.md#tools).

## `security:` SecurityBlock

```ebnf
SecurityBlock ::= {
                    [ credentials_schema: CredentialsSchemaConfig ],
                    [ guard: GuardConfig ]                     # see Guard
                  }
```

Each sub-block is covered in
[Credentials](../reference/runtime/credentials.md)
and [Guard](43-guard.md).

## `ui:` UIBlock

Like every other block, unknown keys are rejected. See
[Client manifest](44-client-manifest.md) for the full list of
sub-blocks (theme, features, workspace, widgets, slash_commands,
quick_prompts, greeting, layout, density, thinking, tool_calls,
composer, visual, activity).

## `dev:` DevBlock

```ebnf
DevBlock ::= {
               [ skills: [SkillEntry, ...] ],                   # default []
               [ variables: { string -> string } ],             # default {}
               [ include: IncludeBlock ]
             }
SkillEntry ::= { command: string, [ description: string ], path: string }
IncludeBlock ::= {
                   [ agents: (string | [string, ...]) ],        # dir path OR list of YAMLs
                   [ hooks:  (string | [string, ...]) ]
                 }
```

See [Skills System](21-skills.md) and [Bundle namespaces](38-bundle-namespaces.md).

## `flow:` FlowConfig

```ebnf
FlowConfig ::= {
                 id: string,                                    # required
                 entry: string,                                 # required
                 [ description: string ],
                 [ max_iterations: int >= 0 ],                  # required > 0 if cyclic
                 nodes: [FlowNode, ...]                         # required, len >= 1
               }
FlowNode  ::= { id: string, type: ("agent" | "tool" | "transform"
                | "parallel" | "approval" | "decision" | "decide"
                | "terminal"), ... }
              # one shape, discriminated by `type`; the fields that
              # apply depend on which type is set
```

See [Flows](07-flows.md) for the per-node-type fields and the
route expression syntax.

## Templates

The compiler resolves `{{...}}` expressions recursively across
every string in the YAML. See [Expressions -> Namespaces](10-expressions.md#namespaces).

```ebnf
Template     ::= "{{" Expr "}}"
Expr         ::= DotPath [ Fallback ]
Fallback     ::= "??" String
DotPath      ::= ( UserVar | EnvVar | SecretVar | SysVar
                 | AppVar  | BundleNs | RuntimeVar )
UserVar      ::= identifier                  # dev.variables
EnvVar       ::= "env."     identifier
SecretVar    ::= "secret."  identifier
SysVar       ::= "sys."     identifier
AppVar       ::= "app."     identifier
BundleNs     ::= ( "prompt." | "skill." | "asset." ) identifier
RuntimeVar   ::= identifier "." identifier { "." identifier }
```

**Counted as a family**, the compile-time resolvers are six:
`UserVar`, `EnvVar`, `SecretVar`, `SysVar`, `AppVar`, and the
`BundleNs` family. The `BundleNs` family itself fans out into three
filesystem-backed prefixes (`prompt.`, `skill.`, `asset.`), so the raw prefix count is eight. `RuntimeVar` is the
seventh production and is **not** compile-time resolved: it is
left verbatim and consumed at runtime (typically by the channels
module's `prepare` pipeline).

### `{{include:path}}` is a separate preprocessor

`{{include:./shared/header.md}}` is **not** part of the template
DSL above. It is handled by a dedicated include pass that runs
before template resolution and inlines the referenced file's text.
See [Bundle namespaces](38-bundle-namespaces.md) for the full
include semantics (search order, depth limit, circular-import
detection).
