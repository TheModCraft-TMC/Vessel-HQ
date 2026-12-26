'use client';
import { useEffect, useId, useState } from 'react';

import type { NativeExtensionCompose } from '@/core/native-extensions/sdk';

import {
  BUILDER_KINDS,
  DEFAULT_CHANNEL,
  LABEL_PREFIX,
  PLATFORMS,
  ROLES,
  buildStack,
  defaultConfig,
  normalizeRepository,
  parseBuildTargets,
  validBranch,
  validStackName,
  validate,
  type BuilderKind,
  type Platform,
  type Role,
  type StackConfig,
} from './compose';
import {
  deployError,
  environmentName,
  stackHref,
  useNexCoreStacks,
  type StackRow,
} from './data';
import styles from './index.module.css';

const ROLE_TITLES: Record<Role, string> = {
  master: 'Master',
  builders: 'Builders',
  replica: 'Replica',
};

const ROLE_HELP: Record<Role, string> = {
  master:
    'Receives GitHub webhooks, signs releases and hands out build jobs. Holds the GitHub token and the signing key. Builders added here run on the same host.',
  builders:
    'Builds jobs for a master on another host. Holds only the builder token. Runs repository code, so keep it away from hosts with secrets.',
  replica:
    'Serves one repository and branch. Downloads signed packages from the master and swaps them in without downtime. Holds only the master token.',
};

/** Where a new master's builders run. */
type BuilderPlacement = 'same' | 'other' | 'none';

const BUILDER_PLACEMENTS: ReadonlyArray<readonly [BuilderPlacement, string]> = [
  ['same', 'With the master'],
  ['other', 'In their own stack'],
  ['none', 'None for now'],
];

interface Editing {
  stackId: number;
  environmentId: number;
  name: string;
}

interface Fields {
  role: Role;
  name: string;
  environmentId: string;
  channel: string;
  targets: string;
  platforms: Platform[];
  masterPort: string;
  builders: BuilderKind[];
  instances: string;
  masterUrl: string;
  repository: string;
  branch: string;
  publicKey: string;
  sitePort: string;
  /** New masters only: builders next to the master, in another stack, or none. */
  placement: BuilderPlacement;
  buildersEnvironmentId: string;
  /** How builders in another environment reach the master. */
  buildersMasterUrl: string;
}

function emptyFields(role: Role, environmentId = ''): Fields {
  return fieldsFrom(defaultConfig(role), '', environmentId);
}

function fieldsFrom(
  config: StackConfig,
  name: string,
  environmentId: string
): Fields {
  const fields: Fields = {
    role: config.role,
    name,
    environmentId,
    channel: config.channel,
    targets: '',
    platforms: ['linux-x64'],
    masterPort: '',
    builders: ['node'],
    instances: '1',
    masterUrl: '',
    repository: '',
    branch: 'main',
    publicKey: '',
    sitePort: '',
    placement: 'same',
    buildersEnvironmentId: '',
    buildersMasterUrl: '',
  };
  switch (config.role) {
    case 'master':
      return {
        ...fields,
        targets: config.buildTargets.join('\n'),
        platforms: config.platforms,
        masterPort: config.port === undefined ? '' : String(config.port),
        builders: config.builders,
      };
    case 'builders':
      return {
        ...fields,
        masterUrl: config.masterUrl,
        builders: config.builders,
        instances: String(config.instances),
      };
    case 'replica':
    default:
      return {
        ...fields,
        masterUrl: config.masterUrl,
        repository: config.repository,
        branch: config.branch,
        publicKey: config.publicKey,
        sitePort: config.port === undefined ? '' : String(config.port),
      };
  }
}

function port(text: string) {
  return text.trim() === '' ? undefined : Number(text.trim());
}

function toConfig(fields: Fields): StackConfig {
  const channel = fields.channel.trim();
  switch (fields.role) {
    case 'master':
      return {
        role: 'master',
        channel,
        buildTargets: parseBuildTargets(fields.targets).targets,
        platforms: PLATFORMS.filter((p) => fields.platforms.includes(p)),
        port: port(fields.masterPort),
        builders:
          fields.placement === 'same'
            ? BUILDER_KINDS.filter((k) => fields.builders.includes(k))
            : [],
      };
    case 'builders':
      return {
        role: 'builders',
        channel,
        masterUrl: fields.masterUrl.trim(),
        builders: BUILDER_KINDS.filter((k) => fields.builders.includes(k)),
        instances: Number(fields.instances),
      };
    case 'replica':
    default:
      return {
        role: 'replica',
        channel,
        masterUrl: fields.masterUrl.trim(),
        repository: fields.repository.trim(),
        branch: fields.branch.trim(),
        publicKey: fields.publicKey.trim(),
        port: port(fields.sitePort),
      };
  }
}

