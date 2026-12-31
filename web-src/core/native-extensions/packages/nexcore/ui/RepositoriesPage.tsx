'use client';
import { useId, useState } from 'react';

import type { NativeExtensionCompose } from '@/core/native-extensions/sdk';

import {
  buildStack,
  normalizeRepository,
  parseBuildTargets,
  targetSource,
  validate,
  type MasterConfig,
  type ReplicaConfig,
} from './compose';
import {
  deployError,
  environmentName,
  stackHref,
  useNexCoreStacks,
  type StackRow,
} from './data';
import styles from './index.module.css';

function keyOf(row: StackRow) {
  return `${row.stack.environmentId}-${row.stack.id}`;
}

/** The stacks page of this package, under App Delivery. */
export const STACKS_PAGE = '/apps/nexcore/stacks';

type MasterRow = StackRow & { config: MasterConfig };
type ReplicaRow = StackRow & { config: ReplicaConfig };

function isMaster(row: StackRow): row is MasterRow {
  return row.config?.role === 'master';
}
function isReplica(row: StackRow): row is ReplicaRow {
  return row.config?.role === 'replica';
}

/** `owner/repo@branch` of a replica, normalized like build targets. */
function replicaTarget(config: ReplicaConfig) {
  return `${normalizeRepository(config.repository)}@${config.branch}`;
}

function replicaLink(target: string, masterUrl: string) {
  // A replica serves the whole repository branch; a #module only picks what the master builds.
  const source = targetSource(target);
  const at = source.lastIndexOf('@');
  const query = new URLSearchParams({
    role: 'replica',
    repository: source.slice(0, at),
    branch: source.slice(at + 1),
    ...(masterUrl ? { masterUrl } : {}),
  });
  return `${STACKS_PAGE}?${query}`;
}

/**
 * The repositories a master builds, each with the replica stacks that serve it.
 * Adding or removing one updates the master's build targets through Vessel's
 * review; replicas stay separate stacks that the administrator deploys.
 */
