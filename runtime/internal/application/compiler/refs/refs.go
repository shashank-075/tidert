package refs

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	cron "github.com/tidert/tidert/runtime/internal/application/background/adapter/cron"

	"gopkg.in/yaml.v3"

	bgchannels "github.com/tidert/tidert/runtime/internal/application/background/channels"
	"github.com/tidert/tidert/runtime/internal/application/compiler/catalog"
	"github.com/tidert/tidert/runtime/internal/application/compiler/diagnostic"
	"github.com/tidert/tidert/runtime/internal/application/compiler/parse"
	"github.com/tidert/tidert/runtime/internal/application/compiler/position"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/compiler/suggest"
	coremiddleware "github.com/tidert/tidert/runtime/internal/application/core/middleware"
	"github.com/tidert/tidert/runtime/internal/application/toolname"
)

type checker struct {
	file string
	doc  *yaml.Node
	cat  *catalog.Catalog
	bag  *diagnostic.Bag
	def  *schema.AppDefinition
	ids  map[string]struct{}

	toolFQNs []string
}

func Check(file string, doc *yaml.Node, def *schema.AppDefinition, cat *catalog.Catalog, bag *diagnostic.Bag) {
	c := &checker{file: file, doc: doc, cat: cat, bag: bag, def: def, ids: agentIDs(def)}
	c.checkAgents()
	c.checkTools()
	c.checkGuard()
	c.checkFixedWorkdir()
	c.checkRuntime()
	c.checkFlow()
}

func (c *checker) pos(path string) position.Pos { return parse.LookupPos(c.file, c.doc, path) }

func (c *checker) emit(code diagnostic.Code, path string, msg string, suggestion string) {
	c.emitNode(code, path, "", msg, suggestion)
}

func (c *checker) emitNode(code diagnostic.Code, path, nodeID, msg, suggestion string) {
	d := diagnostic.Errorf(code, c.pos(path), "%s", msg).WithPath(path)
	if nodeID != "" {
		d = d.WithNodeID(nodeID)
	}
	if suggestion != "" {
		d = d.WithSuggestion(suggestion, fmt.Sprintf("did you mean %q?", suggestion))
	}
	c.bag.Add(d)
}

func (c *checker) warn(code diagnostic.Code, path string, msg string) {
	c.bag.Add(diagnostic.Warningf(code, c.pos(path), "%s", msg).WithPath(path))
}

// retiredModules are modules the platform has removed. The compiler still
// recognises them so apps that declare them keep compiling (with a deprecation
// warning) instead of failing with an unknown-module error.
var retiredModules = map[string]string{
	// pieces (Activepieces) is replaced by the Connector Hub — connectors are now
	// provided by the `connector` module, wired automatically from the Hub.
	"pieces": "the \"pieces\" module is no longer supported — connectors are now provided by the Connector Hub. Remove tools.modules.pieces; associate connectors from the Connectors panel instead.",
}

func isRetiredModule(id string) bool { _, ok := retiredModules[id]; return ok }

func retiredModuleMsg(id string) string {
	if m, ok := retiredModules[id]; ok {
		return m
	}
	return fmt.Sprintf("the %q module is no longer supported", id)
}

// runtimeToolModule reports modules whose tools only exist at runtime, never in
// the static catalog: mcp (per-app configured servers) and connector (per-user
// connectors injected live from the Hub). Their tool names can't be validated at
// compile time, so grants/bindings/flow calls that name one must be accepted.
func runtimeToolModule(id string) bool {
	return id == "mcp" || strings.HasPrefix(id, "mcp_") || id == "connector"
}

// appHasAgentSpawn mirrors runtime's appAgentSpawnEnabled (harness/internal/runtime/memory.go):
// the tool that actually lets an agent invoke a delegate_to target is gated
// app-wide on agent_spawn being declared or granted, never per-agent.
func appHasAgentSpawn(def *schema.AppDefinition) bool {
	if def.Tools == nil {
		return false
	}
	if _, ok := def.Tools.Modules["agent_spawn"]; ok {
		return true
	}
	if def.Tools.Capabilities == nil {
		return false
	}
	for _, g := range def.Tools.Capabilities.Grant {
		if g.Module == "agent_spawn" {
			return true
		}
	}
	return false
}