function roleOf(row: StackRow) {
  if (row.config) return row.config.role;
  const roles = new Set(
    row.workloads?.map((w) => w.labels[`${LABEL_PREFIX}role`]).filter(Boolean)
  );
  if (roles.has('master')) return 'master';
  if (roles.has('replica')) return 'replica';
  if (roles.has('builder')) return 'builders';
  return undefined;
}

function toggle<T>(list: T[], value: T, on: boolean) {
  return on
    ? list.includes(value)
      ? list
      : [...list, value]
    : list.filter((item) => item !== value);
}

/** Deploys and lists NexCore master, builder and replica stacks. */
/**
 * Fields to start with. The Repositories page links here with
 * `?role=replica&repository=owner/repo&branch=main` to prefill a replica.
 */
function initialFields(): Fields {
  const params = new URLSearchParams(
    typeof window === 'undefined' ? '' : window.location.search
  );
  if (params.get('role') !== 'replica') return emptyFields('master');
  const repository = normalizeRepository(params.get('repository') ?? '');
  const branch = params.get('branch') ?? '';
  return {
    ...emptyFields('replica'),
    repository,
    branch: validBranch(branch) ? branch : 'main',
    masterUrl: params.get('masterUrl') ?? '',
  };
}

/** Deploys and lists NexCore master, builder and replica stacks. */
export function StacksPage({
  compose,
}: {
  compose: NativeExtensionCompose | undefined;
}) {
  const id = useId();
  const { owned, rows, loaded, error, reload } = useNexCoreStacks(compose);
  const [fields, setFields] = useState<Fields>(initialFields);
  const [editing, setEditing] = useState<Editing>();
  const [busy, setBusy] = useState(false);
  const [status, setStatus] = useState('');

  const environments = owned?.environmentIds ?? [];
  const firstEnvironment = environments.length ? String(environments[0]) : '';
  // Default both environment choices once the approved list is known.
  useEffect(() => {
    if (!firstEnvironment) return;
    setFields((current) =>
      current.environmentId && current.buildersEnvironmentId
        ? current
        : {
            ...current,
            environmentId: current.environmentId || firstEnvironment,
            buildersEnvironmentId:
              current.buildersEnvironmentId || firstEnvironment,
          }
    );
  }, [firstEnvironment]);

  const loadMessage = error
    ? error
    : !loaded
      ? 'Loading NexCore stacks…'
      : rows.length
        ? `${rows.length} NexCore stack${rows.length === 1 ? '' : 's'}.`
        : 'No NexCore stacks yet. Deploy a master first.';

  if (!compose)
    return (
      <section className={styles.root} aria-label="NexCore">
        <h2>NexCore</h2>
        <p role="status">
          This extension needs the Compose deployment and label read grants.
          Approve them in Settings → Extensions.
        </p>
      </section>
    );

  const config = toConfig(fields);
  // A new master whose builders run in their own stack, maybe on another host.
  const separateBuilders =
    !editing && fields.role === 'master' && fields.placement === 'other';
  const buildersName = `${fields.name}-builders`;
  const buildersConfig: StackConfig = {
    role: 'builders',
    channel: config.channel,
    masterUrl: fields.buildersMasterUrl.trim(),
    builders: BUILDER_KINDS.filter((k) => fields.builders.includes(k)),
    instances: Number(fields.instances),
  };
  const invalidTargets =
    fields.role === 'master' ? parseBuildTargets(fields.targets).invalid : [];
  const problems = [
    ...(editing || validStackName(fields.name)
      ? []
      : [
          'Stack name must use lowercase letters, digits, - or _ (up to 63 characters).',
        ]),
    ...(fields.environmentId === '' ? ['Choose an environment.'] : []),
    ...invalidTargets.map((target) => `Build target ${target} is invalid.`),
    ...validate(config),
    ...(separateBuilders
      ? [
          ...(fields.buildersEnvironmentId === ''
            ? ['Choose an environment for the builders.']
            : []),
          ...(fields.name && !validStackName(buildersName)
            ? ['Stack name is too long for the builders stack.']
            : []),
          ...validate(buildersConfig).map((problem) =>
            problem.startsWith('Master URL')
              ? 'Master URL for builders must be http(s)://host[:port] without credentials.'
              : problem
          ),
        ]
      : []),
  ];

  function update(patch: Partial<Fields>) {
    setFields((current) => ({ ...current, ...patch }));
  }

  function startNew(role: Role) {
    setEditing(undefined);
    setFields((current) => emptyFields(role, current.environmentId));
    setStatus('');
  }

  function startEdit(row: StackRow) {
    if (!row.config) return;
    setEditing({
      stackId: row.stack.id,
      environmentId: row.stack.environmentId,
      name: row.stack.name,
    });
    setFields(
      fieldsFrom(row.config, row.stack.name, String(row.stack.environmentId))
    );
    setStatus(`Editing ${row.stack.name}. Leave secrets empty to keep them.`);
  }

  /** Opens Vessel's review for one stack; `undefined` means cancelled. */
  async function deployOne(
    target: { environmentId: number; stackId?: number; name: string },
    stack: StackConfig
  ) {
    const file = buildStack(stack);
    try {
      return await compose!.deploy({
        ...target,
        stackFileContent: file.stackFileContent,
        env: file.env,
      });
    } catch (cause) {
      throw new Error(deployError(cause, file.publishesPorts), { cause });
    }
  }

  async function deploy() {
    if (!compose || busy || problems.length) return;
    const name = editing ? editing.name : fields.name;
    setBusy(true);
    setStatus('Waiting for your review in Vessel…');
    try {
      const result = await deployOne(
        {
          environmentId: editing
            ? editing.environmentId
            : Number(fields.environmentId),
          stackId: editing?.stackId,
          name,
        },
        config
      );
      if (!result) {
        setStatus('Cancelled. Nothing was deployed.');
        return;
      }
      let message = `${result.mode === 'create' ? 'Creating' : 'Updating'} stack ${name}.`;
      if (separateBuilders) {
        setStatus(`${message} Now review the builders stack ${buildersName}…`);
        const builders = await deployOne(
          {
            environmentId: Number(fields.buildersEnvironmentId),
            name: buildersName,
          },
          buildersConfig
        );
        message += builders
          ? ` Creating builders stack ${buildersName}.`
          : ' The builders stack was cancelled; deploy it later with the Builders role.';
      }
      setStatus(`${message} Vessel deploys in the background.`);
      setEditing(undefined);
      setFields((current) => emptyFields(current.role, current.environmentId));
      reload();
    } catch (cause) {
      setStatus(cause instanceof Error ? cause.message : 'Deployment failed.');
      reload();
    } finally {
      setBusy(false);
    }
  }

  return (
    <section className={styles.root} aria-label="NexCore">
      <header className={styles.header}>
        <div>
          <h2>NexCore</h2>
          <p className={styles.help}>
            Build each push once and serve it from every replica. GitHub
            webhooks reach the master, builders turn source into signed
            packages, and replicas swap them in.
          </p>
        </div>
        <button
          type="button"
          className={styles.button}
          disabled={busy}
          onClick={reload}
        >
          Refresh
        </button>
      </header>

      <div className={styles.card}>
        <h3>Stacks</h3>
        <p role="status" aria-live="polite">
          {loadMessage}
        </p>
        {rows.length > 0 && (
          <div className={styles.table}>
            <table>
              <thead>
                <tr>
                  <th scope="col">Stack</th>
                  <th scope="col">Environment</th>
                  <th scope="col">Role</th>
                  <th scope="col">Containers</th>
                  <th scope="col">
                    <span className={styles.visuallyHidden}>Actions</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {rows.map((row) => {
                  const role = roleOf(row);
                  return (
                    <tr key={`${row.stack.environmentId}-${row.stack.id}`}>
                      <td>
                        <a href={stackHref(row.stack)}>{row.stack.name}</a>
                      </td>
                      <td>{environmentName(owned, row.stack.environmentId)}</td>
                      <td>
                        {role ? ROLE_TITLES[role] : 'Unknown'}
                        {row.config?.role === 'replica' && (
                          <div className={styles.help}>
                            {row.config.repository}@{row.config.branch}
                          </div>
                        )}
                      </td>
                      <td>
                        {row.error ? (
                          <span>{row.error}</span>
                        ) : (
                          <ul className={styles.workloads}>
                            {row.workloads?.map((w) => (
                              <li key={w.name}>
                                <span className={styles.badge}>
                                  {w.service || w.name}: {w.state || 'unknown'}
                                </span>
                              </li>
                            ))}
                          </ul>
                        )}
                      </td>
                      <td>
                        <button
                          type="button"
                          className={styles.button}
                          disabled={busy || !row.config}
                          title={
                            row.config
                              ? undefined
                              : 'No NexCore settings found on this stack'
                          }
                          onClick={() => startEdit(row)}
                        >
                          Edit {row.stack.name}
                        </button>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </div>

      <form
        className={styles.card}
        aria-labelledby={`${id}-form-title`}
        onSubmit={(event) => {
          event.preventDefault();
          void deploy();
        }}
      >
        <h3 id={`${id}-form-title`}>
          {editing ? `Edit ${editing.name}` : 'Deploy a NexCore stack'}
        </h3>

        {!editing && (
          <div className={styles.group}>
            <label className={styles.field}>
              Role
              <select
                value={fields.role}
                disabled={busy}
                onChange={(event) => startNew(event.target.value as Role)}
              >
                {ROLES.map((role) => (
                  <option key={role} value={role}>
                    {ROLE_TITLES[role]}
                  </option>
                ))}
              </select>
            </label>
            <p className={styles.help}>{ROLE_HELP[fields.role]}</p>
          </div>
        )}

        {!editing && (
          <div className={styles.row}>
            <label className={styles.field}>
              Stack name
              <input
                value={fields.name}
                disabled={busy}
                placeholder={`nexcore-${fields.role}`}
                onChange={(event) => update({ name: event.target.value })}
              />
            </label>
            <label className={styles.field}>
              {fields.role === 'master' ? 'Master environment' : 'Environment'}
              <select
                value={fields.environmentId}
                disabled={busy || environments.length === 0}
                onChange={(event) =>
                  update({ environmentId: event.target.value })
                }
              >
                {environments.length === 0 && (
                  <option value="">No approved environment</option>
                )}
                {environments.map((environmentId) => (
                  <option key={environmentId} value={String(environmentId)}>
                    {environmentName(owned, environmentId)}
                  </option>
                ))}
              </select>
            </label>
          </div>
        )}

        {fields.role === 'master' && (
          <>
            <label className={styles.field}>
              Build targets
              <textarea
                rows={4}
                value={fields.targets}
                disabled={busy}
                placeholder={'owner/site@main\nowner/api@main'}
                onChange={(event) => update({ targets: event.target.value })}
              />
              <span className={styles.help}>
                One owner/repo@branch per line. Only these repositories are ever
                built.
              </span>
            </label>
            <fieldset className={styles.group}>
              <legend>Replica platforms</legend>
              <div className={styles.row}>
                {PLATFORMS.map((platform) => (
                  <label key={platform}>
                    <input
                      type="checkbox"
                      checked={fields.platforms.includes(platform)}
                      disabled={busy}
                      onChange={(event) =>
                        update({
                          platforms: toggle(
                            fields.platforms,
                            platform,
                            event.target.checked
                          ),
                        })
                      }
                    />{' '}
                    {platform}
                  </label>
                ))}
              </div>
              <p className={styles.help}>
                Node SSR and Rust need a builder on each platform.
              </p>
            </fieldset>
            <label className={styles.field}>
              Webhook port on the host
              <input
                inputMode="numeric"
                value={fields.masterPort}
                disabled={busy}
                onChange={(event) => update({ masterPort: event.target.value })}
              />
              <span className={styles.help}>
                Put HTTPS in front of it. Leave empty to publish nothing.
              </span>
            </label>
          </>
        )}

        {fields.role === 'master' && !editing && (
          <fieldset className={styles.group}>
            <legend>Builders</legend>
            <label className={styles.field}>
              Where builders run
              <select
                value={fields.placement}
                disabled={busy}
                onChange={(event) =>
                  update({ placement: event.target.value as BuilderPlacement })
                }
              >
                {BUILDER_PLACEMENTS.map(([value, label]) => (
                  <option key={value} value={value}>
                    {label}
                  </option>
                ))}
              </select>
            </label>
            <p className={styles.help}>
              {fields.placement === 'same'
                ? 'Builders run in the master stack, on the master environment.'
                : fields.placement === 'other'
                  ? 'Builders get their own stack on the environment you choose, so repository code runs away from the signing key. Vessel asks you to review both stacks.'
                  : 'Deploy builders later with the Builders role. Nothing is built until one connects.'}
            </p>
            {fields.placement === 'other' && (
              <div className={styles.row}>
                <label className={styles.field}>
                  Builders environment
                  <select
                    value={fields.buildersEnvironmentId}
                    disabled={busy || environments.length === 0}
                    onChange={(event) =>
                      update({ buildersEnvironmentId: event.target.value })
                    }
                  >
                    {environments.length === 0 && (
                      <option value="">No approved environment</option>
                    )}
                    {environments.map((environmentId) => (
                      <option key={environmentId} value={String(environmentId)}>
                        {environmentName(owned, environmentId)}
                      </option>
                    ))}
                  </select>
                </label>
                <label className={styles.field}>
                  Master URL for builders
                  <input
                    value={fields.buildersMasterUrl}
                    disabled={busy}
                    placeholder="https://nexcore.example.com"
                    onChange={(event) =>
                      update({ buildersMasterUrl: event.target.value })
                    }
                  />
                  <span className={styles.help}>
                    How the builders reach the master, usually its public HTTPS
                    address.
                  </span>
                </label>
              </div>
            )}
          </fieldset>
        )}

        {(fields.role === 'builders' ||
          (fields.role === 'master' && fields.placement !== 'none')) && (
          <fieldset className={styles.group}>
            <legend>
              {fields.role === 'master' && fields.placement === 'same'
                ? 'Builders on the master host'
                : 'Builder kinds'}
            </legend>
            <div className={styles.row}>
              {BUILDER_KINDS.map((kind) => (
                <label key={kind}>
                  <input
                    type="checkbox"
                    checked={fields.builders.includes(kind)}
                    disabled={busy}
                    onChange={(event) =>
                      update({
                        builders: toggle(
                          fields.builders,
                          kind,
                          event.target.checked
                        ),
                      })
                    }
                  />{' '}
                  {kind}
                </label>
              ))}
            </div>
            <p className={styles.help}>
              Always-on builders, one container per kind. NexCore&apos;s scaler
              needs the Docker socket, which extension stacks cannot mount.
            </p>
          </fieldset>
        )}

        {(fields.role === 'builders' || separateBuilders) && (
          <label className={styles.field}>
            Builders per kind
            <input
              type="number"
              min={1}
              max={4}
              value={fields.instances}
              disabled={busy}
              onChange={(event) => update({ instances: event.target.value })}
            />
          </label>
        )}

        {(fields.role === 'builders' || fields.role === 'replica') && (
          <label className={styles.field}>
            Master URL
            <input
              value={fields.masterUrl}
              disabled={busy}
              placeholder="https://nexcore.example.com"
              onChange={(event) => update({ masterUrl: event.target.value })}
            />
          </label>
        )}

        {fields.role === 'replica' && (
          <>
            <div className={styles.row}>
              <label className={styles.field}>
                Repository
                <input
                  value={fields.repository}
                  disabled={busy}
                  placeholder="owner/site"
                  onChange={(event) =>
                    update({ repository: event.target.value })
                  }
                />
              </label>
              <label className={styles.field}>
                Branch
                <input
                  value={fields.branch}
                  disabled={busy}
                  onChange={(event) => update({ branch: event.target.value })}
                />
              </label>
            </div>
            <label className={styles.field}>
              Release public key
              <input
                value={fields.publicKey}
                disabled={busy}
                spellCheck={false}
                onChange={(event) => update({ publicKey: event.target.value })}
              />
              <span className={styles.help}>
                RELEASE_PUBLIC_KEY from nexcore keygen. It is public; the
                private key belongs on the master only.
              </span>
            </label>
            <label className={styles.field}>
              Site port on the host
              <input
                inputMode="numeric"
                value={fields.sitePort}
                disabled={busy}
                onChange={(event) => update({ sitePort: event.target.value })}
              />
              <span className={styles.help}>
                Leave empty to publish nothing.
              </span>
            </label>
          </>
        )}

        <label className={styles.field}>
          Image channel
          <input
            value={fields.channel}
            disabled={busy}
            placeholder={DEFAULT_CHANNEL}
            onChange={(event) => update({ channel: event.target.value })}
          />
          <span className={styles.help}>
            Tag suffix of themodcrafttmc/nexcore images, such as master-edge.
          </span>
        </label>

        {problems.length > 0 && (
          <ul className={styles.problems} aria-label="Fix before deploying">
            {problems.map((problem) => (
              <li key={problem}>{problem}</li>
            ))}
          </ul>
        )}

        <p className={styles.help}>
          Vessel shows the file and asks for the secrets in its own dialog. This
          page never sees them.
        </p>
        <div className={styles.actions}>
          <button
            type="submit"
            className={styles.button}
            disabled={busy || problems.length > 0}
          >
            {editing ? 'Review and update' : 'Review and deploy'}
          </button>
          {editing && (
            <button
              type="button"
              className={styles.button}
              disabled={busy}
              onClick={() => startNew(fields.role)}
            >
              Cancel editing
            </button>
          )}
        </div>
        <p role="status" aria-live="polite">
          {status}
        </p>
      </form>
    </section>
  );
}
