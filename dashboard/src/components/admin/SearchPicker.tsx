import { useState } from "react";
import { Check, ChevronsUpDown } from "lucide-react";
import { cn } from "@/lib/utils";
import { Button } from "@/components/ui/button";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import {
  Command, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList,
} from "@/components/ui/command";

/**
 * Search-then-select combobox for filters where a raw id (user_id,
 * app_id, model...) means nothing to a human. `options` pairs the
 * underlying filter value with a human-readable label (e.g. email);
 * cmdk's built-in fuzzy filter searches by `label`, `onSelect` returns
 * `value`. Never use a free-text id field for something a person is
 * expected to look up by name/email instead.
 */
export function SearchPicker({
  label,
  placeholder,
  options,
  value,
  onSelect,
  width = "w-52",
  compact = false,
}: {
  label: string;
  placeholder: string;
  options: { value: string; label: string }[];
  value: string;
  onSelect: (v: string) => void;
  width?: string;
  /** In a toolbar: no label above, a lower button; the label stays for screen readers. */
  compact?: boolean;
}) {
  const [open, setOpen] = useState(false);
  const selected = options.find((o) => o.value === value);
  return (
    <div className={compact ? "flex" : "flex flex-col gap-1"}>
      <label className={compact ? "sr-only" : "font-mono text-[10px] uppercase tracking-wider text-muted-foreground"}>
        {label}
      </label>
      <Popover open={open} onOpenChange={setOpen}>
        <PopoverTrigger asChild>
          <Button
            variant="outline"
            role="combobox"
            aria-label={label}
            aria-expanded={open}
            className={`${compact ? "h-7" : "h-8"} ${width} justify-between font-mono text-xs font-normal`}
          >
            <span className="truncate">{selected ? selected.label : placeholder}</span>
            <ChevronsUpDown className="ml-2 h-3.5 w-3.5 shrink-0 opacity-50" />
          </Button>
        </PopoverTrigger>
        <PopoverContent className="w-64 p-0" align="start">
          <Command>
            <CommandInput placeholder={`Search ${label}...`} className="font-mono text-xs" />
            <CommandList>
              <CommandEmpty className="py-3 text-center text-xs text-muted-foreground">
                No {label} found.
              </CommandEmpty>
              <CommandGroup>
                {value && (
                  <CommandItem
                    value={`__clear_${label}`}
                    onSelect={() => { onSelect(""); setOpen(false); }}
                    className="text-xs italic text-muted-foreground"
                  >
                    Clear ({placeholder})
                  </CommandItem>
                )}
                {options.map((o) => (
                  <CommandItem
                    key={o.value}
                    value={o.label}
                    onSelect={() => { onSelect(o.value); setOpen(false); }}
                    className="font-mono text-xs"
                  >
                    <Check className={cn("mr-2 h-3.5 w-3.5", value === o.value ? "opacity-100" : "opacity-0")} />
                    <span className="truncate">{o.label}</span>
                  </CommandItem>
                ))}
              </CommandGroup>
            </CommandList>
          </Command>
        </PopoverContent>
      </Popover>
    </div>
  );
}
