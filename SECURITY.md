# Security reporting

Report security vulnerabilities in Cicadel privately through GitHub Security
Advisories at:

`https://github.com/cicadalabsmv/cicadel/security/advisories/new`

Please do **not** open a public issue or post exploit details, credentials, or
user data in public discussions before a fix has been released and coordinated.

When reporting a vulnerability, include:

- the affected Cicadel version or commit revision;
- the affected package or component (`pkg/...`, `contrib/...`, or `cmd/cicadel`);
- clear reproduction steps or a minimal proof of concept;
- the security impact and any suggested mitigation.

Maintainers will reproduce the report, assess affected versions, prepare a fix
and regression test, coordinate disclosure with the reporter, and publish
upgrade instructions with the release.

Local tests and automated vulnerability scanning do not substitute for
independent security review or application-specific authorization, rate
limiting, deployment hardening, and account lifecycle controls. Before v1.0,
security fixes target the latest minor release line. Stable-release support
windows will be defined before v1.0.
