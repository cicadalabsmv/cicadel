---
schema: cicadel.workflows.v1
role: public
description: Public workflows for this application.
generated_by: cicadel workflows generate
counts:
  workflows: 5
  coverage_full: 5
  coverage_partial: 0
  coverage_none: 0
workflows:
  - id: PUBLIC-01
    title: Browse Published Articles
    module: articles
    route: GET /
    cadence: daily
    auth: public (LoginNotRequired)
    e2e_coverage: Full
    source: apps/articles/views.go:25
  - id: PUBLIC-02
    title: Read Article Detail
    module: articles
    route: "GET /articles/{id}"
    cadence: daily
    auth: public (LoginNotRequired)
    e2e_coverage: Full
    source: apps/articles/views.go:59
  - id: PUBLIC-03
    title: Fetch Articles JSON Feed
    module: articles
    route: GET /api/articles
    cadence: on-demand
    auth: public (LoginNotRequired)
    e2e_coverage: Full
    source: apps/articles/views.go:74
  - id: PUBLIC-04
    title: Open Editor Sign-In Page
    module: articles
    route: GET /login
    cadence: daily
    auth: public (LoginNotRequired)
    e2e_coverage: Full
    source: apps/articles/urls.go:14
  - id: PUBLIC-05
    title: Submit Editor Credentials
    module: articles
    route: POST /login
    cadence: daily
    auth: public (LoginNotRequired)
    e2e_coverage: Full
    source: apps/articles/urls.go:35
---

## PUBLIC-01: Browse Published Articles

**User Story:** As a public reader, I want to browse the published articles index so that I can discover stories to read.

### Acceptance Criteria
1. IF a restricted request targets `GET /`, THEN THE system SHALL enforce: Anonymous readers cannot access /articles/new or /articles/{id}/edit (HTTP 401).
2. WHEN PUBLIC-01 completes, THE system SHALL hand off from public to public (PUBLIC-02): Reader selects an article from the index to read the full story.

### Traceability
- `route`: `GET /` (`apps/articles/views.go:25`)
- `e2e`: `Full` (`TestArticlesPublicWorkflows`, `project/e2e_test.go:311`)

## PUBLIC-02: Read Article Detail

**User Story:** As a public reader, I want to read an article detail page with author attribution so that I can read published content safely.

### Acceptance Criteria
1. IF a restricted request targets `GET /articles/{id}`, THEN THE system SHALL enforce: Anonymous readers do not see edit actions and receive HTTP 401 on /articles/{id}/edit.

### Traceability
- `route`: `GET /articles/{id}` (`apps/articles/views.go:59`)
- `e2e`: `Full` (`TestArticlesPublicWorkflows`, `project/e2e_test.go:343`)

## PUBLIC-03: Fetch Articles JSON Feed

**User Story:** As a public reader, I want to fetch the articles JSON feed so that external clients can list published titles without exposing credentials.

### Acceptance Criteria
1. IF a restricted request targets `GET /api/articles`, THEN THE system SHALL enforce: JSON payload exposes only article ID and title and never exposes password hashes or session state.

### Traceability
- `route`: `GET /api/articles` (`apps/articles/views.go:74`)
- `e2e`: `Full` (`TestArticlesPublicWorkflows`, `project/e2e_test.go:388`)

## PUBLIC-04: Open Editor Sign-In Page

**User Story:** As a public visitor, I want to open the editor sign-in page so that I can authenticate with my author credentials.

### Acceptance Criteria
1. IF a restricted request targets `GET /login`, THEN THE system SHALL enforce: Sign-in form always includes a per-session CSRF token and Cache-Control: private, no-store.
2. WHEN PUBLIC-04 completes, THE system SHALL hand off from public to public (PUBLIC-05): Visitor submits username and password credentials to start an editor session.

### Traceability
- `route`: `GET /login` (`apps/articles/urls.go:14`)
- `e2e`: `Full` (`TestArticlesPublicWorkflows`, `project/e2e_test.go:410`)

## PUBLIC-05: Submit Editor Credentials

**User Story:** As a public visitor, I want to submit my username and password with CSRF protection so that I can start an authenticated editor session.

### Acceptance Criteria
1. IF a restricted request targets `POST /login`, THEN THE system SHALL enforce: Requests without a valid CSRF token are rejected with HTTP 403.
2. IF a restricted request targets `POST /login`, THEN THE system SHALL enforce: Invalid username or password returns HTTP 422 without leaking account existence.
3. WHEN PUBLIC-05 completes, THE system SHALL hand off from public to editor (EDITOR-01): Authenticated session unlocks the editor article composer.

### Traceability
- `route`: `POST /login` (`apps/articles/urls.go:35`)
- `e2e`: `Full` (`TestArticlesPublicWorkflows`, `project/e2e_test.go:442`)
