package compiler

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"

	"github.com/tidert/tidert/runtime/internal/application/compiler/bundle"
	"github.com/tidert/tidert/runtime/internal/application/compiler/catalog"
	"github.com/tidert/tidert/runtime/internal/application/compiler/codegen"
	"github.com/tidert/tidert/runtime/internal/application/compiler/diagnostic"
	"github.com/tidert/tidert/runtime/internal/application/compiler/expr"
	"github.com/tidert/tidert/runtime/internal/application/compiler/parse"
	"github.com/tidert/tidert/runtime/internal/application/compiler/position"
	"github.com/tidert/tidert/runtime/internal/application/compiler/refs"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/compiler/validate"
	"github.com/tidert/tidert/runtime/pkg/module"

	_ "github.com/tidert/tidert/runtime/internal/application/compiler/suggest"
)

type Compiler struct {
	Strict          bool
	ManifestSources []catalog.ManifestSource

	mu      sync.Mutex
	catalog *catalog.Catalog
}

func New() *Compiler { return &Compiler{} }

func (c *Compiler) WithSources(sources ...catalog.ManifestSource) *Compiler {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ManifestSources = append(c.ManifestSources, sources...)
	c.catalog = nil
	return c
}

func (c *Compiler) InvalidateCatalog() {
	c.mu.Lock()
	c.catalog = nil
	c.mu.Unlock()
}

func (c *Compiler) loadCatalog() (*catalog.Catalog, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.catalog != nil {
		return c.catalog, nil
	}
	sources := c.ManifestSources
	if len(sources) == 0 {
		// Single source of truth: the live module registry (module.Default),
		// populated by the binary's blank-imports — the SAME list `tide
		// lint` validates against. This is what makes reload_app,
		// /api/builder/compile and the CLI agree. Only when the registry is
		// empty (a unit test that imports no modules) do we fall back to the
		// on-disk manifest dirs, so those tests keep working unchanged.
		if len(module.Default.Manifests()) > 0 {
			sources = append(sources, catalog.RegistrySource{Registry: module.Default})
		} else {
			for _, dir := range defaultManifestDirs() {
				sources = append(sources, catalog.DirSource{Dir: dir})
			}
		}
	}
	cat, err := catalog.New(sources...)
	if err != nil {
		return nil, err
	}
	c.catalog = cat
	return cat, nil
}

func defaultManifestDirs() []string {
	out := []string{}
	if v := os.Getenv("TIDE_MANIFESTS"); v != "" {
		out = append(out, v)
	}
	if wd, err := os.Getwd(); err == nil {
		out = append(out, filepath.Join(wd, "manifests"))
	}
	if exe, err := os.Executable(); err == nil {
		out = append(out, filepath.Join(filepath.Dir(exe), "manifests"))
	}
	return out
}

type Result struct {
	File         string
	Bundle       *bundle.Bundle
	Definition   *schema.AppDefinition
	Diagnostics  *diagnostic.Bag
	RequiredRefs []expr.RefUse
}

func (r *Result) OK() bool { return r.Diagnostics != nil && !r.Diagnostics.HasErrors() }

func (c *Compiler) Compile(path string) (*Result, error) {
	b, err := bundle.Load(path)
	if err != nil {
		return nil, fmt.Errorf("compile: %w", err)
	}
	return c.compileBundle(b)
}

func (c *Compiler) CompileFile(path string) (*Result, error) { return c.Compile(path) }

func (c *Compiler) Build(r *Result) (*codegen.Artifact, error) {
	if r == nil || r.Definition == nil {
		return nil, fmt.Errorf("compiler: cannot build artifact from nil result")
	}
	if !r.OK() {
		return nil, fmt.Errorf("compiler: refusing to build artifact, %d error(s) remain", len(r.Diagnostics.Errors()))
	}
	cat, err := c.loadCatalog()
	if err != nil {
		return nil, err
	}
	return codegen.Build(r.Definition, cat)
}