func (c *checker) checkAgents() {
	for i, a := range c.def.Agents {
		base := fmt.Sprintf("agents.%d", i)
		c.checkBrain(a.Brain, base+".brain")
		if len(a.DelegateTo) > 0 && !appHasAgentSpawn(c.def) {
			c.emit(diagnostic.CodeDelegateNeedsAgentSpawn, base+".delegate_to",
				fmt.Sprintf("agent %q has delegate_to but agent_spawn is not declared/granted - it will describe specialists it has no tool to actually call", a.ID), "")
		}
		for j, target := range a.DelegateTo {
			if _, ok := c.ids[target.ID]; !ok {
				s, _ := suggest.Closest(target.ID, mapKeys(c.ids), 2)
				c.emit(diagnostic.CodeUnknownAgent, fmt.Sprintf("%s.delegate_to.%d", base, j),
					fmt.Sprintf("unknown agent %q in delegate_to", target.ID), s)
			}
		}
		for j, m := range a.Modules {
			if !c.cat.HasModule(m.ID) {
				s, _ := suggest.Closest(m.ID, c.cat.ModuleIDs(), 2)
				c.emit(diagnostic.CodeUnknownModule, fmt.Sprintf("%s.modules.%d", base, j),
					fmt.Sprintf("unknown module %q", m.ID), s)
				continue
			}
			for _, tool := range m.Tools {
				// MCP and connector tool names are only known at runtime (probed
				// per-app servers / per-user Hub connectors), never at compile
				// time - mirrors the same bypass in checkGrants/checkFlowToolName.
				if runtimeToolModule(m.ID) {
					continue
				}
				if !c.cat.HasTool(m.ID, tool) {
					s, _ := suggest.Closest(tool, c.cat.ToolsFor(m.ID), 2)
					c.emit(diagnostic.CodeUnknownTool, fmt.Sprintf("%s.modules.%d", base, j),
						fmt.Sprintf("module %q has no tool %q", m.ID, tool), s)
				}
			}
		}
		for j, h := range a.Hooks {
			c.checkHook(h, fmt.Sprintf("%s.hooks.%d", base, j))
		}
	}
}

func (c *checker) checkBrain(b schema.Brain, base string) {
	if b.Provider != "" && !c.cat.HasProvider(b.Provider) {
		s, _ := suggest.Closest(b.Provider, c.cat.Providers(), 3)
		c.emit(diagnostic.CodeUnknownProvider, base+".provider",
			fmt.Sprintf("unknown provider %q", b.Provider), s)
	}
	if b.Fallback != nil {
		c.checkBrain(*b.Fallback, base+".fallback")
	}
}

func (c *checker) checkHook(h schema.Hook, base string) {
	if h.On != "" && !isEnum(string(h.On), hookEventStrings()) {
		s, _ := suggest.Closest(string(h.On), hookEventStrings(), 3)
		c.emit(diagnostic.CodeUnknownHookEvent, base+".on",
			fmt.Sprintf("unknown hook event %q", h.On), s)
	}
	for _, ev := range []schema.HookEvent{h.On, h.Event} {
		if ev == "" {
			continue
		}
		if reason, dead := schema.NotYetRoutedHookEvents[ev]; dead {
			c.emit(diagnostic.CodeHookEventNotRouted, base+".on",
				fmt.Sprintf("hook event %q is never emitted (%s): the hook would never fire", ev, reason), "")
		}
	}
	if h.Condition.Type != "" && !isEnum(string(h.Condition.Type), hookConditionStrings()) {
		s, _ := suggest.Closest(string(h.Condition.Type), hookConditionStrings(), 3)
		c.emit(diagnostic.CodeUnknownHookCondition, base+".condition.type",
			fmt.Sprintf("unknown hook condition %q", h.Condition.Type), s)
	} else if spec, ok := c.cat.HookConditionSpec(string(h.Condition.Type)); ok {
		c.checkHookParams(spec.Params, h.Condition.Params, base+".condition", "condition", string(h.Condition.Type))
	}
	if h.Action.Type != "" && !isEnum(string(h.Action.Type), hookActionStrings()) {
		s, _ := suggest.Closest(string(h.Action.Type), hookActionStrings(), 3)
		c.emit(diagnostic.CodeUnknownHookAction, base+".action.type",
			fmt.Sprintf("unknown hook action %q", h.Action.Type), s)
	} else if spec, ok := c.cat.HookActionSpec(string(h.Action.Type)); ok {
		c.checkHookParams(spec.Params, h.Action.Params, base+".action", "action", string(h.Action.Type))
	}
}

func (c *checker) checkHookParams(specs []catalog.HookParamSpec, params map[string]any, base, kind, typeName string) {
	for _, p := range specs {
		v, ok := params[p.Name]
		if p.Required && (!ok || v == nil || v == "") {
			c.emit(diagnostic.CodeMissingRequired, base+"."+p.Name,
				fmt.Sprintf("hook %s %q has no %q: it would compile but never evaluate correctly", kind, typeName, p.Name), "")
			continue
		}
		if ok && len(p.Enum) > 0 {
			if sv, isStr := v.(string); isStr && sv != "" && !isEnum(sv, p.Enum) {
				s, _ := suggest.Closest(sv, p.Enum, 2)
				c.emit(diagnostic.CodeBadEnum, base+"."+p.Name,
					fmt.Sprintf("hook %s %q: %q is not a valid value for %q", kind, typeName, sv, p.Name), s)
			}
		}
	}
}

