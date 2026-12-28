# Agent Documentation (`agentdocs/`)

`agentdocs/` is the default directory for **agent-authored Markdown documents** in this MODULE project.

## `agentdocs/` vs. `docs/`

- **`agentdocs/`** — Put any Markdown file created by an agent here: codebase nuances, architecture notes, implementation plans, audit findings, operational playbooks, and per-role workflow/requirement catalogs (for example, `agentdocs/workflows/{role}.md`).
- **`docs/`** — Reserve `docs/` for human-facing product or site documentation without internal agent instructions or implementation nuances.

## Guidelines

1. Whenever an agent creates a new Markdown document, place it inside `agentdocs/` rather than the project root or `docs/`.
2. Keep `agentdocs/` grounded in actual code (routes, handlers, models, policies) and update entries when behavior changes.
3. Never commit secrets, credentials, tokens, or machine-specific local paths to `agentdocs/`.