func (c *Compiler) compileBundle(b *bundle.Bundle) (*Result, error) {
	pf, bag, err := parse.ParseFile(b.Entry)
	if err != nil {
		return nil, fmt.Errorf("compile %s: %w", b.Entry, err)
	}

	def := &schema.AppDefinition{}
	if pf.Document == nil || bag.HasErrors() {
		return &Result{File: b.Entry, Bundle: b, Definition: def, Diagnostics: bag}, nil
	}

	meta := preScanAppMeta(pf.Document)
	vars := preScanDevVariables(pf.Document)
	engine := c.newEngine(b, meta, vars)
	engine.AddPassthrough(preScanFlowNodeIDs(pf.Document)...)
	restoreTemplates := setAsideSlashTemplates(pf.Document)
	expr.ResolveInTree(b.Entry, pf.Document, engine, bag)
	restoreTemplates()

	_ = parse.StrictDecode(b.Entry, pf.Document, def, "", bag)
	parse.CheckUnknownFields(b.Entry, pf.Document, def, "", bag)
	captureModesOrder(pf.Document, def)
	foldLegacyAliases(def)
	mergeIncludedAgents(b, def, bag, engine)
	mergeTemplatesFragment(b, def, bag, engine)
	mergeDocsFragment(b, def, bag, engine)
	mergeAgentInstructionFiles(b, def, bag, engine)
	checkBundleFileRefs(b, def, bag)
	checkInertFields(b.Entry, def, bag)
	checkMCPRuleToolNames(b.Entry, def, bag)
	normalizeModuleAliases(def)
	cat, err := c.loadCatalog()
	if err != nil {
		return nil, err
	}
	refs.Check(b.Entry, pf.Document, def, cat, bag)
	validate.Check(b.Entry, pf.Document, def, bag)
	validate.CheckParams(b.Entry, def, cat, bag)
	validate.CheckConfig(b.Entry, def, cat, bag)
	validate.CheckFilesystemMounts(b.Entry, def, bag)
	validate.CheckConstraints(b.Entry, def, cat, bag)
	validate.CheckMiddleware(b.Entry, def, cat, bag)
	validate.CheckAppMiddleware(b.Entry, def, bag)
	validate.CheckMCPRefs(b.Entry, def, bag)
	validate.CheckMCPConfig(b.Entry, def, bag)
	validate.CheckHooks(b.Entry, def, cat, bag)
	validate.CheckExpressions(b.Entry, pf.Document, def, bag)
	validate.CheckWidgets(b.Entry, def, cat, bag)
	validate.CheckUIActions(b.Entry, def, bag)
	validate.CheckPromptFrontmatter(b.Root, def, bag)
	validate.CheckMountReferences(b.Root, def, bag)
	validate.CheckPromptToolReferences(b.Root, def, bag)
	validate.CheckBusinessVariables(def, bag)
	validate.CheckHallucinations(b.Entry, pf.Document, bag)

	return &Result{File: b.Entry, Bundle: b, Definition: def, Diagnostics: bag, RequiredRefs: engine.Refs()}, nil
}

func captureModesOrder(doc *yaml.Node, def *schema.AppDefinition) {
	if def == nil || def.Runtime == nil || len(def.Runtime.Modes) == 0 {
		return
	}
	node := parse.LookupNode(doc, "runtime.modes")
	if node == nil || node.Kind != yaml.MappingNode {
		return
	}
	order := make([]string, 0, len(node.Content)/2)
	for i := 0; i+1 < len(node.Content); i += 2 {
		order = append(order, node.Content[i].Value)
	}
	def.Runtime.ModesOrder = order
}

func foldLegacyAliases(def *schema.AppDefinition) {
	if len(def.ModulesTop) == 0 && def.CapabilitiesTop == nil {
		return
	}
	if def.Tools == nil {
		def.Tools = &schema.ToolsBlock{}
	}
	if len(def.ModulesTop) > 0 {
		if def.Tools.Modules == nil {
			def.Tools.Modules = make(map[string]schema.ModuleBlock, len(def.ModulesTop))
		}
		for k, v := range def.ModulesTop {
			if _, exists := def.Tools.Modules[k]; !exists {
				def.Tools.Modules[k] = v
			}
		}
	}
	if def.CapabilitiesTop != nil && def.Tools.Capabilities == nil {
		def.Tools.Capabilities = def.CapabilitiesTop
	}
	def.ModulesTop = nil
	def.CapabilitiesTop = nil

	for i, a := range def.Agents {
		for j := range a.Hooks {
			normaliseHookOn(&def.Agents[i].Hooks[j])
		}
	}
	if def.Runtime != nil {
		for i := range def.Runtime.Hooks {
			normaliseHookOn(&def.Runtime.Hooks[i])
		}
	}
}

func normaliseHookOn(h *schema.Hook) {
	if h.On == "" {
		switch {
		case h.Event != "":
			h.On = h.Event
		case h.OnTrue != "":
			h.On = h.OnTrue
		}
	}
}

