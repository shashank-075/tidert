import type { ComponentType, ReactNode } from "react";
import type { LucideIcon } from "lucide-react";
import type { ModelInput, ModelRow } from "@/lib/api/config";
import type { UsageSummary } from "@/lib/api/types";

/** A page an extension adds to the dashboard. */
export interface ExtensionRoute {
  path: string;
  element: ReactNode;
}

/** A sidebar entry an extension adds, placed right after an existing entry of a section. */
export interface ExtensionNavItem {
  section: string;
  after: string;
  title: string;
  url: string;
  icon: LucideIcon;
}

/** An action an extension adds to a dataset's header. */
export type DatasetAction = ComponentType<{ dataset: number; name: string; disabled: boolean }>;

/** What an extension adds to the price a model is billed at. */
export interface ModelPricingExtension {
  /** The field shown next to the price multiplier in the model form. */
  Field: ComponentType<{ form: ModelInput; onChange: (patch: Partial<ModelInput>) => void }>;
  /** How the price billed is computed, shown under the fields. */
  help: string;
  /** The extension's part of an existing model, loaded in the form. */
  fromRow: (row: ModelRow) => Partial<ModelInput>;
  /** What the models table shows for a model; null when there is nothing. */
  label: (row: ModelRow) => string | null;
  /** The line added to the tooltip of the models table. */
  title: (row: ModelRow) => string;
  /** The columns added to the models export. */
  exportColumns: { key: keyof ModelRow; label: string }[];
}

/** A card an extension adds to the totals of the Usage page. */
export type UsageCard = ComponentType<{ totals: UsageSummary["totals"]; period: string }>;

/** What an optional part of the dashboard adds to it. */
export interface DashboardExtension {
  routes?: ExtensionRoute[];
  nav?: ExtensionNavItem[];
  datasetActions?: DatasetAction[];
  modelPricing?: ModelPricingExtension;
  usageCards?: UsageCard[];
}

const loaded = import.meta.glob<{ default: DashboardExtension }>("../ee/index.tsx", { eager: true });

/** The extensions present in this build; empty when src/ee is absent. */
export const extensions: DashboardExtension[] = Object.values(loaded).map((m) => m.default);

export const extensionRoutes: ExtensionRoute[] = extensions.flatMap((e) => e.routes ?? []);
export const extensionNav: ExtensionNavItem[] = extensions.flatMap((e) => e.nav ?? []);
export const datasetActions: DatasetAction[] = extensions.flatMap((e) => e.datasetActions ?? []);
export const modelPricing: ModelPricingExtension | undefined = extensions.find((e) => e.modelPricing)?.modelPricing;
export const usageCards: UsageCard[] = extensions.flatMap((e) => e.usageCards ?? []);