func (c *checker) checkTools() {
	if c.def.Tools == nil {
		c.checkGrantedModulesInstalled()
		return
	}
	for id := range c.def.Tools.Modules {
		if isRetiredModule(id) {
			c.warn(diagnostic.CodeDeprecatedField, "tools.modules."+id, retiredModuleMsg(id))
			continue
		}
		if !c.cat.HasModule(id) {
			s, _ := suggest.Closest(id, c.cat.ModuleIDs(), 2)
			c.emit(diagnostic.CodeUnknownModule, "tools.modules."+id,
				fmt.Sprintf("unknown module %q", id), s)
		}
	}
	c.checkChannelProviders()
	c.checkGrantedModulesInstalled()
	if c.def.Tools.Capabilities != nil {
		c.checkGrants(c.def.Tools.Capabilities.Grant, "tools.capabilities.grant")
		c.checkGrants(c.def.Tools.Capabilities.Approve, "tools.capabilities.approve")
		c.checkGrants(c.def.Tools.Capabilities.Deny, "tools.capabilities.deny")
		c.checkGrants(c.def.Tools.Capabilities.HiddenActions, "tools.capabilities.hidden_actions")
		if v := c.def.Tools.Capabilities.Visitors; v != nil {
			c.checkGrants(v.Allow, "tools.capabilities.visitors.allow")
		}
		for j, mod := range c.def.Tools.Capabilities.HiddenModules {
			if isRetiredModule(mod) {
				continue // deprecated module, already warned at tools.modules
			}
			if !c.cat.HasModule(mod) {
				s, _ := suggest.Closest(mod, c.cat.ModuleIDs(), 2)
				c.emit(diagnostic.CodeUnknownModule,
					fmt.Sprintf("tools.capabilities.hidden_modules.%d", j),
					fmt.Sprintf("unknown module %q", mod), s)
			}
		}
	}
}

func (c *checker) checkGrants(grants []schema.CapabilityGrant, base string) {
	for i, g := range grants {
		if isRetiredModule(g.Module) {
			continue // deprecated module, already warned at tools.modules
		}
		if !c.cat.HasModule(g.Module) {
			s, _ := suggest.Closest(g.Module, c.cat.ModuleIDs(), 2)
			c.emit(diagnostic.CodeUnknownModule,
				fmt.Sprintf("%s.%d.module", base, i),
				fmt.Sprintf("unknown module %q", g.Module), s)
			continue
		}
		if runtimeToolModule(g.Module) {
			// MCP/connector tool names are only known at runtime (per-app
			// servers / per-user Hub connectors), never at compile time.
			continue
		}
		for _, tool := range g.EffectiveTools() {
			if !c.cat.HasTool(g.Module, tool) {
				s, _ := suggest.Closest(tool, c.cat.ToolsFor(g.Module), 2)
				c.emit(diagnostic.CodeUnknownTool,
					fmt.Sprintf("%s.%d", base, i),
					fmt.Sprintf("module %q has no tool %q", g.Module, tool), s)
			}
		}
	}
}

func (c *checker) checkRuntime() {
	if c.def.Runtime == nil {
		return
	}
	if id := c.def.Runtime.EntryAgent; id != "" {
		if _, ok := c.ids[id]; !ok {
			s, _ := suggest.Closest(id, mapKeys(c.ids), 2)
			c.emit(diagnostic.CodeUnknownAgent, "runtime.entry_agent",
				fmt.Sprintf("unknown entry_agent %q", id), s)
		}
	}
	for i, mw := range c.def.Runtime.Middleware {
		if mw.Name == "custom" {
			continue
		}
		if !c.cat.HasMiddleware(mw.Name) {
			s, _ := suggest.Closest(mw.Name, coremiddleware.BuiltinNames(), 2)
			c.emit(diagnostic.CodeUnknownMiddleware,
				fmt.Sprintf("runtime.middleware.%d.name", i),
				fmt.Sprintf("unknown middleware %q", mw.Name), s)
			continue
		}
		if !coremiddleware.IsBuiltin(mw.Name) {
			c.emit(diagnostic.CodeUnknownMiddleware,
				fmt.Sprintf("runtime.middleware.%d.name", i),
				fmt.Sprintf("%q acts on tool calls, not on turns: declare it under tools.modules.<module>.middleware", mw.Name), "")
			continue
		}
		for _, p := range coremiddleware.AppParams[mw.Name] {
			v, ok := mw.Config[p.Name]
			if p.Required && (!ok || v == nil || v == "") {
				c.emit(diagnostic.CodeMissingRequired,
					fmt.Sprintf("runtime.middleware.%d.config.%s", i, p.Name),
					fmt.Sprintf("middleware %q has no %q: it would compile but never run correctly", mw.Name, p.Name), "")
				continue
			}
			if ok && len(p.Enum) > 0 {
				if sv, isStr := v.(string); isStr && sv != "" && !isEnum(sv, p.Enum) {
					s, _ := suggest.Closest(sv, p.Enum, 2)
					c.emit(diagnostic.CodeBadEnum,
						fmt.Sprintf("runtime.middleware.%d.config.%s", i, p.Name),
						fmt.Sprintf("middleware %q: %q is not a valid value for %q", mw.Name, sv, p.Name), s)
				}
			}
		}
	}
	for i, h := range c.def.Runtime.Hooks {
		c.checkHook(h, fmt.Sprintf("runtime.hooks.%d", i))
	}
	for i, t := range c.def.Runtime.Triggers {
		if t.Type != "" && !isEnum(string(t.Type), triggerTypeStrings()) {
			s, _ := suggest.Closest(string(t.Type), triggerTypeStrings(), 2)
			c.emit(diagnostic.CodeUnknownTriggerType,
				fmt.Sprintf("runtime.triggers.%d.type", i),
				fmt.Sprintf("unknown trigger type %q", t.Type), s)
		}
	}
}

