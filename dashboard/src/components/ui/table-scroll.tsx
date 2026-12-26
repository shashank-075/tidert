import * as React from "react";
import { cn } from "@/lib/utils";

interface TableScrollProps extends React.HTMLAttributes<HTMLDivElement> {
  maxHeight?: string;
  surface?: boolean;
}

export function TableScroll({
  className,
  maxHeight,
  surface = true,
  children,
  ...rest
}: TableScrollProps) {
  const ref = React.useRef<HTMLDivElement>(null);
  const [overflowLeft, setOverflowLeft] = React.useState(false);
  const [overflowRight, setOverflowRight] = React.useState(false);

  React.useEffect(() => {
    const el = ref.current;
    if (!el) return;
    const update = () => {
      setOverflowLeft(el.scrollLeft > 4);
      setOverflowRight(el.scrollLeft + el.clientWidth < el.scrollWidth - 4);
    };
    update();
    el.addEventListener("scroll", update, { passive: true });
    const ro = new ResizeObserver(update);
    ro.observe(el);
    return () => {
      el.removeEventListener("scroll", update);
      ro.disconnect();
    };
  }, [children]);

  return (
    <div className={cn("relative", surface && "surface rounded-xl", className)}>
      <div
        ref={ref}
        className="overflow-auto"
        style={maxHeight ? { maxHeight } : undefined}
        {...rest}
      >
        {children}
      </div>
      <div
        aria-hidden
        className={cn(
          "pointer-events-none absolute inset-y-0 left-0 w-6 bg-gradient-to-r from-background to-transparent transition-opacity duration-150",
          overflowLeft ? "opacity-100" : "opacity-0",
        )}
      />
      <div
        aria-hidden
        className={cn(
          "pointer-events-none absolute inset-y-0 right-0 w-6 bg-gradient-to-l from-background to-transparent transition-opacity duration-150",
          overflowRight ? "opacity-100" : "opacity-0",
        )}
      />
    </div>
  );
}
