import { LayoutDashboard } from "lucide-react";
import { cn } from "@/lib/utils";
import type { Section } from "./sections";

const navItem = "flex items-center gap-2 rounded-md px-2 py-1.5";

interface AppProps {
  readonly sections: readonly Section[];
}

/** The placeholder shell: the sidebar with the discovered sections and an empty overview. */
export function App({ sections }: AppProps) {
  return (
    <div className="flex min-h-svh">
      <aside className="flex w-64 shrink-0 flex-col gap-6 border-r bg-sidebar p-4 text-sidebar-foreground">
        <div className="px-2 font-semibold">kei-kun</div>
        <nav aria-label="Sections" className="flex flex-col gap-1">
          <span className={cn(navItem, "bg-sidebar-accent text-sidebar-accent-foreground")}>
            <LayoutDashboard aria-hidden className="size-4" />
            Overview
          </span>
          {sections.map((s) => (
            <span key={s.name} className={navItem}>
              {s.name}
            </span>
          ))}
        </nav>
      </aside>
      <main className="flex-1 p-8">
        <h1 className="font-semibold text-2xl">Overview</h1>
      </main>
    </div>
  );
}