func (c *checker) checkFlow() {
	if c.def.Flow == nil {
		return
	}
	if id := c.def.Flow.Entry; id != "" {
		if !c.hasFlowNode(id) {
			s, _ := suggest.Closest(id, c.flowTargetIDs(), 2)
			c.emit(diagnostic.CodeUnknownAgent, "flow.entry",
				fmt.Sprintf("unknown flow node %q in flow.entry", id), s)
		}
	}
	for i, node := range c.def.Flow.Nodes {
		lookup := fmt.Sprintf("flow.nodes.%d", i)
		logical := lookup
		nodeID := node.ID
		if nodeID != "" {
			logical = "flow.nodes." + nodeID
		}
		c.checkFlowNodeShape(node, lookup, logical, nodeID)
		if node.Agent != "" {
			if _, ok := c.ids[node.Agent]; !ok {
				s, _ := suggest.Closest(node.Agent, mapKeys(c.ids), 2)
				c.emitFlow(diagnostic.CodeUnknownAgent, lookup+".agent", logical+".agent", nodeID,
					fmt.Sprintf("unknown agent %q in flow node", node.Agent), s)
			}
		}
		for j, r := range node.Routes {
			if r.To != "" && !c.isFlowTarget(r.To) {
				s, _ := suggest.Closest(r.To, c.flowTargetIDs(), 2)
				c.emitFlow(diagnostic.CodeUnknownAgent,
					fmt.Sprintf("%s.routes.%d.to", lookup, j),
					fmt.Sprintf("%s.routes.%d.to", logical, j),
					nodeID,
					fmt.Sprintf("flow route points to unknown node %q", r.To), s)
			}
		}
		for j, r := range node.OnError {
			if r.To != "" && !c.isFlowTarget(r.To) {
				s, _ := suggest.Closest(r.To, c.flowTargetIDs(), 2)
				c.emitFlow(diagnostic.CodeUnknownAgent,
					fmt.Sprintf("%s.on_error.%d.to", lookup, j),
					fmt.Sprintf("%s.on_error.%d.to", logical, j),
					nodeID,
					fmt.Sprintf("flow on_error route points to unknown node %q", r.To), s)
			}
			if r.Match != "" {
				if _, err := regexp.Compile(r.Match); err != nil {
					c.emitFlow(diagnostic.CodeBadRegex,
						fmt.Sprintf("%s.on_error.%d.match", lookup, j),
						fmt.Sprintf("%s.on_error.%d.match", logical, j),
						nodeID,
						fmt.Sprintf("invalid regex %q: %s", r.Match, err.Error()), "")
				}
			}
		}
		if node.Retry != nil && node.Retry.Match != "" {
			if _, err := regexp.Compile(node.Retry.Match); err != nil {
				c.emitFlow(diagnostic.CodeBadRegex,
					lookup+".retry.match", logical+".retry.match", nodeID,
					fmt.Sprintf("invalid regex %q: %s", node.Retry.Match, err.Error()), "")
			}
		}
		for j, b := range node.Branches {
			if b.To != "" && !c.isFlowTarget(b.To) {
				s, _ := suggest.Closest(b.To, c.flowTargetIDs(), 2)
				c.emitFlow(diagnostic.CodeUnknownAgent,
					fmt.Sprintf("%s.branches.%d.to", lookup, j),
					fmt.Sprintf("%s.branches.%d.to", logical, j),
					nodeID,
					fmt.Sprintf("flow branch points to unknown node %q", b.To), s)
			}
		}
		if node.Type == "decision" && len(node.Routes) > 0 && !hasCatchAllRoute(node.Routes) {
			c.emitFlow(diagnostic.CodeDecisionMissingDefault, lookup+".routes", logical+".routes", nodeID,
				fmt.Sprintf("decision node %q has no default/otherwise branch: if the compared value matches none of its routes, the flow dead-ends here and whatever ran before it leaks out as the reply - add a route with default: true", nodeID), "")
		}
		if node.Type == "approval" && len(node.Routes) > 0 && !hasCatchAllRoute(node.Routes) {
			c.emitFlow(diagnostic.CodeDecisionMissingDefault, lookup+".routes", logical+".routes", nodeID,
				fmt.Sprintf("approval node %q has no default/otherwise branch: if the resolved choice matches none of its routes (e.g. a choice declared in `choices:` but never routed), the flow dead-ends here and whatever ran before it leaks out as the reply - add a route with default: true", nodeID), "")
		}
	}
	c.checkFlowTemplateFieldRefs()
}

