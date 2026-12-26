import { useState } from "react";
import { Plus, Save, Trash2 } from "lucide-react";
import { PageContainer, SectionHeader } from "@/components/admin/Primitives";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Switch } from "@/components/ui/switch";
import {
  Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger,
} from "@/components/ui/dialog";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
  AlertDialogTrigger,
} from "@/components/ui/alert-dialog";
import { toast } from "sonner";
import {
  useCredentialCategories,
  useCreateCredentialCategory,
  usePatchCredentialCategory,
  useDeleteCredentialCategory,
  type CredentialCategory,
  type CredentialCategoryInput,
} from "@/lib/api/categories";
import { GatewayApiError } from "@/lib/api/client";

/**
 * Credential Categories. Every credential carries a category tag; plans
 * whitelist categories via allowed_categories. Each category also owns a
 * 4-knob failure policy applied by the chat dispatcher on every upstream
 * error:
 *   - fails_before_block: how many fails before the picker blocks the cred
 *   - default_cooldown_s: how long blocked credentials stay blocked
 *   - max_attempts:       how far the dispatcher cascades within the tier
 */
export default function CategoriesPage() {
  const q = useCredentialCategories();
  const rows = q.data?.rows ?? [];

  return (
    <PageContainer>
      <SectionHeader
        title="Categories"
        description="Credential tiers and how each handles failures."
        docs="models-and-routing#categories"
        action={<CreateCategoryButton />}
      />

      {q.isLoading ? (
        <div className="surface rounded-xl p-6 text-sm text-muted-foreground">
          Loading categories…
        </div>
      ) : rows.length === 0 ? (
        <div className="surface rounded-xl p-12 text-center text-sm text-muted-foreground">
          No categories yet. Create one to start gating credentials by tier.
        </div>
      ) : (
        <div className="mt-4 surface rounded-xl">
          <div className="grid grid-cols-[1.4fr_2fr_repeat(3,_minmax(0,_1fr))_auto] items-center gap-3 border-b border-border px-4 py-3 text-xs font-medium text-muted-foreground">
            <div>slug · name</div>
            <div>description</div>
            <div className="text-right">fails before block</div>
            <div className="text-right">cooldown (s)</div>
            <div className="text-right">max attempts</div>
            <div className="text-right">actions</div>
          </div>
          {rows.map((c) => (
            <CategoryRow key={c.slug} cat={c} />
          ))}
        </div>
      )}

      <div className="mt-6 surface rounded-xl p-4 text-xs text-muted-foreground space-y-2">
        <p className="font-semibold text-foreground">How this interacts with the chat path</p>
        <ul className="list-disc list-inside space-y-1">
          <li>
            <b>fails_before_block=1</b> (free default) means the credential is marked blocked on the FIRST upstream error. Pair with a short cooldown so the fast-lane prober (every 5s) can lift it back as soon as the rate window opens.
          </li>
          <li>
            <b>max_attempts=10</b> (free default) lets the cascade walk up to 10 alternates in this tier before giving up. With 50 free routes wired, the caller never sees the underlying 429.
          </li>
          <li>
            Changes take effect across every gateway instance within ~100 ms via the cluster_sync NOTIFY.
          </li>
        </ul>
      </div>
    </PageContainer>
  );
}

function CategoryRow({ cat }: { cat: CredentialCategory }) {
  const patch = usePatchCredentialCategory();
  const del = useDeleteCredentialCategory();
  const [editing, setEditing] = useState(false);

  const onDelete = async () => {
    try {
      await del.mutateAsync(cat.slug);
      toast.success(`Category ${cat.slug} deleted`);
    } catch (e) {
      toast.error(`Delete failed: ${errMsg(e)}`);
    }
  };

  return (
    <div className="grid grid-cols-[1.4fr_2fr_repeat(3,_minmax(0,_1fr))_auto] items-center gap-3 border-b border-border px-4 py-3 hover:bg-secondary/30 last:border-b-0">
      <div className="min-w-0">
        <code className="font-mono text-xs">{cat.slug}</code>
        <div className="text-sm font-medium truncate">{cat.name}</div>
      </div>
      <div className="text-xs text-muted-foreground truncate" title={cat.description}>
        {cat.description || <span className="italic">(no description)</span>}
      </div>
      <div className="text-right text-sm tabular-nums">
        {cat.fails_before_block}
        {cat.fails_before_block === 1 && (
          <span className="ml-1 text-xs text-warning">fail-fast</span>
        )}
      </div>
      <div className="text-right text-sm tabular-nums">{cat.default_cooldown_s}s</div>
      <div className="text-right text-sm tabular-nums">{cat.max_attempts}</div>
      <div className="flex items-center justify-end gap-1">
        <Dialog open={editing} onOpenChange={setEditing}>
          <DialogTrigger asChild>
            <Button size="sm" variant="ghost" className="h-7">edit</Button>
          </DialogTrigger>
          <EditCategoryDialog
            cat={cat}
            onClose={() => setEditing(false)}
            onSave={async (input) => {
              try {
                await patch.mutateAsync({ slug: cat.slug, ...input });
                toast.success(`Updated ${cat.slug}`);
                setEditing(false);
              } catch (e) {
                toast.error(`Save failed: ${errMsg(e)}`);
              }
            }}
          />
        </Dialog>
        <AlertDialog>
          <AlertDialogTrigger asChild>
            <Button
              size="icon"
              variant="ghost"
              className="h-7 w-7 text-destructive hover:text-destructive"
              aria-label={`Delete category ${cat.slug}`}
              title={`Delete category ${cat.slug}`}
            >
              <Trash2 className="h-3.5 w-3.5" />
            </Button>
          </AlertDialogTrigger>
          <AlertDialogContent>
            <AlertDialogHeader>
              <AlertDialogTitle>Delete category {cat.slug}?</AlertDialogTitle>
              <AlertDialogDescription>
                Credentials currently tagged with this slug will be set to uncategorised (visible only to plans without an allowed_categories whitelist). Plans that reference this slug in their allowed_categories keep the stale entry harmlessly. No request data is touched.
              </AlertDialogDescription>
            </AlertDialogHeader>
            <AlertDialogFooter>
              <AlertDialogCancel>Cancel</AlertDialogCancel>
              <AlertDialogAction onClick={onDelete} className="bg-destructive hover:bg-destructive/90">
                Delete
              </AlertDialogAction>
            </AlertDialogFooter>
          </AlertDialogContent>
        </AlertDialog>
      </div>
    </div>
  );
}

