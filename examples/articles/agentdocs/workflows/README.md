---
schema: cicadel.workflows.index.v1
description: Workflow catalog index for this application.
generated_by: cicadel workflows generate
counts:
  workflows: 10
  roles: 2
  internal_routes: 2
  coverage_full: 10
  coverage_partial: 0
  coverage_none: 0
roles:
  - role: editor
    file: editor.md
    workflows: 5
    coverage_full: 5
    coverage_partial: 0
    coverage_none: 0
  - role: public
    file: public.md
    workflows: 5
    coverage_full: 5
    coverage_partial: 0
    coverage_none: 0
modules:
  - module: articles
    workflows: [EDITOR-01, EDITOR-02, EDITOR-03, EDITOR-04, EDITOR-05, PUBLIC-01, PUBLIC-02, PUBLIC-03, PUBLIC-04, PUBLIC-05]
---

## Roles
- [`editor`](./editor.md) — 5 workflows (5 Full, 0 Partial, 0 None)
- [`public`](./public.md) — 5 workflows (5 Full, 0 Partial, 0 None)

## Lifecycle Chains
- `EDITOR-03` (editor) -> `EDITOR-04` (editor) -> `PUBLIC-02` (public) (Editor submits revised title and body to save changes; Updated article content is immediately readable on the public detail page)
- `EDITOR-05` (editor) -> `PUBLIC-01` (public) -> `PUBLIC-02` (public) (Destroyed session returns browser to anonymous public article browsing; Reader selects an article from the index to read the full story)
- `PUBLIC-04` (public) -> `PUBLIC-05` (public) -> `EDITOR-01` (editor) -> `EDITOR-02` (editor) -> `PUBLIC-01` (public) -> `PUBLIC-02` (public) (Visitor submits username and password credentials to start an editor session; Authenticated session unlocks the editor article composer; Editor submits drafted title and body to publish the article; Published article appears immediately in the public articles index; Reader selects an article from the index to read the full story)