// Mirrors isCatchAll in harness/internal/runtime/flow/runner.go - the runtime's own
// definition of "this route matches whatever didn't match anything else".
func hasCatchAllRoute(routes []schema.FlowRoute) bool {
	for _, rt := range routes {
		if rt.Default || rt.When == "" || rt.When == "default" {
			return true
		}
	}
	return false
}

var tmplNodeFieldRe = regexp.MustCompile(`\{\{\s*([a-zA-Z0-9_.]+)\s*(?:\|[^}]*)?\}\}`)

func collectTemplateRefs(v any, out *[]string) {
	switch t := v.(type) {
	case string:
		for _, m := range tmplNodeFieldRe.FindAllStringSubmatch(t, -1) {
			*out = append(*out, m[1])
		}
	case map[string]any:
		for _, vv := range t {
			collectTemplateRefs(vv, out)
		}
	case []any:
		for _, vv := range t {
			collectTemplateRefs(vv, out)
		}
	}
}

func (c *checker) checkFlowTemplateFieldRefs() {
	transformFields := map[string]map[string]bool{}
	for _, node := range c.def.Flow.Nodes {
		if node.Type != "transform" || node.ID == "" {
			continue
		}
		fields := make(map[string]bool, len(node.Params))
		for k := range node.Params {
			fields[k] = true
		}
		transformFields[node.ID] = fields
	}
	if len(transformFields) == 0 {
		return
	}
	for i, node := range c.def.Flow.Nodes {
		lookup := fmt.Sprintf("flow.nodes.%d.params", i)
		logical := lookup
		if node.ID != "" {
			logical = "flow.nodes." + node.ID + ".params"
		}
		var refs []string
		collectTemplateRefs(node.Params, &refs)
		for _, ref := range refs {
			parts := strings.Split(ref, ".")
			fields, ok := transformFields[parts[0]]
			if !ok || len(parts) < 2 {
				continue
			}
			field := parts[1]
			if (field == "output" || field == "result") && len(parts) >= 3 {
				field = parts[2]
			}
			if !fields[field] {
				known := make([]string, 0, len(fields))
				for k := range fields {
					known = append(known, k)
				}
				s, _ := suggest.Closest(field, known, 2)
				c.emitFlow(diagnostic.CodeUnknownTransformField, lookup, logical, node.ID,
					fmt.Sprintf("{{%s}} references field %q on transform step %q, which never declares it - known fields: %s",
						ref, field, parts[0], strings.Join(known, ", ")), s)
			}
		}
	}
}

// runnableFlowTypes are the node types harness/internal/runtime/flow executes. A node of
// any other type reaches the runtime and errors there, so it is refused here.
var runnableFlowTypes = []string{"agent", "tool", "transform", "parallel", "decision", "decide", "approval", "terminal"}

// checkFlowNodeShape refuses a node that compiles but cannot run: the runtime
// needs an agent on an agent step and a tool on a tool step, and a parallel with
// no branches reports success without doing anything, which is worse than an
// error because nothing says the step was skipped.
func (c *checker) checkFlowNodeShape(node schema.FlowNode, lookup, logical, nodeID string) {
	switch node.Type {
	case "agent":
		if strings.TrimSpace(node.Agent) == "" {
			c.emitFlow(diagnostic.CodeMissingRequired, lookup+".agent", logical+".agent", nodeID,
				fmt.Sprintf("flow node %q is an agent step with no agent to run", nodeID), "")
		}
	case "tool":
		c.checkFlowToolName(node, lookup, logical, nodeID)
		if strings.TrimSpace(node.Tool) == "" {
			c.emitFlow(diagnostic.CodeMissingRequired, lookup+".tool", logical+".tool", nodeID,
				fmt.Sprintf("flow node %q is a tool step with no tool to call", nodeID), "")
		}
	case "transform":
		if len(node.Params) == 0 {
			c.emitFlow(diagnostic.CodeMissingRequired, lookup+".params", logical+".params", nodeID,
				fmt.Sprintf("flow node %q is a transform step with no fields: it would be a no-op", nodeID), "")
		}
	case "parallel":
		if len(node.Branches) == 0 {
			c.emitFlow(diagnostic.CodeMissingRequired, lookup+".branches", logical+".branches", nodeID,
				fmt.Sprintf("flow node %q is a parallel step with no branches: it would report success without running anything", nodeID), "")
		}
	case "":
		c.emitFlow(diagnostic.CodeMissingRequired, lookup+".type", logical+".type", nodeID,
			fmt.Sprintf("flow node %q has no type", nodeID), "")
	default:
		known := false
		for _, t := range runnableFlowTypes {
			if node.Type == t {
				known = true
				break
			}
		}
		if !known {
			s, _ := suggest.Closest(node.Type, runnableFlowTypes, 2)
			c.emitFlow(diagnostic.CodeBadEnum, lookup+".type", logical+".type", nodeID,
				fmt.Sprintf("flow node %q has type %q, which the runtime does not execute", nodeID, node.Type), s)
		}
	}
}

