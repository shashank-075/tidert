import { Button } from "@/components/ui/button";

export function Pager({
  page,
  label,
  hasPrevious,
  hasNext,
  loading,
  onPrevious,
  onNext,
}: {
  page: number;
  label?: string;
  hasPrevious: boolean;
  hasNext: boolean;
  loading?: boolean;
  onPrevious: () => void;
  onNext: () => void;
}) {
  return (
    <div className="mt-3 flex items-center justify-between gap-2">
      <div className="text-xs text-muted-foreground">
        page {page}
        {label ? ` · ${label}` : ""}
      </div>
      <div className="flex gap-2">
        <Button variant="outline" size="sm" className="text-xs" disabled={!hasPrevious} onClick={onPrevious}>
          ← Previous
        </Button>
        <Button variant="outline" size="sm" className="text-xs" disabled={!hasNext || loading} onClick={onNext}>
          {loading ? "Loading…" : "Next →"}
        </Button>
      </div>
    </div>
  );
}
