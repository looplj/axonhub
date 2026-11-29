# Ent Privacy Authorization

[中文](../../zh/development/ent-privacy-governance-plan.md)

Ent Privacy is the final data-access boundary. Shared identity state is defined in `internal/authz/identity`; `internal/authz` exposes principal, scope, delegation and controlled host-operation APIs. `internal/scopes` applies resource and project policies.

## Current contract

- A request has one authorization principal: System, User, APIKey, Plugin, or the internal Test principal. `WithPrincipal` checks conflicts; an ordinary principal constructor cannot replace a Plugin principal.
- `DelegatePlugin` accepts an authenticated direct user and a server-resolved installation/grant snapshot. The delegated user view intersects scopes, clears owner/role shortcuts and remains pinned even when mutable request state is updated.
- `HasScope` and `RequireScope` check authority. `WithScopeDecision` and `RunWithScopeDecision` limit Ent decisions to authorized internal reads. Plugin authority is the intersection of installation grants and delegated user scopes.
- `WithBypassPrivacy` and `RunWithBypass` require privileged internal authority and a stable audit reason. Generic System bypass refuses Plugin callers before invoking a closure; the context-returning form keeps the Plugin principal and denies Ent access.
- `RunAsHost` executes a fixed authorized host operation with detached System authority, preserving the Ent client, cancellation and deadline. Never expose that context or execute plugin-supplied callbacks with it.
- Personal account operations require a direct user. Owner-only operations use direct-owner checks. Project filters and ownership policies remain required even when an explicit scope is present.

## Maintenance

Business code uses `authz` entry points rather than inserting `privacy.Allow` directly. Background jobs explicitly create System context. Bypass variables are named `bypassCtx`; reasons identify the fixed operation without credentials or request data.

The source contract is documented in [internal/authz](../../../internal/authz/README.md), [coding guidelines](authz-coding-guidelines.md) and [plugin authorization](../../solutions/plugin-system/permission.md). Historical call counts and migration task inventories are not current authority checks.
