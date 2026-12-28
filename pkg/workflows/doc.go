// Package workflows defines the requirement specification contract, static AST
// and doc-comment scanner, deterministic Markdown workflow catalog generator,
// pre-E2E RBAC/parity checker, and bidirectional E2E traceability gate for
// Cicadel applications.
//
// This package intentionally depends only on the Go standard library so core
// packages such as pkg/urls, pkg/views, and pkg/management can import it
// without introducing import cycles.
package workflows
