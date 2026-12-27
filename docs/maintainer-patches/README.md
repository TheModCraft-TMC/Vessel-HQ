# Maintainer patch guide

This is the entry point for the features maintained by this fork. Keep it next to the existing [Vault integration guide](../vault-integration/README.md).

The consolidated architecture and operations handoff for the current fork is in [TheModCraft customizations](../themodcraft/README.md).

## Feature map

| Area                            | What this fork adds or repairs                                                                                                      | Maintenance guide                                                |
| ------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------- |
| GitHub Container Registry       | First-class `ghcr.io` registry type, PAT authentication, organization scope, create/edit UI, API persistence                        | [GHCR](github-container-registry.md)                             |
| User activity logs              | Persistent seven-day audit trail for authenticated mutations, administrator list/filter/export UI                                   | [Activity logs](activity-logs.md)                                |
| GitOps lifecycle                | Ignores deleted workflow references and preserves usable stacks/sources while cleanup catches up                                    | [GitOps and redeploy](gitops-redeploy.md)                        |
| Stack deployment history        | One record per stack deployment attempt with its commit and a bounded copy of the deployed files (API only)                         | [Deployment history](stack-deployment-history.md)                |
| Re-pull and force redeploy      | Makes the combined action pull images and force service/container recreation for local and remote deployments                       | [GitOps and redeploy](gitops-redeploy.md)                        |
| GitOps deployment targets       | Lets `portainer.yml` version 2 name an environment from the Git source's targets, and refuses a deployment to any other environment | [Deployment targets](gitops-deployment-targets.md)               |
| GitOps repository discovery     | Creates a stack for each folder that a push adds with a `portainer.yml`, on its deployment target                                   | [Repository discovery](gitops-repository-discovery.md)           |
| GitOps jobs                     | Lists GitOps polls that redeployed stacks and discovery checks, with each workload and its outcome                                  | [GitOps jobs](gitops-jobs.md)                                    |
| Relative-path volumes           | Keeps source/deployment directory flags intact during remote repull, prune, and forced redeployment                                 | [Relative paths](relative-path-volumes.md)                       |
| Roles and synchronized teams    | Enables all five environment roles and preserves locally assigned team-leader privileges with team sync                             | [Roles and team sync](rbac-team-sync.md)                         |
| Per-stack viewer access         | Lets selected users and teams read chosen stack definitions while owners retain exclusive mutation rights                           | [Read-only stack sharing](stack-read-only-access.md)             |
| Custom roles and realtime UI    | Custom role CRUD, open-ended policy role IDs, community GHCR browsing, and WebSocket cache invalidation                             | [Roles, registries, and realtime UI](roles-registry-realtime.md) |
| Live logs and node metrics      | WebSocket Docker log streaming and validated, session-scoped Kubernetes node chart history                                          | [Live logs and node metrics](live-logs-node-metrics.md)          |
| Browser security and Cloudflare | Supported Permissions Policy, Cloudflare Web Analytics CSP, English-only i18n fallback, edge settings                               | [Browser and Cloudflare](browser-cloudflare.md)                  |
| Release packaging               | Produces a standalone Docker build context and documents version/tag publishing                                                     | [Release process](release.md)                                    |

## Upgrade checklist

When merging a new upstream Portainer release:

1. Resolve conflicts without dropping the data fields, API routes, registry type `8`, predefined environment roles, stack read-only access level, GitOps flags, or relative-path arguments listed in these guides.
2. Run `make generate-api` whenever Go API annotations or payloads change.
3. Run the focused Go and frontend tests listed in each guide.
4. Run `git diff --check` and a production frontend build.
5. Update `RELEASE_VERSION`, run `scripts/build-release-context.sh`, then build the image from `dist/release-context`.

These are clean-room Community Edition implementations. They do not load proprietary Business Edition code or globally impersonate another edition; the role feature is maintained explicitly in this fork.