// checkChannelProviders refuses a background provider that installs cleanly and
// then never fires. tide-background drops a provider it cannot read — a cron
// with no schedule, or one it cannot parse — and only leaves a warning in the
// service log, so the app looks deployed and simply never wakes up.
func (c *checker) checkChannelProviders() {
	if c.def.Tools == nil {
		return
	}
	mod, ok := c.def.Tools.Modules["channels"]
	if !ok {
		return
	}
	raw, ok := mod.Config["providers"].(map[string]any)
	if !ok {
		return
	}
	for name, v := range raw {
		p, ok := v.(map[string]any)
		if !ok {
			continue
		}
		base := "tools.modules.channels.config.providers." + name
		if channel, _ := p["channel"].(string); channel != "" {
			c.checkChannelPlugin(base, name, p)
			continue
		}
		adapter, _ := p["adapter"].(string)
		switch {
		case strings.TrimSpace(adapter) == "":
			c.emit(diagnostic.CodeMissingRequired, base+".adapter",
				fmt.Sprintf("provider %q has no adapter: tide-background would not know what to wire, so it would never fire", name), "")
		case !bgchannels.AdapterIsWired(adapter):
			c.emit(diagnostic.CodeBadEnum, base+".adapter",
				fmt.Sprintf("provider %q uses adapter %q, which tide-background does not wire, so it would never fire", name, adapter), adapterSuggestion(adapter))
		}
		// Every check below switches on the adapter, so an empty or misspelled
		// one slips past all of them — and tide-background drops it with a
		// line in the service log, which is the failure this whole function
		// exists to prevent.
		switch {
		case strings.TrimSpace(adapter) == "":
			c.emit(diagnostic.CodeMissingRequired, base+".adapter",
				fmt.Sprintf("provider %q has no adapter: tide-background would not know what to wire, so it would never fire", name), "")
		case !bgchannels.AdapterIsWired(adapter):
			c.emit(diagnostic.CodeBadEnum, base+".adapter",
				fmt.Sprintf("provider %q uses adapter %q, which tide-background does not wire, so it would never fire", name, adapter), adapterSuggestion(adapter))
		}

		act, hasAct := p["activation"].(map[string]any)
		if !hasAct {
			c.emit(diagnostic.CodeMissingRequired, base+".activation",
				fmt.Sprintf("provider %q has no activation: nothing would be sent to an agent when it fires", name), "")
		} else {
			agent, _ := act["agent"].(string)
			if strings.TrimSpace(agent) == "" {
				c.emit(diagnostic.CodeMissingRequired, base+".activation.agent",
					fmt.Sprintf("provider %q does not say which agent to wake", name), "")
			} else if _, known := c.ids[agent]; !known {
				s, _ := suggest.Closest(agent, mapKeys(c.ids), 2)
				c.emit(diagnostic.CodeUnknownAgent, base+".activation.agent",
					fmt.Sprintf("provider %q wakes unknown agent %q", name, agent), s)
			}
		}

		cfg, _ := p["config"].(map[string]any)
		switch adapter {
		case "cron":
			sched, _ := cfg["schedule"].(string)
			if strings.TrimSpace(sched) == "" {
				c.emit(diagnostic.CodeMissingRequired, base+".config.schedule",
					fmt.Sprintf("cron provider %q has no schedule: it would never run", name), "")
			} else if tz, _ := cfg["timezone"].(string); strings.TrimSpace(tz) != "" && !knownTimezone(tz) {
				c.emit(diagnostic.CodeBadCron, base+".config.timezone",
					fmt.Sprintf("cron provider %q: %q is not a timezone the runtime can resolve, so the schedule would fire at the wrong hour", name, tz), "")
			} else if _, err := cron.Parse(sched); err != nil {
				// The same parser tide-background uses: counting fields would
				// let "a b c d e" through, and the app would still never fire.
				c.emit(diagnostic.CodeBadCron, base+".config.schedule",
					fmt.Sprintf("cron provider %q: tide-background cannot read the schedule %q, so it would never run", name, sched), "")
			}
		case "webhook":
			// inbound_path is no longer required: the webhook channel primitive
			// derives a per-user URL (/hook/<app_id>/<token>) at registration, so an
			// app declares nothing. A declared inbound_path is accepted but ignored.
		case "rss":
			url, _ := cfg["url"].(string)
			if strings.TrimSpace(url) == "" {
				c.emit(diagnostic.CodeMissingRequired, base+".config.url",
					fmt.Sprintf("rss provider %q has no feed url", name), "")
			}
		case "telegram":
			if !hasPerUserCredential(p) {
				token, _ := cfg["token"].(string)
				if strings.TrimSpace(token) == "" {
					c.emit(diagnostic.CodeMissingRequired, base+".config.token",
						fmt.Sprintf("telegram provider %q has no bot token: it would never poll for updates", name), "")
				}
			}
		case "discord":
			if !hasPerUserCredential(p) {
				token, _ := cfg["token"].(string)
				if strings.TrimSpace(token) == "" {
					c.emit(diagnostic.CodeMissingRequired, base+".config.token",
						fmt.Sprintf("discord provider %q has no bot token: it would never connect to the gateway", name), "")
				}
			}
		case "whatsapp":
			path, _ := cfg["inbound_path"].(string)
			if strings.TrimSpace(path) == "" {
				c.emit(diagnostic.CodeMissingRequired, base+".config.inbound_path",
					fmt.Sprintf("whatsapp provider %q has no inbound_path: there would be no URL to call", name), "")
			}
		case "connector":
			conn, _ := cfg["connector"].(string)
			if strings.TrimSpace(conn) == "" {
				c.emit(diagnostic.CodeMissingRequired, base+".config.connector",
					fmt.Sprintf("connector provider %q has no connector: tide-background would not know which connector to poll", name), "")
			}
			trig, _ := cfg["trigger"].(string)
			if strings.TrimSpace(trig) == "" {
				c.emit(diagnostic.CodeMissingRequired, base+".config.trigger",
					fmt.Sprintf("connector provider %q has no trigger: tide-background would not know which event to watch for", name), "")
			}
		}
	}
}