func mergeTemplatesFragment(b *bundle.Bundle, def *schema.AppDefinition, bag *diagnostic.Bag, engine *expr.Engine) {
	for _, name := range []string{"templates.yaml", "templates.yml"} {
		path := filepath.Join(b.Root, name)
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var node yaml.Node
		if err := yaml.Unmarshal(data, &node); err != nil {
			bag.Add(diagnostic.Errorf(diagnostic.CodeBundleBadStructure,
				position.Pos{File: path}, "%s: %v", name, err))
			return
		}
		if engine != nil && node.Kind == yaml.DocumentNode && len(node.Content) > 0 {
			expr.ResolveInTree(path, node.Content[0], engine, bag)
		}
		var frag struct {
			Templates []schema.TemplateBlock `yaml:"templates"`
		}
		if err := node.Decode(&frag); err != nil {
			bag.Add(diagnostic.Errorf(diagnostic.CodeBundleBadStructure,
				position.Pos{File: path}, "%s: %v", name, err))
			return
		}
		seen := map[string]bool{}
		for _, t := range def.Templates {
			seen[t.ID] = true
		}
		for _, t := range frag.Templates {
			if t.ID == "" || seen[t.ID] {
				continue
			}
			seen[t.ID] = true
			def.Templates = append(def.Templates, t)
		}
		return
	}
}

func mergeDocsFragment(b *bundle.Bundle, def *schema.AppDefinition, bag *diagnostic.Bag, engine *expr.Engine) {
	for _, name := range []string{"docs.yaml", "docs.yml"} {
		path := filepath.Join(b.Root, name)
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var node yaml.Node
		if err := yaml.Unmarshal(data, &node); err != nil {
			bag.Add(diagnostic.Errorf(diagnostic.CodeBundleBadStructure,
				position.Pos{File: path}, "%s: %v", name, err))
			return
		}
		if engine != nil && node.Kind == yaml.DocumentNode && len(node.Content) > 0 {
			expr.ResolveInTree(path, node.Content[0], engine, bag)
		}
		var frag struct {
			Docs *schema.DocsBlock `yaml:"docs"`
		}
		if err := node.Decode(&frag); err != nil {
			bag.Add(diagnostic.Errorf(diagnostic.CodeBundleBadStructure,
				position.Pos{File: path}, "%s: %v", name, err))
			return
		}
		if frag.Docs == nil {
			return
		}
		if def.Docs == nil {
			def.Docs = &schema.DocsBlock{}
		}
		if def.Docs.Readme == "" && frag.Docs.Readme != "" {
			def.Docs.Readme = frag.Docs.Readme
		}
		seen := map[string]bool{}
		for _, p := range def.Docs.Pages {
			seen[p.ID] = true
		}
		for _, p := range frag.Docs.Pages {
			if p.ID == "" || seen[p.ID] {
				continue
			}
			seen[p.ID] = true
			def.Docs.Pages = append(def.Docs.Pages, p)
		}
		return
	}
}

func mergeIncludedAgents(b *bundle.Bundle, def *schema.AppDefinition, bag *diagnostic.Bag, engine *expr.Engine) {
	loadAgentsInto(b, "agents", def, bag, false, engine)
	loadHooksInto(b, "hooks", def, bag, false, engine)
	if def.Dev == nil || def.Dev.Include == nil {
		return
	}
	for _, path := range includePaths(def.Dev.Include.Agents) {
		loadAgentsInto(b, path, def, bag, true, engine)
	}
	for _, path := range includePaths(def.Dev.Include.Hooks) {
		loadHooksInto(b, path, def, bag, true, engine)
	}
}

