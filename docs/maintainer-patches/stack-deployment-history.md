# Stack deployment history

Vessel keeps one history entry per deployment attempt of a stack, with a copy of
the files it deployed. GitOps clones are shallow, so an old commit cannot be
fetched again later; the stored copy is what later features diff against and
redeploy from. This is part 1 of #320 (backend and API only, no UI yet).

## What an entry holds

| Field                                      | Content                                                                                 |
| ------------------------------------------ | --------------------------------------------------------------------------------------- |
| `action`                                   | `create`, `update`, `redeploy`, `start`, `migrate`, `rollback` or `deploy`              |
| `trigger`                                  | `manual`, `gitops`, `webhook`, `extension`, `schedule` or `unknown`                     |
| `actorUserId`, `actor`                     | The user who started it, or `system`                                                    |
| `startedAt`, `finishedAt`                  | Unix times                                                                              |
| `outcome`                                  | `pending`, `success`, `failed`, or `unknown` when a server restart interrupted it       |
| `message`                                  | A fixed text for failures. Error text is never stored, because it can hold secrets.     |
| `repositoryUrl`, `referenceName`, `commit` | For Git stacks. Credentials, query and fragment are removed from the URL.               |
| `entryPoint`, `files`                      | The declared files, each with its path, SHA-256 and size                                |
| `filesHash`                                | The hash of the declared files; the same value as `Revision` in `GET /stacks/{id}/file` |
| `filesStored`, `filesNote`                 | Whether a copy is kept, and why not when it is not                                      |
| `repeats`, `lastFinishedAt`                | Repeated automated runs folded into this entry                                          |

Recording starts at the outer operation, so failures before the engine runs
(validation, secret resolution, a failed fetch on a manual redeploy) are
recorded too. Every deploy path records: create, update, Git redeploy, start,
migrate, image rollback, webhook, GitOps polling, extension Compose writes and
Kubernetes deployments.

## Limits

- **20 finished entries per stack.** Older finished entries are removed; a
  pending entry is never removed.
- **256 KiB per stored copy.** Larger file sets keep their hash and file list but
  no copy.
- **Shared copies.** Entries of a stack with the same `filesHash` share one copy.
  A copy is removed when no entry of the stack uses it any more.
- **Folding.** An automated run (GitOps, webhook, schedule) that ends like the
  newest entry (same outcome, action, trigger, commit, files, repository,
  reference, entry point and environment) increases that entry's `repeats`
  instead of adding an entry, so forced polling cannot push out real history.
  Manual and extension runs always get their own entry.

## What is never copied

- **`stack.env`.** During a Compose operation Vessel writes the resolved
  environment, Vault values included, into `stack.env` in the project folder,
  and removes it when the operation ends. If a stack declares a file with that
  name, no copy is kept for that entry.
- **Files the stack only refers to.** Only the entry point and the declared
  additional files are copied. `.env` files, `env_file`, `include` targets and
  build contexts are not.
- **Files being replaced.** If a Git fetch is replacing the checkout when a
  deployment starts, the entry keeps the commit but no copy, so the files and
  the commit never mismatch. A per-stack lock (`stacks/checkoutlock`) covers the
  GitOps fetch, the manual redeploy clone and the restore of a previous
  checkout. Both fetchers hold it until the stack is marked as deploying, so a
  GitOps fetch and a manual redeploy that meet wait for each other and the
  second one is refused. A run waits at most 2 minutes for the lock: a GitOps
  run then skips (the next poll tries again) and a manual redeploy returns 409,
  also when its request is cancelled. A deployment waits at most 1 second
  before it keeps no copy. Kubernetes stacks are never marked as deploying, so
  a GitOps fetch can still start during a Kubernetes manual redeploy.

## API

| Route                                                 | Returns                                                                                                                                                                                                   |
| ----------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `GET /stacks/{id}/deployment_history`                 | The entries of the stack, newest first                                                                                                                                                                    |
| `GET /stacks/{id}/deployment_history/{entryId}/files` | The stored copy of an entry: `{entryId, filesHash, files[{path, content, encoding}]}`. `encoding` is `base64` when a file is not valid UTF-8. 404 when the entry belongs to another stack or has no copy. |

Both routes use the access rules of `GET /stacks/{id}/file` (an orphaned stack
only for administrators) and send `Cache-Control: no-store`.

## Lifetime

- Deleted with the stack (normal delete, Kubernetes namespace cleanup and the
  duplicate cleanup of Compose stack creation).
- Follows the stack when it is migrated to another environment.
- Kept when an environment is deleted, because its stacks stay as orphaned
  stacks.
- Included in the JSON export and import of the database
  (`stack_deployment_history`, `stack_deployment_files`).
- At startup, entries still `pending` become `unknown` with "Interrupted by a
  server restart".

## Code

| Path                                                  | Role                                                                                      |
| ----------------------------------------------------- | ----------------------------------------------------------------------------------------- |
| `api/stacks/deployhistory`                            | Recorder: `Begin`, `Finish`, `Release`, the deployment wrapper, folding and URL redaction |
| `api/dataservices/stackdeployment`                    | The two buckets, retention and shared copies                                              |
| `api/stacks/projectfiles`                             | Reads the declared files safely and computes the hash                                     |
| `api/stacks/checkoutlock`                             | Serializes replacing a Git checkout with reading it                                       |
| `api/http/handler/stacks/stack_deployment_history.go` | The two routes                                                                            |

## Not done yet

- Part 2: the history view on the stack page.
- Part 3: a diff before a manual redeploy.
- Part 4: redeploy from a stored copy. It needs the image pins of each entry,
  which are not stored yet, and turns that stack's auto-update off.
- Copies of referenced files (`.env`, `env_file`, `include`, build contexts).
- An action to clear a stack's history.

## Regression tests

```sh
cd backend-src
go test ./api/stacks/deployhistory ./api/stacks/checkoutlock ./api/dataservices/stackdeployment \
  ./api/stacks/deployments ./api/http/handler/stacks ./api/datastore -count=1
```
