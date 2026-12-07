# Relative-path volume deployments

Relative-path stacks require their Git working tree and user-managed files on the target environment. The remote deployer must continue to set:

- `--flat` and `-k`;
- `--source-dir` when the compose file is below the repository root;
- `--deployment-dir` and `--cleanup-deployment-files` when configured;
- the compose destination and original entry-point path;
- `--git-commit=<sha>` on deploy and start: the commit of the local checkout that validation read. Every clone into `ProjectPath` (create, Git redeploy, scheduled and webhook redeploys) records it in `Stack.GitCheckoutCommit`, which a failed deployment does not revert; stacks cloned before that field existed fall back to `CurrentDeploymentInfo.ConfigHash`, then to the Git config's `ConfigHash`. The unpacker fails instead of deploying another commit, and Vessel refuses to deploy when the commit is unknown;
- `--input-file=/vessel-unpacker-input-<random>/input.json` when the stack has environment values. Vessel copies the file into the created container before it starts, refusing to when a bind mount covers that directory; the unpacker deletes it after reading. Never pass values with `--env`: the container's `Cmd` is visible in `docker inspect`.

These flags need `themodcrafttmc/compose-unpacker:2.39.3.2.4` or newer (`COMPOSE_UNPACKER_IMAGE`).

Repull, prune, and force-recreate flags are additive. They must never replace or reorder away the path arguments. See `api/stacks/deployments/deployer_remote.go`, `relative_path_config.go`, and `compose_unpacker_cmd_builder.go`.

Run the deployment package tests after any GitOps, stack update, or compose-unpacker command change.