func includePaths(v any) []string {
	switch t := v.(type) {
	case string:
		return []string{t}
	case []any:
		out := make([]string, 0, len(t))
		for _, it := range t {
			if s, ok := it.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func loadAgentsInto(b *bundle.Bundle, rel string, def *schema.AppDefinition, bag *diagnostic.Bag, warnMissing bool, engine *expr.Engine) {
	abs := filepath.Join(b.Root, rel)
	info, err := os.Stat(abs)
	if err != nil {
		if warnMissing {
			bag.Add(diagnostic.Warningf(diagnostic.CodeBundleBadStructure,
				position.Pos{File: b.Entry}, "dev.include.agents: path %q does not exist", rel))
		}
		return
	}
	if info.IsDir() {
		entries, err := os.ReadDir(abs)
		if err != nil {
			bag.Add(diagnostic.Errorf(diagnostic.CodeBundleBadStructure,
				position.Pos{File: b.Entry}, "dev.include.agents: cannot read directory %q: %v", rel, err))
			return
		}
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || (!strings.HasSuffix(name, ".yaml") && !strings.HasSuffix(name, ".yml")) {
				continue
			}
			loadAgentFile(filepath.Join(abs, name), def, bag, engine)
		}
		return
	}
	loadAgentFile(abs, def, bag, engine)
}

func loadAgentFile(path string, def *schema.AppDefinition, bag *diagnostic.Bag, engine *expr.Engine) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var node yaml.Node
	if err := yaml.Unmarshal(data, &node); err != nil {
		bag.Add(diagnostic.Errorf(diagnostic.CodeYAMLSyntax,
			position.Pos{File: path}, "%s: %v", filepath.Base(path), err))
		return
	}
	// agents/*.yaml is merged straight into def, bypassing the main
	// document's tree - {{prompt.X}}/{{skill.X}}/etc. inside a fragment
	// file never went through the expression engine without this, so a
	// system_prompt built from an externalized prompt file (a builder's
	// normal shape for anything non-trivial) reached the model as the
	// literal, unresolved "{{prompt.main}}" string.
	if engine != nil && node.Kind == yaml.DocumentNode && len(node.Content) > 0 {
		expr.ResolveInTree(path, node.Content[0], engine, bag)
	}
	var agent schema.Agent
	if err := node.Decode(&agent); err != nil {
		bag.Add(diagnostic.Errorf(diagnostic.CodeYAMLSyntax,
			position.Pos{File: path}, "%s: %v", filepath.Base(path), err))
		return
	}
	if agent.ID == "" {
		bag.Add(diagnostic.Errorf(diagnostic.CodeMissingRequired,
			position.Pos{File: path}, "%s: agent file is missing required field \"id\"", filepath.Base(path)))
		return
	}
	for _, a := range def.Agents {
		if a.ID == agent.ID {
			bag.Add(diagnostic.Errorf(diagnostic.CodeDuplicateID,
				position.Pos{File: path}, "agent %q already defined; duplicate from %s will be ignored", agent.ID, filepath.Base(path)))
			return
		}
	}
	def.Agents = append(def.Agents, agent)
}

func loadHooksInto(b *bundle.Bundle, rel string, def *schema.AppDefinition, bag *diagnostic.Bag, warnMissing bool, engine *expr.Engine) {
	abs := filepath.Join(b.Root, rel)
	info, err := os.Stat(abs)
	if err != nil {
		if warnMissing {
			bag.Add(diagnostic.Warningf(diagnostic.CodeBundleBadStructure,
				position.Pos{File: b.Entry}, "dev.include.hooks: path %q does not exist", rel))
		}
		return
	}
	if info.IsDir() {
		entries, err := os.ReadDir(abs)
		if err != nil {
			bag.Add(diagnostic.Errorf(diagnostic.CodeBundleBadStructure,
				position.Pos{File: b.Entry}, "dev.include.hooks: cannot read directory %q: %v", rel, err))
			return
		}
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || (!strings.HasSuffix(name, ".yaml") && !strings.HasSuffix(name, ".yml")) {
				continue
			}
			loadHookFile(filepath.Join(abs, name), def, bag, engine)
		}
		return
	}
	loadHookFile(abs, def, bag, engine)
}

func loadHookFile(path string, def *schema.AppDefinition, bag *diagnostic.Bag, engine *expr.Engine) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var node yaml.Node
	if err := yaml.Unmarshal(data, &node); err != nil {
		bag.Add(diagnostic.Errorf(diagnostic.CodeYAMLSyntax,
			position.Pos{File: path}, "%s: %v", filepath.Base(path), err))
		return
	}
	if engine != nil && node.Kind == yaml.DocumentNode && len(node.Content) > 0 {
		expr.ResolveInTree(path, node.Content[0], engine, bag)
	}
	var single schema.Hook
	if err := node.Decode(&single); err == nil && single.On != "" {
		appendHook(def, single)
		return
	}
	var multi []schema.Hook
	if err := node.Decode(&multi); err == nil {
		for _, h := range multi {
			if h.On != "" {
				appendHook(def, h)
			}
		}
		return
	}
	var wrapped struct {
		Hooks []schema.Hook `yaml:"hooks"`
	}
	if err := node.Decode(&wrapped); err == nil {
		for _, h := range wrapped.Hooks {
			if h.On != "" {
				appendHook(def, h)
			}
		}
		return
	}
	bag.Add(diagnostic.Errorf(diagnostic.CodeYAMLSyntax,
		position.Pos{File: path}, "%s: file could not be parsed as a hook, hook list, or hooks map", filepath.Base(path)))
}

