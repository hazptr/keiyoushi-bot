/**
 * A dashboard section: one provider's pages under /m/<name>/ (ADR 0006 §2). Each section is a
 * folder src/sections/<name>/ whose routes.ts (or routes.tsx) exports `section`; the shell finds
 * them by glob, so adding a section edits no shell file.
 */
export interface Section {
  /** The provider's Name(): [a-z0-9-], equal to the folder name. */
  readonly name: string;
}

const pathPattern = /^\.\.\/sections\/([^/]+)\/routes\.tsx?$/;

/**
 * Checks the modules import.meta.glob found and returns their sections, sorted by name. A module
 * without a `section` export, or whose name differs from its folder, is an error: a section the
 * server names would otherwise go missing silently.
 */
export function discoverSections(modules: Record<string, unknown>): Section[] {
  const found: Section[] = [];
  for (const [path, mod] of Object.entries(modules)) {
    const folder = pathPattern.exec(path)?.[1];
    if (folder === undefined) {
      throw new Error(`Unexpected section module path: ${path}`);
    }
    const name = sectionName(mod);
    if (name !== folder) {
      throw new Error(`sections/${folder}/routes: name ${JSON.stringify(name)}, want "${folder}"`);
    }
    if (found.some((s) => s.name === name)) {
      throw new Error(`sections/${folder}: both routes.ts and routes.tsx`);
    }
    found.push({ name });
  }
  return found.sort((a, b) => a.name.localeCompare(b.name));
}

function sectionName(mod: unknown): string | undefined {
  if (typeof mod !== "object" || mod === null || !("section" in mod)) {
    return undefined;
  }
  const { section } = mod;
  if (typeof section !== "object" || section === null || !("name" in section)) {
    return undefined;
  }
  return typeof section.name === "string" ? section.name : undefined;
}

/** The sections built into this bundle. */
export const sections: readonly Section[] = discoverSections(
  import.meta.glob("../sections/*/routes.{ts,tsx}", { eager: true }),
);
