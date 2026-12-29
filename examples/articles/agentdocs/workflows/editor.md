---
schema: cicadel.workflows.v1
role: editor
description: Editor workflows for this application.
generated_by: cicadel workflows generate
counts:
  workflows: 5
  coverage_full: 5
  coverage_partial: 0
  coverage_none: 0
workflows:
  - id: EDITOR-01
    title: Open New Article Composer
    module: articles
    route: GET /articles/new
    cadence: daily
    auth: "authenticated editor session (Cache-Control: private, no-store)"
    e2e_coverage: Full
    source: apps/articles/urls.go:58
  - id: EDITOR-02
    title: Publish New Article
    module: articles
    route: POST /articles/new
    cadence: daily
    auth: "authenticated editor session + CSRF token (Cache-Control: private, no-store)"
    e2e_coverage: Full
    source: apps/articles/urls.go:80
  - id: EDITOR-03
    title: Open Owned Article Editor
    module: articles
    route: "GET /articles/{id}/edit"
    cadence: weekly
    auth: "authenticated article owner only (Cache-Control: private, no-store)"
    e2e_coverage: Full
    source: apps/articles/urls.go:104
  - id: EDITOR-04
    title: Update Owned Article
    module: articles
    route: "POST /articles/{id}/edit"
    cadence: weekly
    auth: "authenticated article owner + CSRF token (Cache-Control: private, no-store)"
    e2e_coverage: Full
    source: apps/articles/urls.go:127
  - id: EDITOR-05
    title: Sign Out Editor Session
    module: articles
    route: POST /logout
    cadence: daily
    auth: authenticated
    e2e_coverage: Full
    source: apps/articles/views.go:136
---

## EDITOR-01: Open New Article Composer

**User Story:** As an editor, I want to open the new article composer so that I can draft a story with CSRF protection.

### Acceptance Criteria
1. IF a restricted request targets `GET /articles/new`, THEN THE system SHALL enforce: Anonymous requests to GET /articles/new are rejected with HTTP 401.
2. WHEN EDITOR-01 completes, THE system SHALL hand off from editor to editor (EDITOR-02): Editor submits drafted title and body to publish the article.

### Traceability
- `route`: `GET /articles/new` (`apps/articles/urls.go:58`)
- `e2e`: `Full` (`TestArticlesEditorWorkflows`, `project/e2e_test.go:69`)

## EDITOR-02: Publish New Article

**User Story:** As an editor, I want to publish a new article with validated title and body so that public readers can discover and read it.

### Acceptance Criteria
1. IF a restricted request targets `POST /articles/new`, THEN THE system SHALL enforce: Anonymous requests to POST /articles/new are rejected with HTTP 401.
2. IF a restricted request targets `POST /articles/new`, THEN THE system SHALL enforce: Requests without a valid CSRF token are rejected with HTTP 403.
3. IF a restricted request targets `POST /articles/new`, THEN THE system SHALL enforce: Empty title or body fails validation with HTTP 422.
4. WHEN EDITOR-02 completes, THE system SHALL hand off from editor to public (PUBLIC-01): Published article appears immediately in the public articles index.

### Traceability
- `route`: `POST /articles/new` (`apps/articles/urls.go:80`)
- `e2e`: `Full` (`TestArticlesEditorWorkflows`, `project/e2e_test.go:107`)

## EDITOR-03: Open Owned Article Editor

**User Story:** As an editor, I want to open the edit form for my own article so that I can revise published content.

### Acceptance Criteria
1. IF a restricted request targets `GET /articles/{id}/edit`, THEN THE system SHALL enforce: Anonymous requests return HTTP 401.
2. IF a restricted request targets `GET /articles/{id}/edit`, THEN THE system SHALL enforce: Another editor attempting to open an article they do not own receives HTTP 403.
3. WHEN EDITOR-03 completes, THE system SHALL hand off from editor to editor (EDITOR-04): Editor submits revised title and body to save changes.

### Traceability
- `route`: `GET /articles/{id}/edit` (`apps/articles/urls.go:104`)
- `e2e`: `Full` (`TestArticlesEditorWorkflows`, `project/e2e_test.go:160`)

## EDITOR-04: Update Owned Article

**User Story:** As an editor, I want to save edits to my own article so that public readers see the latest version.

### Acceptance Criteria
1. IF a restricted request targets `POST /articles/{id}/edit`, THEN THE system SHALL enforce: Anonymous requests return HTTP 401.
2. IF a restricted request targets `POST /articles/{id}/edit`, THEN THE system SHALL enforce: Non-owner editors receive HTTP 403.
3. IF a restricted request targets `POST /articles/{id}/edit`, THEN THE system SHALL enforce: Requests without a valid CSRF token are rejected with HTTP 403.
4. WHEN EDITOR-04 completes, THE system SHALL hand off from editor to public (PUBLIC-02): Updated article content is immediately readable on the public detail page.

### Traceability
- `route`: `POST /articles/{id}/edit` (`apps/articles/urls.go:127`)
- `e2e`: `Full` (`TestArticlesEditorWorkflows`, `project/e2e_test.go:208`)

## EDITOR-05: Sign Out Editor Session

**User Story:** As an editor, I want to sign out and destroy my browser session so that subsequent requests revert to anonymous public access.

### Acceptance Criteria
1. IF a restricted request targets `POST /logout`, THEN THE system SHALL enforce: POST /logout without a valid CSRF token is rejected with HTTP 403.
2. WHEN EDITOR-05 completes, THE system SHALL hand off from editor to public (PUBLIC-01): Destroyed session returns browser to anonymous public article browsing.

### Traceability
- `route`: `POST /logout` (`apps/articles/views.go:136`)
- `e2e`: `Full` (`TestArticlesEditorWorkflows`, `project/e2e_test.go:248`)
