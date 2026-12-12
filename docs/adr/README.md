# Architecture decision records

An ADR records one architecture decision: what was decided, why, and what follows from it. They are how
the project remembers why it is shaped the way it is, and how a proposed change becomes a decision.

## When to write one

- Before a change to the architecture: a new shared abstraction, a boundary move between packages or
  modules, a schema reshaping, a change to the `Module` interface, a new external dependency of note, a
  change to the code standard.
- When a feature's architecture check ([development.md](../development.md#architecture-check)) finds
  the feature would be cleaner with such a change.

Not for decisions local to one feature that change no boundary; those go in the feature's doc.

## Process

1. Copy [0000-template.md](0000-template.md) to `NNNN-short-title.md` with the next free number.
2. Fill in context, options, decision and consequences, with status **Proposed**.
3. Send it up the chain: whoever assigned the work, and ultimately the maintainer, who decides.
4. On a decision, set the status to **Accepted** (or **Rejected**, keeping the file) with the date.
   Code that depends on the decision lands after it.
5. ADRs are not rewritten later. A changed decision is a new ADR; the old one's status becomes
   **Superseded by NNNN**.

## Index

| ADR | Title | Status |
|---|---|---|
| [0001](0001-foundations.md) | Foundations: Go and disgo, Postgres, single binary, shadow mode | Accepted |
| [0002](0002-code-standard-and-lint-gate.md) | Written code standard and lint gate | Accepted |
| [0003](0003-module-architecture.md) | Module architecture, event dispatch and the rename to kei-kun | Accepted |
| [0004](0004-settings-in-database.md) | Settings in the database | Accepted |
| [0005](0005-generated-queries-with-sqlc.md) | Generated queries with sqlc | Accepted |
| [0006](0006-dashboard-web-foundation.md) | Dashboard web foundation: Go JSON API and a React SPA | Accepted |
| [0007](0007-internationalisation.md) | Internationalisation | Proposed |
