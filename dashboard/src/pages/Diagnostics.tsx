import { useState } from "react";
import { RefreshCw, Activity, Send, Database, Cpu, ChevronDown, ChevronRight, MessageSquare, Mic } from "lucide-react";
import { PageContainer, SectionHeader } from "@/components/admin/Primitives";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Badge } from "@/components/ui/badge";
import { Textarea } from "@/components/ui/textarea";
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectLabel,
  SelectSeparator,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { toast } from "@/components/ui/use-toast";
import {
  useDiagSystem,
  useDiagRefreshCache,
  useDiagQuickChat,
  useDiagQuickTranscribe,
  type DiagQuickChatResult,
  type DiagQuickTranscribeResult,
} from "@/lib/api/diag";
import { useRoutes, useModels, useCredentials } from "@/lib/api/config";
import { GatewayApiError } from "@/lib/api/client";

/**
 * Operator diagnostics. All actions go through admin-only endpoints
 * that bypass the hot path: probes use a short timeout + the existing
 * httpx pool, quick-chat skips ``record()`` so the operator's tests
 * don't show up in their own quota counters.
 */
export default function Diagnostics() {
  const sys = useDiagSystem(10_000);
  const refresh = useDiagRefreshCache();
  const chat = useDiagQuickChat();
  const [model, setModel] = useState("gpt-4o-mini");
  const [message, setMessage] = useState("Reply exactly OK");
  const [chatResult, setChatResult] = useState<DiagQuickChatResult | null>(null);

  // v2: extended diag inputs (advanced section + transcribe tab)
  const [tab, setTab] = useState<"chat" | "transcribe">("chat");
  const [showAdvanced, setShowAdvanced] = useState(false);
  const [systemPrompt, setSystemPrompt] = useState("");
  const [temperature, setTemperature] = useState("");
  const [maxTokens, setMaxTokens] = useState("30");
  const [toolsJson, setToolsJson] = useState("");
  const [showRaw, setShowRaw] = useState(false);

  // Route picker. "" = auto (alias → priority 0 + failover).
  // "__MANUAL__" = sentinel: user wants to type the alias by hand.
  // "model:<alias>" = pick a model without explicit route (synthetic dispatch).
  // Otherwise: a route UUID → pin dispatch to that specific route.
  const routesQuery = useRoutes();
  const modelsQuery = useModels();
  const credentialsQuery = useCredentials();
  const [selectedRouteId, setSelectedRouteId] = useState<string>("");

  // Build the grouped list of selectable items for the diag dropdown:
  // - "explicit routes" rows (existing entries in gateway_routes; pin_route_id supported)
  // - "models w/ synthetic route" (no explicit route but provider has an active cred)
  // - "orphan models" (no route, no cred — informational, disabled)
  const dropdownGroups = (() => {
    const routes = routesQuery.data?.rows ?? [];
    const models = modelsQuery.data?.rows ?? [];
    const creds = credentialsQuery.data?.rows ?? [];
    const providersWithActiveCred = new Set(
      creds.filter((c) => c.status === "active").map((c) => c.provider_slug),
    );
    const aliasesWithExplicitRoute = new Set(routes.map((r) => r.model_alias));
    const modelsNoRoute = models.filter(
      (m) => !aliasesWithExplicitRoute.has(m.alias) && !m.archived_at,
    );
    const synthetic = modelsNoRoute.filter((m) => providersWithActiveCred.has(m.provider_slug));
    const orphans = modelsNoRoute.filter((m) => !providersWithActiveCred.has(m.provider_slug));
    return { routes, synthetic, orphans };
  })();

  const transcribe = useDiagQuickTranscribe();
  const [transcribeFile, setTranscribeFile] = useState<File | null>(null);
  const [transcribeModel, setTranscribeModel] = useState("whisper-1");
  const [transcribeLang, setTranscribeLang] = useState("");
  const [transcribeResult, setTranscribeResult] = useState<DiagQuickTranscribeResult | null>(null);
  const [selectedTranscribeRouteId, setSelectedTranscribeRouteId] = useState<string>("");

  const onRefresh = async () => {
    try {
      const r = await refresh.mutateAsync();
      toast({
        title: "Cache reloaded",
        description: `plans=${r.plans_reloaded}  providers=${r.cache.providers}  models=${r.cache.models}  creds=${r.cache.credentials}  routes=${r.cache.routes}  in ${r.latency_ms}ms`,
      });
    } catch (e) {
      toast({ title: "Refresh failed", description: errMsg(e), variant: "destructive" });
    }
  };

  const onChat = async () => {
    try {
      setChatResult(null);
      const msgs = systemPrompt.trim()
        ? [
            { role: "system", content: systemPrompt.trim() },
            { role: "user", content: message },
          ]
        : undefined;
      let parsedTools: unknown[] | undefined;
      if (toolsJson.trim()) {
        try {
          parsedTools = JSON.parse(toolsJson);
        } catch {
          toast({
            title: "Tools JSON invalide",
            description: "Doit être un array JSON valide",
            variant: "destructive",
          });
          return;
        }
      }
      const pinId =
        selectedRouteId && selectedRouteId !== "__MANUAL__"
          ? selectedRouteId
          : undefined;
      const r = await chat.mutateAsync({
        model,
        message,
        messages: msgs,
        max_tokens: parseInt(maxTokens) || 30,
        temperature: temperature !== "" ? parseFloat(temperature) : undefined,
        tools: parsedTools,
        route_id: pinId,
      });
      setChatResult(r);
    } catch (e) {
      const msg = errMsg(e);
      setChatResult({
        ok: false, model_alias: model, latency_ms: 0, error: msg,
      });
      toast({ title: "Quick chat failed", description: msg, variant: "destructive" });
    }
  };

  const onTranscribe = async () => {
    if (!transcribeFile) {
      toast({
        title: "No file",
        description: "Choose an audio file",
        variant: "destructive",
      });
      return;
    }
    try {
      setTranscribeResult(null);
      const pinId =
        selectedTranscribeRouteId && selectedTranscribeRouteId !== "__MANUAL__"
          ? selectedTranscribeRouteId
          : undefined;
      const r = await transcribe.mutateAsync({
        file: transcribeFile,
        model: transcribeModel,
        language: transcribeLang.trim() || undefined,
        route_id: pinId,
      });
      setTranscribeResult(r);
    } catch (e) {
      const msg = errMsg(e);
      setTranscribeResult({
        ok: false, model_alias: transcribeModel, latency_ms: 0, error: msg,
      });
      toast({ title: "Quick transcribe failed", description: msg, variant: "destructive" });
    }
  };

  return (
    <PageContainer>
      <SectionHeader
        title="Diagnostics"
        description="Probes that never touch live traffic."
      />

      <div className="grid gap-6 lg:grid-cols-2">
        {/* System info */}
        <Card title="System info" subtitle="auto-refresh 10s" icon={<Cpu className="h-3 w-3" />}>
          {sys.isLoading ? (
            <Loading />
          ) : sys.error ? (
            <ErrorPanel err={sys.error} />
          ) : !sys.data ? null : (
            <dl className="grid grid-cols-2 gap-x-4 gap-y-1.5 font-mono text-xs">
              <dt className="text-muted-foreground">worker pid</dt>
              <dd>{sys.data.worker_pid}</dd>
              <dt className="text-muted-foreground">uptime</dt>
              <dd>{Math.floor(sys.data.uptime_s / 60)}m {sys.data.uptime_s % 60}s</dd>
              <dt className="text-muted-foreground">RSS</dt>
              <dd>{sys.data.rss_mb ?? "?"} MB</dd>
              <dt className="text-muted-foreground">CPU</dt>
              <dd>{sys.data.cpu_percent ?? "?"} %</dd>
              <dt className="text-muted-foreground">providers</dt>
              <dd>{sys.data.providers_count}</dd>
              <dt className="text-muted-foreground">models</dt>
              <dd>{sys.data.models_count}</dd>
              <dt className="text-muted-foreground">credentials</dt>
              <dd>{sys.data.credentials_count}</dd>
              <dt className="text-muted-foreground">routes</dt>
              <dd>{sys.data.routes_count}</dd>
              <dt className="text-muted-foreground">plans</dt>
              <dd>{sys.data.plans_count}</dd>
            </dl>
          )}
        </Card>

        {/* Refresh cache */}
        <Card
          title="Refresh cache"
          subtitle="reload plans + config from DB without restart"
          icon={<Database className="h-3 w-3" />}
        >
          <p className="text-[11px] text-muted-foreground leading-snug">
            Use after a manual DB edit (provider price update, plan tweak, etc.) to apply
            without a service restart. Single-flight; sub-second. Hot path is not blocked.
          </p>
          <Button
            onClick={onRefresh}
            disabled={refresh.isPending}
            size="sm"
            className="mt-3 w-full"
          >
            <RefreshCw className={`mr-1 h-3 w-3 ${refresh.isPending ? "animate-spin" : ""}`} />
            {refresh.isPending ? "reloading…" : "reload now"}
          </Button>
          {refresh.data && (
            <div className="mt-3 rounded-md border border-border p-2 font-mono text-[10px]">
              ✓ {refresh.data.latency_ms}ms — plans {refresh.data.plans_reloaded} ·
              providers {refresh.data.cache.providers} ·
              creds {refresh.data.cache.credentials} ·
              models {refresh.data.cache.models} ·
              routes {refresh.data.cache.routes}
            </div>
          )}
        </Card>

        {/* Diagnostic playground: chat + transcribe */}
        <Card
          title="Quick diag"
          subtitle="one-shot dispatch tests (bypasses quota + circuit breaker)"
          className="lg:col-span-2"
          icon={<Send className="h-3 w-3" />}
        >
          {/* Tab switch */}
          <div className="mb-3 flex gap-1 border-b border-border">
            <button
              type="button"
              onClick={() => setTab("chat")}
              className={`flex items-center gap-1.5 border-b-2 px-3 py-1.5 font-mono text-[10px] uppercase tracking-wider transition-colors ${
                tab === "chat"
                  ? "border-foreground text-foreground"
                  : "border-transparent text-muted-foreground hover:text-foreground"
              }`}
            >
              <MessageSquare className="h-3 w-3" />
              chat
            </button>
            <button
              type="button"
              onClick={() => setTab("transcribe")}
              className={`flex items-center gap-1.5 border-b-2 px-3 py-1.5 font-mono text-[10px] uppercase tracking-wider transition-colors ${
                tab === "transcribe"
                  ? "border-foreground text-foreground"
                  : "border-transparent text-muted-foreground hover:text-foreground"
              }`}
            >
              <Mic className="h-3 w-3" />
              transcribe
            </button>
          </div>

          {tab === "chat" && (
            <>
              <div className="grid gap-3 lg:grid-cols-[280px_1fr_auto]">
                <div>
                  <Label className="font-mono text-[10px] uppercase tracking-wider">
                    model / route
                  </Label>
                  <Select
                    value={selectedRouteId || "_AUTO_"}
                    onValueChange={(v) => {
                      if (v === "_AUTO_") {
                        setSelectedRouteId("");
                      } else if (v === "_MANUAL_") {
                        setSelectedRouteId("__MANUAL__");
                      } else if (v.startsWith("model:")) {
                        const alias = v.slice("model:".length);
                        setSelectedRouteId("");
                        setModel(alias);
                      } else {
                        setSelectedRouteId(v);
                        const r = dropdownGroups.routes.find((x) => x.id === v);
                        if (r) setModel(r.model_alias);
                      }
                    }}
                  >
                    <SelectTrigger className="mt-1 font-mono text-xs">
                      <SelectValue placeholder="pick a route…" />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value="_AUTO_" className="font-mono text-xs">
                        auto · alias → priority 0 (failover on)
                      </SelectItem>
                      <SelectItem value="_MANUAL_" className="font-mono text-xs">
                        type alias manually
                      </SelectItem>
                      {dropdownGroups.routes.length > 0 && (
                        <>
                          <SelectSeparator />
                          <SelectGroup>
                            <SelectLabel className="font-mono text-[9px] uppercase tracking-wider">
                              explicit routes ({dropdownGroups.routes.length})
                            </SelectLabel>
                            {dropdownGroups.routes.map((r) => (
                              <SelectItem key={r.id} value={r.id} className="font-mono text-xs">
                                {r.model_alias} · p{r.priority} · {r.provider_slug}/
                                {r.credential_label ?? "?"}
                                {r.is_blocked ? " ⊘blocked" : ""}
                              </SelectItem>
                            ))}
                          </SelectGroup>
                        </>
                      )}
                      {dropdownGroups.synthetic.length > 0 && (
                        <>
                          <SelectSeparator />
                          <SelectGroup>
                            <SelectLabel className="font-mono text-[9px] uppercase tracking-wider">
                              models w/ synthetic route ({dropdownGroups.synthetic.length})
                            </SelectLabel>
                            {dropdownGroups.synthetic.map((m) => (
                              <SelectItem
                                key={`model:${m.alias}`}
                                value={`model:${m.alias}`}
                                className="font-mono text-xs"
                              >
                                {m.alias} · → {m.provider_slug} (provider default cred)
                              </SelectItem>
                            ))}
                          </SelectGroup>
                        </>
                      )}
                      {dropdownGroups.orphans.length > 0 && (
                        <>
                          <SelectSeparator />
                          <SelectGroup>
                            <SelectLabel className="font-mono text-[9px] uppercase tracking-wider text-destructive">
                              orphan ({dropdownGroups.orphans.length}) · no cred for provider
                            </SelectLabel>
                            {dropdownGroups.orphans.map((m) => (
                              <SelectItem
                                key={`orphan:${m.alias}`}
                                value={`model:${m.alias}`}
                                disabled
                                className="font-mono text-xs opacity-60"
                              >
                                {m.alias} · {m.provider_slug} (no active cred)
                              </SelectItem>
                            ))}
                          </SelectGroup>
                        </>
                      )}
                    </SelectContent>
                  </Select>
                  {(selectedRouteId === "" || selectedRouteId === "__MANUAL__") && (
                    <Input
                      value={model}
                      onChange={(e) => setModel(e.target.value)}
                      placeholder="gpt-4o-mini"
                      className="mt-2 font-mono text-xs"
                    />
                  )}
                </div>
                <div>
                  <Label className="font-mono text-[10px] uppercase tracking-wider">message</Label>
                  <Input
                    value={message}
                    onChange={(e) => setMessage(e.target.value)}
                    placeholder="Reply exactly OK"
                    className="mt-1 text-sm"
                  />
                </div>
                <div className="flex items-end">
                  <Button onClick={onChat} disabled={chat.isPending || !model} size="sm">
                    <Activity className={`mr-1 h-3 w-3 ${chat.isPending ? "animate-pulse" : ""}`} />
                    {chat.isPending ? "firing…" : "fire"}
                  </Button>
                </div>
              </div>

              <button
                type="button"
                onClick={() => setShowAdvanced((v) => !v)}
                aria-expanded={showAdvanced}
                className="mt-3 flex items-center gap-1 font-mono text-[10px] uppercase tracking-wider text-muted-foreground hover:text-foreground"
              >
                {showAdvanced ? <ChevronDown className="h-3 w-3" /> : <ChevronRight className="h-3 w-3" />}
                advanced
              </button>
              {showAdvanced && (
                <div className="mt-3 grid gap-3 rounded-md border border-border bg-muted/30 p-3 lg:grid-cols-2">
                  <div>
                    <Label className="font-mono text-[10px] uppercase tracking-wider">system prompt</Label>
                    <Textarea
                      value={systemPrompt}
                      onChange={(e) => setSystemPrompt(e.target.value)}
                      placeholder="(optional) You are a helpful assistant…"
                      className="mt-1 font-mono text-xs"
                      rows={3}
                    />
                  </div>
                  <div>
                    <Label className="font-mono text-[10px] uppercase tracking-wider">tools (JSON array)</Label>
                    <Textarea
                      value={toolsJson}
                      onChange={(e) => setToolsJson(e.target.value)}
                      placeholder='[{"type":"function","function":{...}}]'
                      className="mt-1 font-mono text-[11px]"
                      rows={3}
                    />
                  </div>
                  <div>
                    <Label className="font-mono text-[10px] uppercase tracking-wider">temperature</Label>
                    <Input
                      value={temperature}
                      onChange={(e) => setTemperature(e.target.value)}
                      placeholder="(default) — try 0.0 / 0.7 / 1.0"
                      className="mt-1 font-mono text-xs"
                    />
                  </div>
                  <div>
                    <Label className="font-mono text-[10px] uppercase tracking-wider">max_tokens</Label>
                    <Input
                      value={maxTokens}
                      onChange={(e) => setMaxTokens(e.target.value)}
                      placeholder="30"
                      className="mt-1 font-mono text-xs"
                    />
                  </div>
                </div>
              )}

              {chatResult && (
                <div
                  className={`mt-3 rounded-md border p-3 font-mono text-[11px] ${
                    chatResult.ok
                      ? "border-border"
                      : "border-destructive/40 bg-destructive/5"
                  }`}
                >
                  {chatResult.ok ? (
                    <>
                      <div className="mb-2 flex flex-wrap items-center gap-2">
                        <Badge variant="secondary" className="font-mono text-[9px]">OK</Badge>
                        <span className="text-muted-foreground">{chatResult.latency_ms}ms</span>
                        <span className="text-muted-foreground">·</span>
                        <span>{chatResult.provider} / {chatResult.real_model}</span>
                        <span className="text-muted-foreground">·</span>
                        <span>{chatResult.input_tokens}+{chatResult.output_tokens}t</span>
                        <span className="text-muted-foreground">·</span>
                        <span>${chatResult.cost_usd?.toFixed(8)}</span>
                      </div>
                      {(chatResult.served_by || (chatResult.attempts && chatResult.attempts > 1) || chatResult.route_id) && (
                        <div className="mb-2 flex flex-wrap gap-1">
                          {chatResult.served_by && (
                            <Badge variant="outline" className="font-mono text-[9px]">
                              served_by={chatResult.served_by}
                            </Badge>
                          )}
                          {chatResult.attempts !== undefined && chatResult.attempts > 1 && (
                            <Badge variant="outline" className="font-mono text-[9px]">
                              attempts={chatResult.attempts}
                            </Badge>
                          )}
                          {chatResult.route_id && (
                            <Badge variant="outline" className="font-mono text-[9px]">
                              route={chatResult.route_id.slice(0, 8)}…
                            </Badge>
                          )}
                          {chatResult.failover_trail && chatResult.failover_trail.length > 1 && (
                            <Badge variant="outline" className="font-mono text-[9px]">
                              trail={chatResult.failover_trail.join("→")}
                            </Badge>
                          )}
                        </div>
                      )}
                      <pre className="whitespace-pre-wrap text-foreground">
                        {chatResult.response_preview}
                      </pre>
                      {chatResult.raw_response !== undefined && (
                        <>
                          <button
                            type="button"
                            onClick={() => setShowRaw((v) => !v)}
                            aria-expanded={showRaw}
                            className="mt-2 flex items-center gap-1 text-[10px] text-muted-foreground hover:text-foreground"
                          >
                            {showRaw ? <ChevronDown className="h-3 w-3" /> : <ChevronRight className="h-3 w-3" />}
                            raw response
                          </button>
                          {showRaw && (
                            <pre className="mt-2 max-h-64 overflow-auto rounded border border-border bg-muted/30 p-2 text-[10px]">
                              {JSON.stringify(chatResult.raw_response, null, 2)}
                            </pre>
                          )}
                        </>
                      )}
                    </>
                  ) : (
                    <>
                      <div className="mb-1 flex flex-wrap items-center gap-2">
                        <Badge variant="destructive" className="font-mono text-[9px]">FAIL</Badge>
                        {chatResult.upstream_status !== undefined && chatResult.upstream_status > 0 && (
                          <Badge variant="outline" className="font-mono text-[9px]">
                            HTTP {chatResult.upstream_status}
                          </Badge>
                        )}
                        {chatResult.error_class && (
                          <Badge variant="outline" className="font-mono text-[9px]">
                            {chatResult.error_class}
                          </Badge>
                        )}
                      </div>
                      {chatResult.error_hint && (
                        <p className="mb-1 text-muted-foreground">{chatResult.error_hint}</p>
                      )}
                      <pre className="whitespace-pre-wrap break-all">{chatResult.error}</pre>
                    </>
                  )}
                </div>
              )}
            </>
          )}

          {tab === "transcribe" && (
            <>
              <div className="grid gap-3 lg:grid-cols-[1fr_280px_auto]">
                <div>
                  <Label className="font-mono text-[10px] uppercase tracking-wider">audio file</Label>
                  <Input
                    type="file"
                    accept="audio/*"
                    onChange={(e) => setTranscribeFile(e.target.files?.[0] ?? null)}
                    className="mt-1 cursor-pointer text-xs"
                  />
                </div>
                <div>
                  <Label className="font-mono text-[10px] uppercase tracking-wider">
                    model / route
                  </Label>
                  <Select
                    value={selectedTranscribeRouteId || "_AUTO_"}
                    onValueChange={(v) => {
                      if (v === "_AUTO_") {
                        setSelectedTranscribeRouteId("");
                      } else if (v === "_MANUAL_") {
                        setSelectedTranscribeRouteId("__MANUAL__");
                      } else if (v.startsWith("model:")) {
                        const alias = v.slice("model:".length);
                        setSelectedTranscribeRouteId("");
                        setTranscribeModel(alias);
                      } else {
                        setSelectedTranscribeRouteId(v);
                        const r = dropdownGroups.routes.find((x) => x.id === v);
                        if (r) setTranscribeModel(r.model_alias);
                      }
                    }}
                  >
                    <SelectTrigger className="mt-1 font-mono text-xs">
                      <SelectValue placeholder="pick a route…" />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value="_AUTO_" className="font-mono text-xs">
                        auto · alias → priority 0
                      </SelectItem>
                      <SelectItem value="_MANUAL_" className="font-mono text-xs">
                        type alias manually
                      </SelectItem>
                      {dropdownGroups.routes.length > 0 && (
                        <>
                          <SelectSeparator />
                          <SelectGroup>
                            <SelectLabel className="font-mono text-[9px] uppercase tracking-wider">
                              explicit routes ({dropdownGroups.routes.length})
                            </SelectLabel>
                            {dropdownGroups.routes.map((r) => (
                              <SelectItem key={r.id} value={r.id} className="font-mono text-xs">
                                {r.model_alias} · p{r.priority} · {r.provider_slug}/
                                {r.credential_label ?? "?"}
                                {r.is_blocked ? " ⊘blocked" : ""}
                              </SelectItem>
                            ))}
                          </SelectGroup>
                        </>
                      )}
                      {dropdownGroups.synthetic.length > 0 && (
                        <>
                          <SelectSeparator />
                          <SelectGroup>
                            <SelectLabel className="font-mono text-[9px] uppercase tracking-wider">
                              models w/ synthetic route ({dropdownGroups.synthetic.length})
                            </SelectLabel>
                            {dropdownGroups.synthetic.map((m) => (
                              <SelectItem
                                key={`model:${m.alias}`}
                                value={`model:${m.alias}`}
                                className="font-mono text-xs"
                              >
                                {m.alias} · → {m.provider_slug} (provider default cred)
                              </SelectItem>
                            ))}
                          </SelectGroup>
                        </>
                      )}
                      {dropdownGroups.orphans.length > 0 && (
                        <>
                          <SelectSeparator />
                          <SelectGroup>
                            <SelectLabel className="font-mono text-[9px] uppercase tracking-wider text-destructive">
                              orphan ({dropdownGroups.orphans.length}) · no cred for provider
                            </SelectLabel>
                            {dropdownGroups.orphans.map((m) => (
                              <SelectItem
                                key={`orphan:${m.alias}`}
                                value={`model:${m.alias}`}
                                disabled
                                className="font-mono text-xs opacity-60"
                              >
                                {m.alias} · {m.provider_slug} (no active cred)
                              </SelectItem>
                            ))}
                          </SelectGroup>
                        </>
                      )}
                    </SelectContent>
                  </Select>
                  {(selectedTranscribeRouteId === "" || selectedTranscribeRouteId === "__MANUAL__") && (
                    <Input
                      value={transcribeModel}
                      onChange={(e) => setTranscribeModel(e.target.value)}
                      placeholder="whisper-1"
                      className="mt-2 font-mono text-xs"
                    />
                  )}
                </div>
                <div className="flex items-end">
                  <Button
                    onClick={onTranscribe}
                    disabled={transcribe.isPending || !transcribeModel || !transcribeFile}
                    size="sm"
                  >
                    <Activity className={`mr-1 h-3 w-3 ${transcribe.isPending ? "animate-pulse" : ""}`} />
                    {transcribe.isPending ? "firing…" : "fire"}
                  </Button>
                </div>
              </div>
              <div className="mt-3 grid gap-3 lg:grid-cols-2">
                <div>
                  <Label className="font-mono text-[10px] uppercase tracking-wider">
                    language hint (ISO-639-1, optional)
                  </Label>
                  <Input
                    value={transcribeLang}
                    onChange={(e) => setTranscribeLang(e.target.value)}
                    placeholder="fr / en / es"
                    className="mt-1 font-mono text-xs"
                  />
                </div>
              </div>

              {transcribeResult && (
                <div
                  className={`mt-3 rounded-md border p-3 font-mono text-[11px] ${
                    transcribeResult.ok
                      ? "border-border"
                      : "border-destructive/40 bg-destructive/5"
                  }`}
                >
                  {transcribeResult.ok ? (
                    <>
                      <div className="mb-2 flex flex-wrap items-center gap-2">
                        <Badge variant="secondary" className="font-mono text-[9px]">OK</Badge>
                        <span className="text-muted-foreground">{transcribeResult.latency_ms}ms</span>
                        {transcribeResult.duration_seconds !== undefined && (
                          <>
                            <span className="text-muted-foreground">·</span>
                            <span>{transcribeResult.duration_seconds.toFixed(1)}s audio</span>
                          </>
                        )}
                        {transcribeResult.served_by && (
                          <>
                            <span className="text-muted-foreground">·</span>
                            <Badge variant="outline" className="font-mono text-[9px]">
                              served_by={transcribeResult.served_by}
                            </Badge>
                          </>
                        )}
                      </div>
                      <pre className="whitespace-pre-wrap text-foreground">
                        {transcribeResult.text || "(empty)"}
                      </pre>
                    </>
                  ) : (
                    <>
                      <div className="mb-1 flex flex-wrap items-center gap-2">
                        <Badge variant="destructive" className="font-mono text-[9px]">FAIL</Badge>
                        {transcribeResult.upstream_status !== undefined && transcribeResult.upstream_status > 0 && (
                          <Badge variant="outline" className="font-mono text-[9px]">
                            HTTP {transcribeResult.upstream_status}
                          </Badge>
                        )}
                        {transcribeResult.error_class && (
                          <Badge variant="outline" className="font-mono text-[9px]">
                            {transcribeResult.error_class}
                          </Badge>
                        )}
                      </div>
                      {transcribeResult.error_hint && (
                        <p className="mb-1 text-muted-foreground">{transcribeResult.error_hint}</p>
                      )}
                      <pre className="whitespace-pre-wrap break-all">{transcribeResult.error}</pre>
                    </>
                  )}
                </div>
              )}
            </>
          )}
        </Card>
      </div>
    </PageContainer>
  );
}

