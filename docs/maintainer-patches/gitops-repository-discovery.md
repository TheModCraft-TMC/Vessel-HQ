# GitOps repository discovery

Repository discovery creates a stack for each folder that a push adds to a branch, when the
folder holds a `portainer.yml`. Stacks that already exist keep their own GitOps workflows and
are never changed by discovery.

## Turn it on

Open **GitOps Sources**, select the Git source, then go to **Discovery** and click **Edit**.
Check **Deploy folders that are added to the branch**, enter the branch, such as `main` or
`refs/heads/main`, and save. Only administrators can do this.

The first check after you save only records the folders that hold a `portainer.yml`. Nothing
that was already in the repository is deployed. Changing the branch starts over the same way.

Discovery runs:

- on each poll of the source, at the source's polling interval;
- when the push webhook shown on the **Discovery** tab is called. In GitHub, add it under
  **Settings > Webhooks** with the content type `application/json` and the push event. The URL
  can only start a check of the branch. A call with an unknown ID gets the same answer and
  does nothing;
- when an administrator clicks **Check now**.

A check that is asked for while one runs for the same source runs once after it.

## What a check does

1. It reads the newest commit of the branch. If it's the commit of the last check, the check
   ends without cloning.
2. It clones the branch and lists the folders that hold a `portainer.yml` or
   `portainer.yaml`. The root folder, hidden folders, folders more than four levels deep and
   folders inside a found folder are skipped. A repository with more than 200 such folders
   is refused.
3. A folder is deployed when it wasn't there at the last check, or when its last attempt
   failed or was invalid. A folder whose stack was created is never deployed again, including
   when it comes back after being removed.
4. The environment is the one `deploy.environment` names, which must be one of the source's
   [deployment targets](gitops-deployment-targets.md). If the file names none, the default
   target is used. A folder that names an unknown target, or names none when the source has no
   default, is invalid. Nothing falls back to another environment.
5. The kind of stack follows the environment:
   - **Docker:** a Compose stack, or a Swarm stack on a Swarm manager. Its files are those
     listed in `compose.files`, or else the first of `docker-compose.yml`,
     `docker-compose.yaml`, `compose.yml` and `compose.yaml` in the folder.
   - **Kubernetes:** a Kubernetes stack of the files listed in `compose.files`, or else of
     every `.yml` and `.yaml` file in the folder except the `portainer.yml`. Its namespace is
     the one that a `Namespace` object or the objects' `metadata.namespace` give, or `default`
     if none does. Manifests that use more than one namespace are invalid.

The stack name is the folder path in lowercase, with characters other than letters, digits
and `-` replaced by `-`: `apps/web` becomes `apps-web`. If a stack or a Docker project with
that name already exists on the environment, the folder fails. Discovery never takes over or
replaces a stack.

Discovered stacks are created through the source with an administrator as the author: the
source's owner if that's an administrator, otherwise the first administrator. Compose and
Swarm stacks are only visible to administrators until you give access. Each new stack then
follows the branch through the source's polling, like any GitOps stack.

## Outcomes

The **Discovery** tab lists each folder discovery tried, with its environment, commit and
outcome:

| Outcome                        | Meaning                                                                                                                                    |
| ------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------ |
| **Stack created**              | The stack exists. Its deployment result is in the stack's deployment history, with the commit and the trigger (GitOps, webhook or manual). |
| **Failed**                     | Creating the stack failed, for example because the name is taken. The next commit tries again.                                             |
| **Invalid**                    | The `portainer.yml` or the folder's files can't be deployed. The error names the problem, and the next commit checks the folder again.     |
| **Folder removed, stack kept** | The folder of a created stack is gone. Discovery doesn't remove the stack.                                                                 |

The last 500 outcomes are kept per source. An error that stops the whole check, such as a
branch that can't be cloned, is shown next to **Last check**.

## API

| Method and path                                   | Access        | Purpose                                                   |
| ------------------------------------------------- | ------------- | --------------------------------------------------------- |
| `PUT /api/gitops/sources/{id}/discovery`          | Administrator | `{"enabled": true, "referenceName": "main"}`              |
| `POST /api/gitops/sources/{id}/discovery/check`   | Administrator | Starts a check in the background (`202`)                  |
| `POST /api/gitops/discovery/webhooks/{webhookID}` | Public        | Starts a check of the source with that webhook ID (`202`) |

`GET /api/gitops/sources/{id}` returns `discovery`. The webhook ID is only included for
administrators.

## Regression tests

```sh
go test ./api/gitops/discovery ./api/gitops/scheduling ./api/http/handler/gitops/... -count=1
bun run test web-src/domains/gitops/sources/ItemView/DiscoveryTab.test.tsx
```

The tests run one sequence of pushes against a fake repository. The first check records the
existing folders. One push then adds a Compose folder on the default target, a Kubernetes
namespace and Pod on a cluster target, and a folder that names an unknown target. A repeated
webhook delivery creates nothing, and a later push fixes the invalid folder and removes one.
The tests don't cover an end-to-end deployment to real Docker and Kubernetes environments.
