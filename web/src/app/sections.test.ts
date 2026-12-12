import { describe, expect, it } from "vitest";
import { discoverSections, sections } from "./sections";

describe("discoverSections", () => {
  it("returns each section, sorted by name", () => {
    const got = discoverSections({
      "../sections/tags/routes.ts": { section: { name: "tags" } },
      "../sections/settings/routes.tsx": { section: { name: "settings" } },
    });
    expect(got).toEqual([{ name: "settings" }, { name: "tags" }]);
  });

  it.each([
    ["a name differing from its folder", { section: { name: "tag" } }],
    ["no section export", { routes: [] }],
    ["a name that isn't a string", { section: { name: 1 } }],
    ["no module object", undefined],
  ])("refuses %s", (_, mod) => {
    expect(() => discoverSections({ "../sections/tags/routes.ts": mod })).toThrow(
      "sections/tags/routes: name",
    );
  });

  it("refuses both routes.ts and routes.tsx in one folder", () => {
    const mod = { section: { name: "tags" } };
    expect(() =>
      discoverSections({ "../sections/tags/routes.ts": mod, "../sections/tags/routes.tsx": mod }),
    ).toThrow("both routes.ts and routes.tsx");
  });

  it("refuses a path outside sections/<name>/routes.{ts,tsx}", () => {
    expect(() =>
      discoverSections({ "../sections/tags/nested/routes.ts": { section: { name: "tags" } } }),
    ).toThrow("Unexpected section module path");
  });
});

describe("sections", () => {
  // Every file under src/sections, not loaded: only the paths are read.
  const files = Object.keys(import.meta.glob("../sections/*/**"));
  const folders = [...new Set(files.map((f) => f.split("/")[2]))].sort();

  it("has one section per folder under src/sections", () => {
    expect(sections.map((s) => s.name)).toEqual(folders);
  });
});