export function RepositoriesPage({
  compose,
}: {
  compose: NativeExtensionCompose | undefined;
}) {
  const id = useId();
  const { owned, rows, loaded, error, reload } = useNexCoreStacks(compose);
  const [masterKey, setMasterKey] = useState('');
  const [adding, setAdding] = useState('');
  const [busy, setBusy] = useState(false);
  const [status, setStatus] = useState('');

  if (!compose)
    return (
      <section className={styles.root} aria-label="NexCore repositories">
        <p role="status">
          This extension needs the Compose deployment and label read grants.
          Approve them in Settings → Extensions.
        </p>
      </section>
    );

  const masters = rows.filter(isMaster);
  const replicas = rows.filter(isReplica);
  const master = masters.find((row) => keyOf(row) === masterKey) ?? masters[0];
  const targets = master?.config.buildTargets ?? [];
  const parsed = parseBuildTargets(adding);
  const newTargets = parsed.targets.filter((t) => !targets.includes(t));
  // Replicas name no master, so the ones for other repositories are listed apart.
  const unmatched = replicas.filter(
    (row) => !targets.map(targetSource).includes(replicaTarget(row.config))
  );
  // A replica's master URL is the best guess for the next one.
  const knownMasterUrl = replicas[0]?.config.masterUrl ?? '';

  async function saveTargets(buildTargets: string[], done: string) {
    if (!compose || !master || busy) return false;
    const config: MasterConfig = { ...master.config, buildTargets };
    const problems = validate(config);
    if (problems.length) {
      setStatus(problems.join(' '));
      return false;
    }
    const file = buildStack(config);
    setBusy(true);
    setStatus('Waiting for your review in Vessel…');
    try {
      const result = await compose.deploy({
        environmentId: master.stack.environmentId,
        stackId: master.stack.id,
        name: master.stack.name,
        stackFileContent: file.stackFileContent,
        env: file.env,
      });
      if (!result) {
        setStatus('Cancelled. The master was not changed.');
        return false;
      }
      setStatus(
        `${done} Updating ${master.stack.name}; leave the secrets empty in the review to keep them.`
      );
      reload();
      return true;
    } catch (cause) {
      setStatus(deployError(cause, file.publishesPorts));
      return false;
    } finally {
      setBusy(false);
    }
  }

  return (
    <section className={styles.root} aria-label="NexCore repositories">
      <header className={styles.header}>
        <p className={styles.help}>
          The repositories the master builds. Each push to one is built once and
          served by the replica stacks linked below.
        </p>
        <button
          type="button"
          className={styles.button}
          disabled={busy}
          onClick={reload}
        >
          Refresh
        </button>
      </header>

      {error && <p role="alert">{error}</p>}
      {!loaded && !error && <p role="status">Loading NexCore stacks…</p>}
      {loaded && !master && (
        <div className={styles.card}>
          <p role="status">
            No NexCore master yet. <a href={STACKS_PAGE}>Deploy a master</a>{' '}
            first; its build targets show up here.
          </p>
        </div>
      )}

      {master && (
        <div className={styles.card}>
          {masters.length > 1 ? (
            <label className={styles.field}>
              Master
              <select
                value={keyOf(master)}
                disabled={busy}
                onChange={(event) => setMasterKey(event.target.value)}
              >
                {masters.map((row) => (
                  <option key={keyOf(row)} value={keyOf(row)}>
                    {row.stack.name} ·{' '}
                    {environmentName(owned, row.stack.environmentId)}
                  </option>
                ))}
              </select>
            </label>
          ) : (
            <p>
              Master <a href={stackHref(master.stack)}>{master.stack.name}</a>{' '}
              on {environmentName(owned, master.stack.environmentId)}
            </p>
          )}

          <div className={styles.table}>
            <table>
              <thead>
                <tr>
                  <th scope="col">Repository</th>
                  <th scope="col">Replica stacks</th>
                  <th scope="col">
                    <span className={styles.visuallyHidden}>Actions</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {targets.map((target) => {
                  const serving = replicas.filter(
                    (row) => replicaTarget(row.config) === targetSource(target)
                  );
                  return (
                    <tr key={target}>
                      <td>{target}</td>
                      <td>
                        {serving.length === 0 ? (
                          <span className={styles.help}>
                            No replica serves it yet.
                          </span>
                        ) : (
                          <ul className={styles.workloads}>
                            {serving.map((row) => (
                              <li key={keyOf(row)}>
                                <a href={stackHref(row.stack)}>
                                  {row.stack.name}
                                </a>{' '}
                                <span className={styles.badge}>
                                  {environmentName(
                                    owned,
                                    row.stack.environmentId
                                  )}
                                  {row.workloads?.[0]
                                    ? ` · ${row.workloads[0].state || 'unknown'}`
                                    : ''}
                                </span>
                              </li>
                            ))}
                          </ul>
                        )}
                      </td>
                      <td>
                        <div className={styles.actions}>
                          <a
                            className={styles.button}
                            href={replicaLink(target, knownMasterUrl)}
                          >
                            Deploy a replica for {target}
                          </a>
                          <button
                            type="button"
                            className={styles.button}
                            disabled={busy || targets.length === 1}
                            title={
                              targets.length === 1
                                ? 'A master needs at least one build target'
                                : undefined
                            }
                            onClick={() =>
                              void saveTargets(
                                targets.filter((t) => t !== target),
                                `Removed ${target}.`
                              )
                            }
                          >
                            Remove {target}
                          </button>
                        </div>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>

          <form
            className={styles.group}
            aria-labelledby={`${id}-add`}
            onSubmit={(event) => {
              event.preventDefault();
              if (parsed.invalid.length || newTargets.length === 0) return;
              void saveTargets(
                [...targets, ...newTargets],
                `Added ${newTargets.join(', ')}.`
              ).then((saved) => saved && setAdding(''));
            }}
          >
            <h3 id={`${id}-add`}>Add repositories</h3>
            <label className={styles.field}>
              Repository
              <input
                value={adding}
                disabled={busy}
                placeholder="owner/repo@main"
                onChange={(event) => setAdding(event.target.value)}
              />
              <span className={styles.help}>
                owner/repo@branch, or a GitHub URL; several separated by spaces.
                The master&apos;s GitHub token needs read access, and the
                repository needs a webhook to the master.
              </span>
            </label>
            {parsed.invalid.length > 0 && (
              <p role="alert">Not a repository: {parsed.invalid.join(', ')}</p>
            )}
            <div className={styles.actions}>
              <button
                type="submit"
                className={styles.button}
                disabled={
                  busy || parsed.invalid.length > 0 || newTargets.length === 0
                }
              >
                Review and add
              </button>
            </div>
          </form>
          <p role="status" aria-live="polite">
            {status}
          </p>
        </div>
      )}

      {loaded && unmatched.length > 0 && (
        <div className={styles.card}>
          <h3>Replicas for repositories this master does not build</h3>
          <ul className={styles.workloads}>
            {unmatched.map((row) => (
              <li key={keyOf(row)}>
                <a href={stackHref(row.stack)}>{row.stack.name}</a> ·{' '}
                {replicaTarget(row.config)} ·{' '}
                {environmentName(owned, row.stack.environmentId)}
              </li>
            ))}
          </ul>
        </div>
      )}
    </section>
  );
}
