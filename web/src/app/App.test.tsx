import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { App } from "./App";

describe("App", () => {
  it("renders the overview heading", () => {
    render(<App sections={[]} />);
    expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("Overview");
  });

  it("lists the sections after Overview, in the given order", () => {
    render(<App sections={[{ name: "settings" }, { name: "tags" }]} />);
    const nav = screen.getByRole("navigation", { name: "Sections" });
    const items = Array.from(nav.children, (el) => el.textContent);
    expect(items).toEqual(["Overview", "settings", "tags"]);
  });
});