function CreateCategoryButton() {
  const [open, setOpen] = useState(false);
  const create = useCreateCredentialCategory();
  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogTrigger asChild>
        <Button size="sm">
          <Plus className="mr-1 h-3.5 w-3.5" /> New category
        </Button>
      </DialogTrigger>
      <EditCategoryDialog
        cat={null}
        onClose={() => setOpen(false)}
        onSave={async (input) => {
          try {
            await create.mutateAsync(input as CredentialCategoryInput);
            toast.success(`Created ${input.slug}`);
            setOpen(false);
          } catch (e) {
            toast.error(`Create failed: ${errMsg(e)}`);
          }
        }}
      />
    </Dialog>
  );
}

function EditCategoryDialog({
  cat,
  onClose,
  onSave,
}: {
  cat: CredentialCategory | null;
  onClose: () => void;
  onSave: (input: CredentialCategoryInput) => Promise<void>;
}) {
  const isCreate = cat === null;
  const [slug, setSlug] = useState(cat?.slug ?? "");
  const [name, setName] = useState(cat?.name ?? "");
  const [description, setDescription] = useState(cat?.description ?? "");
  const [displayOrder, setDisplayOrder] = useState<string>(String(cat?.display_order ?? 100));
  const [failsBeforeBlock, setFailsBeforeBlock] = useState<string>(String(cat?.fails_before_block ?? 3));
  const [defaultCooldownS, setDefaultCooldownS] = useState<string>(String(cat?.default_cooldown_s ?? 30));
  const [maxAttempts, setMaxAttempts] = useState<string>(String(cat?.max_attempts ?? 3));
  const [firstTokenMs, setFirstTokenMs] = useState<string>(String(cat?.first_token_timeout_ms ?? 30000));
  const [responseMs, setResponseMs] = useState<string>(String(cat?.response_timeout_ms ?? 300000));
  const [autoRace, setAutoRace] = useState<boolean>(cat?.auto_race ?? false);
  const [raceAfterMs, setRaceAfterMs] = useState<string>(String(cat?.race_after_ms ?? 0));
  const [maxInflight, setMaxInflight] = useState<string>(String(cat?.max_inflight ?? 0));
  const [authBlockS, setAuthBlockS] = useState<string>(String(cat?.auth_block_s ?? 300));
  const [creditBlockS, setCreditBlockS] = useState<string>(String(cat?.out_of_credit_block_s ?? 3600));
  const num = (v: string, d: number) => (v.trim() === "" || Number.isNaN(Number(v)) ? d : Number(v));

  const valid = slug.match(/^[a-z0-9_-]{1,32}$/) && name.length > 0;

  return (
    <DialogContent className="max-w-lg">
      <DialogHeader>
        <DialogTitle>{isCreate ? "New category" : `Edit ${cat?.slug}`}</DialogTitle>
        <DialogDescription>
          {isCreate
            ? "Define a new credential tier. Plans whitelist categories to scope which credentials each user can reach."
            : "Update the tier label or its failure policy (fails-before-block, cooldown, max attempts)."}
        </DialogDescription>
      </DialogHeader>
      <div className="grid gap-4">
        <div>
          <Label className="text-xs">Slug</Label>
          <Input
            value={slug}
            onChange={(e) => setSlug(e.target.value)}
            placeholder="free, pro, enterprise…"
            disabled={!isCreate}
            className="mt-1 font-mono text-sm"
          />
          <p className="mt-1 text-xs text-muted-foreground">
            lowercase, digits, _, - (max 32). Immutable once created.
          </p>
        </div>
        <div>
          <Label className="text-xs">Name</Label>
          <Input value={name} onChange={(e) => setName(e.target.value)} className="mt-1 text-sm" />
        </div>
        <div>
          <Label className="text-xs">Description</Label>
          <Input value={description} onChange={(e) => setDescription(e.target.value)} className="mt-1 text-sm" />
        </div>
        <div className="grid grid-cols-2 gap-3">
          <div>
            <Label className="text-xs">Display order</Label>
            <Input type="number" value={displayOrder} onChange={(e) => setDisplayOrder(e.target.value)} className="mt-1 font-mono text-sm" />
          </div>
          <div>
            <Label className="text-xs">Fails before block</Label>
            <Input type="number" min={1} max={100} value={failsBeforeBlock} onChange={(e) => setFailsBeforeBlock(e.target.value)} className="mt-1 font-mono text-sm" />
            <p className="mt-1 text-xs text-muted-foreground">1 = fail-fast (free tier)</p>
          </div>
          <div>
            <Label className="text-xs">Default cooldown (s)</Label>
            <Input type="number" min={1} max={86400} value={defaultCooldownS} onChange={(e) => setDefaultCooldownS(e.target.value)} className="mt-1 font-mono text-sm" />
          </div>
          <div>
            <Label className="text-xs">Max attempts</Label>
            <Input type="number" min={1} max={50} value={maxAttempts} onChange={(e) => setMaxAttempts(e.target.value)} className="mt-1 font-mono text-sm" />
            <p className="mt-1 text-xs text-muted-foreground">How far to cascade in tier</p>
          </div>
          <div>
            <Label className="text-xs">First token timeout (ms)</Label>
            <Input type="number" min={0} max={600000} value={firstTokenMs} onChange={(e) => setFirstTokenMs(e.target.value)} className="mt-1 font-mono text-sm" />
            <p className="mt-1 text-[10px] text-muted-foreground">Streams. 0 = no limit</p>
          </div>
          <div>
            <Label className="text-xs">Response timeout (ms)</Label>
            <Input type="number" min={1000} value={responseMs} onChange={(e) => setResponseMs(e.target.value)} className="mt-1 font-mono text-sm" />
            <p className="mt-1 text-[10px] text-muted-foreground">Calls not streamed</p>
          </div>
          <div>
            <Label className="text-xs">Race after (ms)</Label>
            <Input type="number" min={0} max={600000} value={raceAfterMs} onChange={(e) => setRaceAfterMs(e.target.value)} disabled={!autoRace} className="mt-1 font-mono text-sm" />
            <div className="mt-1.5 flex items-center gap-2">
              <Switch checked={autoRace} onCheckedChange={setAutoRace} aria-label="Race routes" />
              <span className="text-[10px] text-muted-foreground">Race routes</span>
            </div>
          </div>
          <div>
            <Label className="text-xs">Calls at once per key</Label>
            <Input type="number" min={0} max={100000} value={maxInflight} onChange={(e) => setMaxInflight(e.target.value)} className="mt-1 font-mono text-sm" />
            <p className="mt-1 text-[10px] text-muted-foreground">0 = no limit</p>
          </div>
          <div>
            <Label className="text-xs">Refused key set aside (s)</Label>
            <Input type="number" min={1} max={604800} value={authBlockS} onChange={(e) => setAuthBlockS(e.target.value)} className="mt-1 font-mono text-sm" />
          </div>
          <div>
            <Label className="text-xs">Out of credit set aside (s)</Label>
            <Input type="number" min={1} max={604800} value={creditBlockS} onChange={(e) => setCreditBlockS(e.target.value)} className="mt-1 font-mono text-sm" />
          </div>
        </div>
      </div>
      <DialogFooter>
        <Button variant="ghost" onClick={onClose}>Cancel</Button>
        <Button
          disabled={!valid}
          onClick={() =>
            onSave({
              slug,
              name,
              description,
              display_order: Number(displayOrder) || 100,
              fails_before_block: Number(failsBeforeBlock) || 3,
              default_cooldown_s: Number(defaultCooldownS) || 30,
              max_attempts: Number(maxAttempts) || 3,
              auto_race: autoRace,
              first_token_timeout_ms: num(firstTokenMs, 30000),
              response_timeout_ms: num(responseMs, 300000),
              race_after_ms: num(raceAfterMs, 0),
              max_inflight: num(maxInflight, 0),
              auth_block_s: num(authBlockS, 300),
              out_of_credit_block_s: num(creditBlockS, 3600),
            })
          }
        >
          <Save className="mr-1 h-3.5 w-3.5" /> Save
        </Button>
      </DialogFooter>
    </DialogContent>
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