func appendHook(def *schema.AppDefinition, h schema.Hook) {
	normaliseHookOn(&h)
	if def.Runtime == nil {
		def.Runtime = &schema.RuntimeBlock{}
	}
	for _, existing := range def.Runtime.Hooks {
		if existing.ID != "" && existing.ID == h.ID {
			return
		}
	}
	def.Runtime.Hooks = append(def.Runtime.Hooks, h)
}

func (c *Compiler) newEngine(b *bundle.Bundle, meta map[string]string, vars map[string]string) *expr.Engine {
	e := expr.NewEngine()
	if c.Strict {
		e.Register("env", expr.StrictEnvResolver())
	} else {
		e.Register("env", expr.EnvResolver())
	}
	e.Register("sys", expr.SysResolver())
	e.Register("app", expr.LenientMapResolver("app", meta))
	e.Register("var", expr.LenientMapResolver("var", vars))
	e.Register("secret", expr.SecretResolver(nil))
	e.Register("prompt", bundle.PromptResolver(b))
	e.Register("skill", bundle.SkillResolver(b))
	e.Register("asset", bundle.AssetResolver(b, meta["id"]))
	e.Register("asset_b64", bundle.AssetBase64Resolver(b))
	e.SetIncludeResolver(bundle.IncludeResolver(b))
	return e
}

func preScanAppMeta(doc *yaml.Node) map[string]string {
	out := map[string]string{}
	if !parse.IsMapping(doc) {
		return out
	}
	_, appNode, ok := parse.FindKey(doc, "app")
	if !ok || !parse.IsMapping(appNode) {
		return out
	}
	pairs := map[string]string{
		"app_id":      "id",
		"name":        "name",
		"version":     "version",
		"author":      "author",
		"description": "description",
		"short_name":  "short_name",
	}
	for yamlKey, varKey := range pairs {
		if _, n, ok := parse.FindKey(appNode, yamlKey); ok && parse.IsScalar(n) {
			out[varKey] = n.Value
		}
	}
	return out
}

func setAsideSlashTemplates(doc *yaml.Node) func() {
	var nodes []*yaml.Node
	var values []string
	if parse.IsMapping(doc) {
		if _, ui, ok := parse.FindKey(doc, "ui"); ok && parse.IsMapping(ui) {
			if _, cmds, ok := parse.FindKey(ui, "slash_commands"); ok && cmds.Kind == yaml.SequenceNode {
				for _, c := range cmds.Content {
					if !parse.IsMapping(c) {
						continue
					}
					if _, t, ok := parse.FindKey(c, "template"); ok && parse.IsScalar(t) {
						nodes = append(nodes, t)
						values = append(values, t.Value)
						t.Value = ""
					}
				}
			}
		}
	}
	return func() {
		for i, n := range nodes {
			n.Value = values[i]
		}
	}
}

func preScanFlowNodeIDs(doc *yaml.Node) []string {
	if !parse.IsMapping(doc) {
		return nil
	}
	flowNode := func() *yaml.Node {
		if _, n, ok := parse.FindKey(doc, "flow"); ok {
			return n
		}
		if _, rt, ok := parse.FindKey(doc, "runtime"); ok && parse.IsMapping(rt) {
			if _, n, ok := parse.FindKey(rt, "flow"); ok {
				return n
			}
		}
		return nil
	}()
	if flowNode == nil || !parse.IsMapping(flowNode) {
		return nil
	}
	_, nodes, ok := parse.FindKey(flowNode, "nodes")
	if !ok || nodes.Kind != yaml.SequenceNode {
		return nil
	}
	var ids []string
	for _, n := range nodes.Content {
		if !parse.IsMapping(n) {
			continue
		}
		if _, idNode, ok := parse.FindKey(n, "id"); ok && parse.IsScalar(idNode) {
			ids = append(ids, idNode.Value)
		}
	}
	return ids
}

func preScanDevVariables(doc *yaml.Node) map[string]string {
	out := map[string]string{}
	if !parse.IsMapping(doc) {
		return out
	}
	_, devNode, ok := parse.FindKey(doc, "dev")
	if !ok || !parse.IsMapping(devNode) {
		return out
	}
	_, varsNode, ok := parse.FindKey(devNode, "variables")
	if !ok || !parse.IsMapping(varsNode) {
		return out
	}
	for i := 0; i < len(varsNode.Content)-1; i += 2 {
		k, v := varsNode.Content[i], varsNode.Content[i+1]
		if parse.IsScalar(k) && parse.IsScalar(v) {
			out[k.Value] = v.Value
		}
	}
	return out
}
