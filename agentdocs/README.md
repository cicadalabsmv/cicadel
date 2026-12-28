# Agent Documentation (`agentdocs/`)

`agentdocs/` is the repository's convention for **agent-oriented and internal engineering Markdown documents**.

## `agentdocs/` vs. `docs/`

| Directory | Audience & Purpose | Examples |
| :--- | :--- | :--- |
| **`agentdocs/`** | AI agents and framework contributors learning codebase nuances, development processes, internal architecture, and operational workflows. **Any Markdown file an agent creates belongs here** (unless updating an existing public doc in `docs/` or a directory's `README.md`). | Codebase nuances, contributor invariants, implementation plans, audit reports, workflow & requirement catalogs (`agentdocs/workflows/{role}.md`), playbooks. |
| **`docs/`** | Public, user-facing framework documentation published to `cicadel.dev` (`website/`) and embedded via `docs/embed.go`. Focuses on understanding and using Cicadel cleanly without internal development nuances. | Guides, tutorials, API references, `docs/skills/`. |

## Rules for Agents

1. **Default destination for new Markdown:** Whenever you create a new Markdown document — notes, plans, research memos, design drafts, migration/audit reports, or generated requirement catalogs — put it under `agentdocs/`.
2. **Keep `docs/` clean for users:** Do not leak internal repository quirks, agent process instructions, or transient investigation notes into `docs/`. Put those nuances in `agentdocs/` instead.
3. **Keep `agentdocs/` portable and secret-free:** Follow `internal/repocheck` hygiene rules — use repository-relative paths and never include local home paths, usernames, credentials, or tokens.

## Index

- [codebase-nuances.md](codebase-nuances.md) — Internal framework nuances, contributor invariants, testing gotchas, and repository checks.
