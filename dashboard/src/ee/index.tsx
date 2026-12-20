import { Repeat } from "lucide-react";
import type { DashboardExtension } from "@/lib/extensions";
import Replays, { ReplayDetail } from "./pages/Replays";
import { ReplayDatasetAction } from "./pages/ReplayDatasetAction";
import { MarginCard } from "./components/MarginCard";
import { MarginField } from "./components/MarginField";

const enterprise: DashboardExtension = {
  routes: [
    { path: "/replays", element: <Replays /> },
    { path: "/replays/:id", element: <ReplayDetail /> },
  ],
  nav: [{ section: "Analyze", after: "Datasets", title: "Replays", url: "/replays", icon: Repeat }],
  datasetActions: [ReplayDatasetAction],
  modelPricing: {
    Field: MarginField,
    help: "Billed to your users = (tokens × multiplier at these prices, plus audio and searches) × (1 + margin), or what the provider charged × multiplier × (1 + margin). A negative margin is a discount.",
    fromRow: (row) => ({ markup_percent: row.markup_percent ?? null }),
    label: (row) => (row.markup_percent == null ? null : `${row.markup_percent > 0 ? "+" : ""}${row.markup_percent}%`),
    title: (row) => `margin: ${row.markup_percent == null ? "gateway default" : `${row.markup_percent}%`}`,
    exportColumns: [{ key: "markup_percent", label: "markup_percent" }],
  },
  usageCards: [MarginCard],
};

export default enterprise;
