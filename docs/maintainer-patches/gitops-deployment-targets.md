# GitOps deployment targets

A `portainer.yml` can name the Vessel HQ environment that its workload belongs on. The names
come from the **Deployment targets** tab of a Git source, which only administrators can edit.
An environment that isn't listed there can't be named.

## Configure targets

Open **GitOps Sources**, select the Git source, then go to **Deployment targets** and click
**Edit**. Each target has:

- **Name:** 1 to 63 lowercase letters, digits, `.`, `_` or `-`, starting with a letter or
  digit, such as `node4`. Names are compared without regard to case.
- **Aliases:** other names for the same target, such as `edge`. No two targets of a source can
  share a name or alias.
- **Environment:** the environment the target deploys to. It must exist when you save.

**Default target** is the target that repository discovery uses when a `portainer.yml` names
none. Existing stacks never use it.

The API is `PUT /api/gitops/sources/{id}/targets` with `{"targets": [{"name": "node4",
"aliases": ["edge"], "environmentId": 4}], "defaultTarget": "node4"}`. It replaces all targets
of the source. `GET /api/gitops/sources/{id}` returns `targets` and `defaultTarget`.

## Name a target in portainer.yml

Naming a target needs `version: 2`:

```yaml
version: 2
deploy:
  environment: node4
compose:
  files:
    - docker-compose.yml
```

`version: 1` files are unchanged, and `deploy.environment` in a version 1 file is an error.
`deploy.targetName` is still the folder name for flat deployments. It has nothing to do with
the environment.

## What Vessel HQ checks

When a Git stack is created, on every GitOps redeploy (polling or webhook) and on a manual
**Pull and redeploy**, Vessel HQ reads the `portainer.yml` of the new checkout. If it names an
environment:

- The name must be a target or alias of the stack's Git source. If it isn't, the deployment is
  refused and nothing falls back to another environment, including the main one.
- The target must be the environment the stack already runs on. Vessel HQ never moves a stack:
  to run the workload elsewhere, deploy a new stack on that environment. Creating a stack whose
  manifest names another environment fails with `400 Invalid deployment target`.
- The environment must fit the workload: Compose and Swarm stacks need a Docker environment,
  Kubernetes stacks need a Kubernetes environment.

A refused GitOps redeploy is recorded as the stack's GitOps status and is retried on the next
change of the repository. A manual redeploy that is refused puts the previous checkout back.
A `portainer.yml` that names no environment keeps the stack on its environment, as before.

## Regression tests

```sh
go test ./api/gitops/targets ./api/stacks/stackutils ./api/stacks/stackbuilders ./api/stacks/deployments ./api/http/handler/gitops/sources -count=1
bun run test web-src/domains/gitops/sources/ItemView/TargetsTab.test.tsx
```