// hasPerUserCredential is true when a provider declares its own
// `credential:` block (e.g. `credential: {scope: per_user, provider:
// telegram}`) - the token is then supplied per-installer through the
// connections flow (POST /api/apps/{id}/connections), never written into
// the app's own YAML, so config.token being empty here is correct, not
// missing.
func hasPerUserCredential(p map[string]any) bool {
	cred, ok := p["credential"].(map[string]any)
	return ok && len(cred) > 0
}

// checkGrantedModulesInstalled refuses a grant for a module the app never
// installs.
//
// The runtime builds an agent's toolset from the modules declared in
// tools.modules and drops everything else, so granting web.search without
// installing web leaves the agent with no tool and no complaint: it answers
// that it cannot search, and the author sees a grant sitting right there in
// their YAML.
func (c *checker) checkGrantedModulesInstalled() {
	installed := map[string]bool{}
	if c.def.Tools != nil {
		for id := range c.def.Tools.Modules {
			installed[id] = true
		}
	}
	report := func(mod, path string) {
		if mod == "" || installed[mod] || isSystemModuleID(mod) || !c.cat.HasModule(mod) {
			return
		}
		c.emit(diagnostic.CodeUnknownModule, path,
			fmt.Sprintf("module %q is granted but never installed: add tools.modules.%s or the agent gets none of its tools", mod, mod), mod)
	}
	if c.def.Tools != nil && c.def.Tools.Capabilities != nil {
		for i, g := range c.def.Tools.Capabilities.Grant {
			report(g.Module, fmt.Sprintf("tools.capabilities.grant.%d.module", i))
		}
	}
	for i, a := range c.def.Agents {
		for j, m := range a.Modules {
			report(m.ID, fmt.Sprintf("agents.%d.modules.%d", i, j))
		}
	}
}

// checkFixedWorkdir refuses an app that cannot open a single session.
//
// workdir_mode: fixed with no runtime.workdir fails in Resolve, so every
// session creation errors — the app installs and nobody can talk to it.
func (c *checker) checkFixedWorkdir() {
	if c.def.Runtime == nil || c.def.Runtime.WorkdirMode != "fixed" {
		return
	}
	if strings.TrimSpace(c.def.Runtime.Workdir) == "" {
		c.emit(diagnostic.CodeMissingRequired, "runtime.workdir",
			"workdir_mode is fixed but runtime.workdir is empty: no session could be created", "")
	}
}

// isSystemModuleID reports a module the daemon always provides, with nothing to
// install: granting memory or ask_user works without a tools.modules entry.
func isSystemModuleID(id string) bool {
	switch id {
	case "memory", "agent_spawn", "context_builder", "channels", "llm_provider", "index":
		return true
	}
	return false
}

func mapStr(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}

// emitFlow keeps LookupPos on the index path but exposes a node-id logical path to UIs.
func (c *checker) emitFlow(code diagnostic.Code, lookupPath, logicalPath, nodeID, msg, suggestion string) {
	d := diagnostic.Errorf(code, c.pos(lookupPath), "%s", msg).WithPath(logicalPath)
	if nodeID != "" {
		d = d.WithNodeID(nodeID)
	}
	if suggestion != "" {
		d = d.WithSuggestion(suggestion, fmt.Sprintf("did you mean %q?", suggestion))
	}
	c.bag.Add(d)
}

