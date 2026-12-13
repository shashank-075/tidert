import { useState } from "react";
import { Link } from "react-router-dom";
import { BellRing, Check, Pencil, Plus, RefreshCw, Send, Trash2 } from "lucide-react";
import { toast } from "sonner";
import { PageContainer, SectionHeader } from "@/components/admin/Primitives";
import { Pager } from "@/components/admin/Pager";
import { TableEmpty, TableError, TableLoading } from "@/components/admin/TableStates";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Switch } from "@/components/ui/switch";
import {
  useAddChannel, useAddRule, useAlertEvents, useAlerts, useCheckRule, useDeleteChannel, useDeleteRule, useTestChannel, useUpdateRule,
  type AlertChannel, type AlertKind, type AlertRule, type ChannelKind, type RuleInput,
} from "@/lib/api/alerts";
import { useUsageByApp } from "@/lib/api/usage";
import { cn } from "@/lib/utils";

const KINDS: { value: AlertKind; label: string; unit: string; help: string; needsTraces: boolean }[] = [
  { value: "failures", label: "Failed steps", unit: "failed steps", help: "Tool calls, model calls and turns that ended on an error.", needsTraces: true },
  { value: "reports", label: "Problems agents report", unit: "reports", help: "Each problem an agent reports with report_problem. Every new report is told while the rule is firing.", needsTraces: true },
  { value: "bad_feedback", label: "Bad ratings", unit: "bad ratings", help: "Ratings of -1 your application sends to /v1/feedback. Every new one is told while the rule is firing.", needsTraces: true },
  { value: "cost", label: "Spend", unit: "USD", help: "What model calls cost, from the gateway's usage records.", needsTraces: false },
];

const CHANNELS: { value: ChannelKind; label: string; secret: string; placeholder: string; help: string }[] = [
  { value: "slack", label: "Slack", secret: "Incoming webhook URL", placeholder: "https://hooks.slack.com/services/…", help: "Create an incoming webhook for the channel in Slack and paste its URL." },
  { value: "telegram", label: "Telegram", secret: "Bot token", placeholder: "123456:ABC…", help: "Create a bot with BotFather, add it to the group, and give the group's chat id (it starts with -100 for groups)." },
  { value: "webhook", label: "Webhook", secret: "URL", placeholder: "https://example.com/alerts", help: "The gateway POSTs JSON: rule, state, value, threshold, window, text, link and examples (trace, user, app)." },
];

const kindOf = (k: string) => KINDS.find((x) => x.value === k) ?? KINDS[0];
const errText = (e: unknown) => (e instanceof Error ? e.message : "The gateway did not answer.");

function windowLabel(min: number) {
  if (min % 1440 === 0) return `${min / 1440} day${min === 1440 ? "" : "s"}`;
  if (min % 60 === 0) return `${min / 60} hour${min === 60 ? "" : "s"}`;
  return `${min} min`;
}

function condition(r: Pick<AlertRule, "kind" | "threshold" | "window_minutes" | "app_id">) {
  const amount = r.kind === "cost" ? `$${r.threshold}` : `${r.threshold} ${kindOf(r.kind).unit}`;
  return `${amount} or more in ${windowLabel(r.window_minutes)}${r.app_id ? ` · ${r.app_id}` : ""}`;
}

const current = (r: AlertRule) => (r.kind === "cost" ? `$${r.value.toFixed(2)}` : String(Math.round(r.value)));

function StateBadge({ r }: { r: AlertRule }) {
  if (!r.enabled) return <span className="rounded-full bg-muted px-2 py-0.5 text-[11px] text-muted-foreground">off</span>;
  if (r.state === "firing") return <span className="rounded-full bg-destructive/15 px-2 py-0.5 text-[11px] font-medium text-destructive">firing</span>;
  return <span className="rounded-full bg-emerald-500/15 px-2 py-0.5 text-[11px] text-emerald-400">ok</span>;
}

const field = "h-9 w-full rounded-md border border-input bg-background px-2.5 text-sm";
const labelCls = "mb-1 block text-xs font-medium text-muted-foreground";