function Card({
  title,
  subtitle,
  children,
  icon,
  className = "",
}: {
  title: string;
  subtitle?: string;
  children: React.ReactNode;
  icon?: React.ReactNode;
  className?: string;
}) {
  return (
    <div className={`surface rounded-lg p-4 ${className}`}>
      <div className="mb-3">
        <div className="flex items-center gap-1.5 font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
          {icon}
          <span>{title}</span>
        </div>
        {subtitle && (
          <div className="mt-0.5 text-[10px] text-muted-foreground/70">{subtitle}</div>
        )}
      </div>
      {children}
    </div>
  );
}

function Loading() {
  return <div className="py-2 text-center font-mono text-[11px] text-muted-foreground">loading…</div>;
}

function ErrorPanel({ err }: { err: unknown }) {
  return (
    <pre className="whitespace-pre-wrap break-all rounded-md border border-destructive/40 bg-destructive/5 p-2 font-mono text-[11px]">
      {errMsg(err)}
    </pre>
  );
}

function errMsg(e: unknown): string {
  if (e instanceof GatewayApiError) {
    if (typeof e.detail === "string") return `${e.status}: ${e.detail}`;
    return `${e.status}: ${JSON.stringify(e.detail)}`;
  }
  if (e instanceof Error) return e.message;
  return String(e);
}