func (c *checker) flowTargetIDs() []string {
	out := make([]string, 0, len(c.def.Flow.Nodes)+1)
	for _, n := range c.def.Flow.Nodes {
		if n.ID != "" {
			out = append(out, n.ID)
		}
	}
	return append(out, "end")
}

func (c *checker) isFlowTarget(id string) bool {
	return id == "end" || c.hasFlowNode(id)
}

func (c *checker) hasFlowNode(id string) bool {
	for _, n := range c.def.Flow.Nodes {
		if n.ID == id {
			return true
		}
	}
	return false
}

func agentIDs(def *schema.AppDefinition) map[string]struct{} {
	out := make(map[string]struct{}, len(def.Agents))
	for _, a := range def.Agents {
		if a.ID != "" {
			out[a.ID] = struct{}{}
		}
	}
	return out
}

func mapKeys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func isEnum(v string, allowed []string) bool {
	for _, a := range allowed {
		if v == a {
			return true
		}
	}
	return false
}

func hookEventStrings() []string {
	out := make([]string, len(schema.AllHookEvents))
	for i, e := range schema.AllHookEvents {
		out[i] = string(e)
	}
	return out
}

func hookConditionStrings() []string {
	out := make([]string, len(schema.AllHookConditions))
	for i, e := range schema.AllHookConditions {
		out[i] = string(e)
	}
	return out
}

func hookActionStrings() []string {
	out := make([]string, len(schema.AllHookActions))
	for i, e := range schema.AllHookActions {
		out[i] = string(e)
	}
	return out
}

func triggerTypeStrings() []string {
	out := make([]string, len(schema.AllTriggerTypes))
	for i, t := range schema.AllTriggerTypes {
		out[i] = string(t)
	}
	return out
}

func (c *checker) knownToolFQNs() []string {
	if c.toolFQNs != nil {
		return c.toolFQNs
	}
	fqns := []string{}
	for _, mod := range c.cat.ModuleIDs() {
		for _, act := range c.cat.ToolsFor(mod) {
			fqns = append(fqns, mod+"."+act)
		}
	}
	c.toolFQNs = fqns
	return fqns
}

func (c *checker) declaresMCP() bool {
	if c.def.Tools == nil {
		return false
	}
	for id := range c.def.Tools.Modules {
		if id == "mcp" || strings.HasPrefix(id, "mcp_") {
			return true
		}
	}
	return false
}

func (c *checker) checkFlowToolName(node schema.FlowNode, lookup, logical, nodeID string) {
	raw := strings.TrimSpace(node.Tool)
	if raw == "" {
		return
	}
	resolved := toolname.ResolveAlias(toolname.Canonicalize(raw))
	resolved = toolname.QualifyBareName(resolved, c.knownToolFQNs())
	module, action := toolname.SplitFQN(resolved)

	if module == "" {
		if c.declaresMCP() {
			return
		}
		s, _ := suggest.Closest(action, c.knownToolFQNs(), 3)
		c.emitFlow(diagnostic.CodeUnknownTool, lookup+".tool", logical+".tool", nodeID,
			fmt.Sprintf("flow node %q calls %q, which is not a tool the daemon knows", nodeID, raw), s)
		return
	}
	if runtimeToolModule(module) {
		return
	}
	if !c.cat.HasModule(module) {
		s, _ := suggest.Closest(module, c.cat.ModuleIDs(), 2)
		c.emitFlow(diagnostic.CodeUnknownTool, lookup+".tool", logical+".tool", nodeID,
			fmt.Sprintf("flow node %q calls %q, but no module %q exists", nodeID, raw, module), s)
		return
	}
	if !c.cat.HasTool(module, action) {
		s, _ := suggest.Closest(action, c.cat.ToolsFor(module), 2)
		c.emitFlow(diagnostic.CodeUnknownTool, lookup+".tool", logical+".tool", nodeID,
			fmt.Sprintf("flow node %q calls %q, but module %q has no tool %q", nodeID, raw, module, action), s)
		return
	}
	spec, ok := c.cat.ToolSpec(module, action)
	if !ok {
		return
	}
	for _, p := range spec.Params {
		if !p.Required {
			continue
		}
		if _, has := node.Params[p.Name]; !has {
			c.emitFlow(diagnostic.CodeMissingRequired, lookup+".params", logical+".params", nodeID,
				fmt.Sprintf("flow node %q calls %q with no %q: %s requires it", nodeID, raw, p.Name, resolved), "")
		}
	}
}

func knownTimezone(name string) bool {
	_, err := time.LoadLocation(strings.TrimSpace(name))
	return err == nil
}

func adapterSuggestion(adapter string) string {
	if adapter == "pieces" {
		return "connector"
	}
	s, _ := suggest.Closest(adapter, bgchannels.WiredAdapters, 2)
	return s
}