function RuleDialog({ open, onOpenChange, rule, channels, apps }: { open: boolean; onOpenChange: (o: boolean) => void; rule?: AlertRule; channels: AlertChannel[]; apps: string[] }) {
  const add = useAddRule();
  const update = useUpdateRule();
  const [v, setV] = useState<RuleInput>(() =>
    rule
      ? { name: rule.name, kind: rule.kind, threshold: rule.threshold, window_minutes: rule.window_minutes, channel_id: rule.channel_id, repeat_minutes: rule.repeat_minutes, app_id: rule.app_id ?? "" }
      : { name: "", kind: "failures", threshold: 5, window_minutes: 15, channel_id: channels[0]?.id ?? 0, repeat_minutes: 0, app_id: "" },
  );
  const set = <K extends keyof RuleInput>(k: K, x: RuleInput[K]) => setV((p) => ({ ...p, [k]: x }));
  const busy = add.isPending || update.isPending;
  const error = add.error ?? update.error;
  const save = () => {
    const done = { onSuccess: () => { toast.success(rule ? "Rule saved" : "Rule added"); onOpenChange(false); } };
    if (rule) update.mutate({ id: rule.id, ...v }, done);
    else add.mutate(v, done);
  };
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{rule ? "Edit the rule" : "New alert rule"}</DialogTitle>
          <DialogDescription>The gateway checks the rule in the background and tells the channel when it crosses the threshold, and again when it is back under.</DialogDescription>
        </DialogHeader>
        <form id="rule-form" className="space-y-3" onSubmit={(e) => { e.preventDefault(); save(); }}>
          <div>
            <label htmlFor="rule-name" className={labelCls}>Name</label>
            <input id="rule-name" className={field} value={v.name} maxLength={120} onChange={(e) => set("name", e.target.value)} placeholder="Tools failing in support" required />
          </div>
          <div>
            <label htmlFor="rule-kind" className={labelCls}>Watch</label>
            <select id="rule-kind" className={field} value={v.kind} onChange={(e) => set("kind", e.target.value as AlertKind)}>
              {KINDS.map((k) => <option key={k.value} value={k.value}>{k.label}</option>)}
            </select>
            <p className="mt-1 text-xs text-muted-foreground">{kindOf(v.kind).help}</p>
          </div>
          <div className="grid grid-cols-2 gap-3">
            <div>
              <label htmlFor="rule-threshold" className={labelCls}>Threshold ({v.kind === "cost" ? "USD" : kindOf(v.kind).unit})</label>
              <input id="rule-threshold" type="number" min={v.kind === "cost" ? 0.01 : 1} step={v.kind === "cost" ? 0.01 : 1} className={field} value={v.threshold} onChange={(e) => set("threshold", Number(e.target.value))} required />
            </div>
            <div>
              <label htmlFor="rule-window" className={labelCls}>Over the last (minutes)</label>
              <input id="rule-window" type="number" min={1} className={field} value={v.window_minutes} onChange={(e) => set("window_minutes", Number(e.target.value))} required />
            </div>
          </div>
          <div className="grid grid-cols-2 gap-3">
            <div>
              <label htmlFor="rule-app" className={labelCls}>Only this app (optional)</label>
              <input id="rule-app" list="alert-apps" className={field} value={v.app_id} onChange={(e) => set("app_id", e.target.value.trim())} placeholder="every app" />
              <datalist id="alert-apps">{apps.map((a) => <option key={a} value={a} />)}</datalist>
            </div>
            <div>
              <label htmlFor="rule-repeat" className={labelCls}>Remind every (minutes, 0 = never)</label>
              <input id="rule-repeat" type="number" min={0} className={field} value={v.repeat_minutes} onChange={(e) => set("repeat_minutes", Number(e.target.value))} />
            </div>
          </div>
          <div>
            <label htmlFor="rule-channel" className={labelCls}>Tell</label>
            <select id="rule-channel" className={field} value={v.channel_id} onChange={(e) => set("channel_id", Number(e.target.value))}>
              {channels.map((c) => <option key={c.id} value={c.id}>{c.name} ({c.kind})</option>)}
            </select>
          </div>
          {error && <p className="text-sm text-destructive">{errText(error)}</p>}
        </form>
        <DialogFooter>
          <Button variant="ghost" onClick={() => onOpenChange(false)}>Cancel</Button>
          <Button type="submit" form="rule-form" disabled={busy || !v.name.trim() || !v.channel_id}>{rule ? "Save" : "Add rule"}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

/** forRule: opened from New rule with no channel yet; onAdded then opens the rule on the new channel. */
function ChannelDialog({ open, onOpenChange, forRule = false, onAdded }: { open: boolean; onOpenChange: (o: boolean) => void; forRule?: boolean; onAdded?: (c: AlertChannel) => void }) {
  const add = useAddChannel();
  const [kind, setKind] = useState<ChannelKind>("slack");
  const [name, setName] = useState("");
  const [secret, setSecret] = useState("");
  const [target, setTarget] = useState("");
  const c = CHANNELS.find((x) => x.value === kind)!;
  const save = () =>
    add.mutate({ name, kind, secret, target: kind === "telegram" ? target : "" }, {
      onSuccess: (created) => {
        toast.success(forRule ? "Channel added: now set the rule" : "Channel added: send a test to check it");
        setName(""); setSecret(""); setTarget(""); onOpenChange(false);
        onAdded?.(created);
      },
    });
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>Add a channel</DialogTitle>
          <DialogDescription>
            {forRule ? "A rule tells a channel when it fires, so add the channel first; the rule opens next. " : "Where rules send their alerts. "}
            The URL or token is stored encrypted and never shown again.
          </DialogDescription>
        </DialogHeader>
        <form id="channel-form" className="space-y-3" onSubmit={(e) => { e.preventDefault(); save(); }}>
          <div role="radiogroup" aria-label="Kind" className="flex gap-2">
            {CHANNELS.map((x) => (
              <button key={x.value} type="button" role="radio" aria-checked={kind === x.value} onClick={() => setKind(x.value)}
                className={cn("rounded-md border px-3 py-1.5 text-sm", kind === x.value ? "border-primary bg-primary/10 text-primary" : "border-border text-muted-foreground hover:text-foreground")}>
                {x.label}
              </button>
            ))}
          </div>
          <p className="text-xs text-muted-foreground">{c.help}</p>
          <div>
            <label htmlFor="channel-name" className={labelCls}>Name</label>
            <input id="channel-name" className={field} value={name} maxLength={80} onChange={(e) => setName(e.target.value)} placeholder="On-call team" required />
          </div>
          <div>
            <label htmlFor="channel-secret" className={labelCls}>{c.secret}</label>
            <input id="channel-secret" type="password" autoComplete="off" className={field} value={secret} onChange={(e) => setSecret(e.target.value)} placeholder={c.placeholder} required />
          </div>
          {kind === "telegram" && (
            <div>
              <label htmlFor="channel-target" className={labelCls}>Chat id</label>
              <input id="channel-target" className={field} value={target} onChange={(e) => setTarget(e.target.value)} placeholder="-1001234567890" required />
            </div>
          )}
          {add.error && <p className="text-sm text-destructive">{errText(add.error)}</p>}
        </form>
        <DialogFooter>
          <Button variant="ghost" onClick={() => onOpenChange(false)}>Cancel</Button>
          <Button type="submit" form="channel-form" disabled={add.isPending || !name.trim() || !secret.trim()}>Add channel</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

function ChannelRow({ c, used }: { c: AlertChannel; used: number }) {
  const test = useTestChannel();
  const del = useDeleteChannel();
  const result = test.data;
  return (
    <li className="flex flex-wrap items-center gap-3 px-4 py-2.5 text-sm">
      <span className="font-medium">{c.name}</span>
      <span className="rounded border border-border px-1.5 text-[11px] text-muted-foreground">{c.kind}</span>
      <span className="font-mono text-xs text-muted-foreground">{c.target ? `chat ${c.target} · ` : ""}{c.hint}</span>
      <span className="text-xs text-muted-foreground">{used ? `${used} rule${used > 1 ? "s" : ""}` : "no rule yet"}</span>
      <span className="ml-auto flex items-center gap-3 text-xs">
        {result && (result.delivered
          ? <span className="inline-flex items-center gap-1 text-emerald-400"><Check className="h-3.5 w-3.5" />Delivered</span>
          : <span className="max-w-md truncate text-destructive" title={result.error}>Not delivered: {result.error}</span>)}
        {test.error && <span className="text-destructive">{errText(test.error)}</span>}
        <Button size="sm" variant="outline" className="h-7" disabled={test.isPending} onClick={() => test.mutate(c.id)}><Send className="mr-1 h-3.5 w-3.5" />Send a test</Button>
        <Button size="icon" variant="ghost" className="h-7 w-7 text-muted-foreground hover:text-destructive" disabled={used > 0 || del.isPending}
          title={used ? "Rules still send here: move or delete them first" : "Delete the channel"} aria-label={`Delete channel ${c.name}`}
          onClick={() => del.mutate(c.id, { onError: (e) => toast.error(errText(e)) })}>
          <Trash2 className="h-3.5 w-3.5" />
        </Button>
      </span>
    </li>
  );
}

function RuleRow({ r, channel, onEdit }: { r: AlertRule; channel?: AlertChannel; onEdit: () => void }) {
  const update = useUpdateRule();
  const check = useCheckRule();
  const del = useDeleteRule();
  const [confirm, setConfirm] = useState(false);
  return (
    <tr className="border-b border-border/60 hover:bg-muted/30">
      <td className="px-3 py-2.5"><StateBadge r={r} /></td>
      <td className="px-3 py-2.5 font-medium">{r.name}<span className="block text-xs font-normal text-muted-foreground">{kindOf(r.kind).label}</span></td>
      <td className="px-3 py-2.5 text-sm">{condition(r)}</td>
      <td className={cn("px-3 py-2.5 font-mono text-sm tabular-nums", r.state === "firing" && r.enabled && "text-destructive")}>
        {r.checked_at ? current(r) : "—"}
        {r.checked_at && <span className="block font-sans text-[11px] text-muted-foreground">checked {new Date(r.checked_at).toLocaleTimeString()}</span>}
      </td>
      <td className="px-3 py-2.5 text-sm">{channel ? channel.name : <span className="text-destructive">missing channel</span>}</td>
      <td className="px-3 py-2.5 text-xs text-muted-foreground">{r.fired_at ? new Date(r.fired_at).toLocaleString() : "never"}</td>
      <td className="px-3 py-2.5">
        <div className="flex items-center justify-end gap-1">
          <Switch checked={r.enabled} aria-label={`Rule ${r.name} on`} onCheckedChange={(on) => update.mutate({ id: r.id, enabled: on })} />
          <Button size="icon" variant="ghost" className="h-7 w-7" title="Check now (tells the channel if it fires)" aria-label={`Check ${r.name} now`} disabled={check.isPending}
            onClick={() => check.mutate(r.id, { onError: (e) => toast.error(errText(e)) })}>
            <RefreshCw className={cn("h-3.5 w-3.5", check.isPending && "animate-spin")} />
          </Button>
          <Button size="icon" variant="ghost" className="h-7 w-7" aria-label={`Edit ${r.name}`} onClick={onEdit}><Pencil className="h-3.5 w-3.5" /></Button>
          {confirm ? (
            <>
              <Button size="sm" variant="destructive" className="h-7" onClick={() => del.mutate(r.id)}>Delete</Button>
              <Button size="sm" variant="ghost" className="h-7" onClick={() => setConfirm(false)}>Keep</Button>
            </>
          ) : (
            <Button size="icon" variant="ghost" className="h-7 w-7 text-muted-foreground hover:text-destructive" aria-label={`Delete ${r.name}`} onClick={() => setConfirm(true)}><Trash2 className="h-3.5 w-3.5" /></Button>
          )}
        </div>
      </td>
    </tr>
  );
}

const EVENT_LABEL: Record<string, string> = { fired: "Fired", new: "New records", still_firing: "Reminder", resolved: "Resolved" };

function History({ rules }: { rules: AlertRule[] }) {
  const [rule, setRule] = useState<number | undefined>(undefined);
  const [cursors, setCursors] = useState<string[]>([]);
  const q = useAlertEvents(rule, cursors.at(-1));
  const [open, setOpen] = useState<number | null>(null);
  const name = (id: number) => rules.find((r) => r.id === id)?.name ?? `rule ${id} (deleted)`;
  const items = q.data?.items ?? [];
  return (
    <section className="overflow-hidden rounded-xl border border-border bg-card">
      <div className="flex items-center justify-between border-b border-border px-4 py-2.5">
        <h3 className="text-sm font-medium">What was sent</h3>
        <select aria-label="Rule" value={rule ?? ""} onChange={(e) => { setRule(e.target.value ? Number(e.target.value) : undefined); setCursors([]); }} className="h-8 rounded-md border border-input bg-background px-2 text-xs">
          <option value="">Every rule</option>
          {rules.map((r) => <option key={r.id} value={r.id}>{r.name}</option>)}
        </select>
      </div>
      {q.isLoading ? <TableLoading rows={4} /> : q.error ? <TableError title="Could not load what was sent" onRetry={() => q.refetch()} /> : !items.length ? (
        <TableEmpty title="Nothing sent yet" description="Every alert a rule sends shows here, with what the channel answered." />
      ) : (
        <ul className="divide-y divide-border/60">
          {items.map((e) => (
            <li key={e.id} className="px-4 py-2 text-sm">
              <button type="button" className="flex w-full items-center gap-3 text-left" aria-expanded={open === e.id} onClick={() => setOpen(open === e.id ? null : e.id)}>
                <span className="w-40 shrink-0 text-xs tabular-nums text-muted-foreground">{new Date(e.at).toLocaleString()}</span>
                <span className={cn("w-24 shrink-0 text-xs", e.kind === "resolved" ? "text-emerald-400" : "text-destructive")}>{EVENT_LABEL[e.kind] ?? e.kind}</span>
                <span className="min-w-0 flex-1 truncate">{name(e.rule_id)}</span>
                {e.delivered ? <span className="text-xs text-muted-foreground">delivered</span> : <span className="max-w-xs truncate text-xs text-destructive" title={e.error}>not delivered: {e.error}</span>}
              </button>
              {open === e.id && <pre className="mt-2 whitespace-pre-wrap rounded-md bg-muted/40 p-3 font-mono text-xs">{e.message}</pre>}
            </li>
          ))}
        </ul>
      )}
      {(cursors.length > 0 || q.data?.next_before) && (
        <Pager page={cursors.length + 1} hasPrevious={cursors.length > 0} hasNext={!!q.data?.next_before} loading={q.isFetching}
          onPrevious={() => setCursors(cursors.slice(0, -1))} onNext={() => q.data?.next_before && setCursors([...cursors, q.data.next_before])} />
      )}
    </section>
  );
}

/** Alert rules, the channels they tell, and every alert sent. */
export default function Alerts() {
  const q = useAlerts();
  const apps = (useUsageByApp(30).data?.apps ?? []).map((a) => a.app_id).filter(Boolean);
  const [editing, setEditing] = useState<AlertRule | "new" | null>(null);
  const [addingChannel, setAddingChannel] = useState<false | "plain" | "rule">(false);
  const [added, setAdded] = useState<AlertChannel | null>(null);
  const d = q.data;
  const rules = d?.rules ?? [];
  const listed = d?.channels ?? [];
  const channels = added && !listed.some((c) => c.id === added.id) ? [added, ...listed] : listed;
  const newRule = () => (channels.length ? setEditing("new") : setAddingChannel("rule"));
  const firing = rules.filter((r) => r.enabled && r.state === "firing").length;
  return (
    <PageContainer>
      <SectionHeader label="Alerts" description="Tell your team when tools fail, agents get blocked, users rate answers badly or spend climbs." />
      {q.isLoading ? <TableLoading rows={6} /> : q.error ? <TableError title="Could not load the alerts" description={errText(q.error)} onRetry={() => q.refetch()} /> : d && (
        <div className="space-y-4">
          {d.interval_seconds === 0 && <p className="rounded-lg border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-sm text-amber-300">The gateway does not check rules on its own: TIDE_GATEWAY_ALERTS_INTERVAL_S is 0. Rules only run when you press Check now.</p>}
          {!d.traces_enabled && <p className="rounded-lg border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-sm text-amber-300">Traces are off on this gateway (TIDE_GATEWAY_TRACES), so only spend rules have something to watch.</p>}
          {!d.dashboard_linked && <p className="text-xs text-muted-foreground">Set TIDE_GATEWAY_DASHBOARD_URL on the gateway so each alert links to the trace behind it.</p>}

          <section className="overflow-hidden rounded-xl border border-border bg-card">
            <div className="flex items-center justify-between border-b border-border px-4 py-2.5">
              <h3 className="text-sm font-medium">Rules {firing > 0 && <span className="ml-2 rounded-full bg-destructive/15 px-2 py-0.5 text-[11px] text-destructive">{firing} firing</span>}</h3>
              <Button size="sm" disabled={!channels.length && !d.can_add_channels} title={channels.length || d.can_add_channels ? undefined : "Set TIDE_GATEWAY_MASTER_KEY on the gateway to add a channel"} onClick={newRule}><Plus className="mr-1 h-4 w-4" />New rule</Button>
            </div>
            {!rules.length ? (
              <TableEmpty title="No rule yet" description={channels.length ? "Add a rule: for example, 5 failed steps in 15 minutes, or any problem an agent reports." : "Press New rule: it asks first for the channel to tell (Slack, Telegram or a webhook)."} />
            ) : (
              <table className="w-full text-sm">
                <thead className="text-left text-xs text-muted-foreground">
                  <tr className="border-b border-border">
                    <th className="w-20 px-3 py-2 font-normal">State</th>
                    <th className="px-3 py-2 font-normal">Rule</th>
                    <th className="px-3 py-2 font-normal">Fires at</th>
                    <th className="w-28 px-3 py-2 font-normal">Now</th>
                    <th className="px-3 py-2 font-normal">Tells</th>
                    <th className="w-44 px-3 py-2 font-normal">Last fired</th>
                    <th className="w-48 px-3 py-2" />
                  </tr>
                </thead>
                <tbody>{rules.map((r) => <RuleRow key={r.id} r={r} channel={channels.find((c) => c.id === r.channel_id)} onEdit={() => setEditing(r)} />)}</tbody>
              </table>
            )}
          </section>

          <section className="overflow-hidden rounded-xl border border-border bg-card">
            <div className="flex items-center justify-between border-b border-border px-4 py-2.5">
              <h3 className="text-sm font-medium">Channels</h3>
              <Button size="sm" variant="outline" disabled={!d.can_add_channels} title={d.can_add_channels ? undefined : "Set TIDE_GATEWAY_MASTER_KEY on the gateway"} onClick={() => setAddingChannel("plain")}><BellRing className="mr-1 h-4 w-4" />Add channel</Button>
            </div>
            {!d.can_add_channels && <p className="px-4 pt-3 text-sm text-amber-300">Channels keep their URL or token encrypted: set TIDE_GATEWAY_MASTER_KEY on the gateway to add one.</p>}
            {!channels.length ? <TableEmpty title="No channel yet" description="Slack, Telegram or any URL that takes a JSON POST." /> : (
              <ul className="divide-y divide-border/60">{channels.map((c) => <ChannelRow key={c.id} c={c} used={rules.filter((r) => r.channel_id === c.id).length} />)}</ul>
            )}
          </section>

          <History rules={rules} />
          <p className="text-xs text-muted-foreground">Failures and reports open in <Link to="/traces?view=failures" className="text-primary hover:underline">Traces › Failures</Link>, bad ratings in <Link to="/traces?view=feedback" className="text-primary hover:underline">Traces › Feedback</Link>.</p>
        </div>
      )}
      {editing && <RuleDialog key={editing === "new" ? "new" : editing.id} open onOpenChange={(o) => !o && setEditing(null)} rule={editing === "new" ? undefined : editing} channels={channels} apps={apps} />}
      <ChannelDialog key={addingChannel || "closed"} open={!!addingChannel} onOpenChange={(o) => !o && setAddingChannel(false)} forRule={addingChannel === "rule"}
        onAdded={(c) => { setAdded(c); if (addingChannel === "rule") setEditing("new"); }} />
    </PageContainer>
  );
}
