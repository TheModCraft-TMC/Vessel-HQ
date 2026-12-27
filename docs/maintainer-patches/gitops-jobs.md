# GitOps jobs

**Workflows > Jobs** lists what GitOps did after a push or a poll, so you don't have to open
each stack or read server logs.

## What is a job

| Job           | Recorded when                                                                                                                                                                                                |
| ------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| **Redeploy**  | A poll of a GitOps source redeployed at least one stack. Polls that found no change aren't recorded.                                                                                                         |
| **Discovery** | A [repository discovery](gitops-repository-discovery.md) check found folders to deploy, or couldn't inspect the repository. A failure that repeats on every poll is recorded once, until its reason changes. |

Each job shows:

- its status: **Running**, **Succeeded**, **Partly failed** or **Failed**;
- its trigger: **Poll**, **Push webhook** or **Administrator**;
- the source, its repository and branch;
- the commit;
- how many workloads succeeded;
- when it started and how long it took.

Open a job to see each workload with its environment, stack, outcome and failure reason.
Docker stacks link to their stack page.

A job doesn't copy the deployments. Each workload links to its entry in the stack's
deployment history, where the deployed files and the full outcome are. While the stack is
still deploying, the workload shows **Deploying**. When you open the list again, it shows the
history entry's outcome.

Stack webhooks (`/api/stacks/webhooks/{id}`) and manual redeploys aren't jobs. They stay in
each stack's deployment history.

## Access

- Administrators see every job.
- Other users see only the jobs of sources they can read. In each job they see only the
  workloads of environments they can access, and a job with none of those is hidden.
- A job that failed before reaching any workload is only shown to administrators.
- Repository URLs are stored without credentials, and errors never include the source's
  password.

## Retention

The last 500 jobs are kept, and jobs older than 90 days are removed. Jobs are not part of a
backup.

## API

`GET /api/gitops/runs` lists jobs, newest first. It accepts `sourceId`, `status`
(`running`, `success`, `partial`, `failed`), `start` and `limit` (at most 200), and returns
the total in `X-Total-Count`. `GET /api/gitops/runs/{id}` returns one job, and answers `404`
for a job the user can't see.

## Regression tests

```sh
go test ./api/gitops/runs ./api/http/handler/gitops/runs ./api/gitops/discovery ./api/datastore -count=1
bun run test web-src/domains/gitops/jobs
```
