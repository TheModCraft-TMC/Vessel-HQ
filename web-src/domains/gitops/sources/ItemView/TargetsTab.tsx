import { useState } from 'react';
import { Plus, Target, Trash2 } from 'lucide-react';
import { type PortainerGitOpsTarget } from '@api/types.gen';

import { useCurrentUser } from '@/core/session/useUser';
import { useEnvironmentList } from '@/domains/environments/queries/useEnvironmentList';
import { Button } from '@/ui/components/buttons';
import { LoadingButton } from '@/ui/components/buttons/LoadingButton';
import { Input } from '@/ui/components/forms/Input/Input';
import { Select } from '@/ui/components/forms/Input/Select';
import { usePreventFormExit } from '@/ui/components/forms/usePreventFormExit';
import { StickyFooter } from '@/ui/components/StickyFooter/StickyFooter';
import { Widget } from '@/ui/components/Widget';
import { notifySuccess } from '@/ui/components/toast/notifications';

import { SourceDetail } from '../queries/useSource';
import { useUpdateSourceTargetsMutation } from '../queries/useUpdateSourceTargetsMutation';

interface Props {
  source: SourceDetail;
  isEditing: boolean;
  onEditingChange: (isEditing: boolean) => void;
}

interface TargetRow {
  key: number;
  name: string;
  aliases: string;
  environmentId: number;
}

const NAME_PATTERN = /^[a-z0-9][a-z0-9._-]{0,62}$/;

export function TargetsTab({ source, isEditing, onEditingChange }: Props) {
  const { isPureAdmin } = useCurrentUser();
  const { environments } = useEnvironmentList({ pageLimit: 0 });
  function environmentName(id?: number) {
    return (
      environments.find((environment) => environment.Id === id)?.Name ??
      `Environment ${id}`
    );
  }

  if (isEditing && isPureAdmin) {
    return (
      <TargetsForm
        source={source}
        environments={environments.map((environment) => ({
          value: environment.Id,
          label: environment.Name,
        }))}
        onClose={() => onEditingChange(false)}
      />
    );
  }

  const targets = source.targets ?? [];

  return (
    <Widget>
      <Widget.Title title="Deployment targets" icon={Target} />
      <Widget.Body>
        <TargetsHelp />
        {targets.length === 0 ? (
          <p className="text-muted mb-0" data-cy="source-targets-empty">
            No deployment targets. A portainer.yml of this source cannot name an
            environment.
          </p>
        ) : (
          <table className="table" data-cy="source-targets-table">
            <thead>
              <tr>
                <th>Name</th>
                <th>Aliases</th>
                <th>Environment</th>
              </tr>
            </thead>
            <tbody>
              {targets.map((target) => (
                <tr key={target.name}>
                  <td>
                    {target.name}
                    {target.name === source.defaultTarget && (
                      <span className="text-muted"> (default)</span>
                    )}
                  </td>
                  <td>{target.aliases?.join(', ') || '-'}</td>
                  <td>{environmentName(target.environmentId)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </Widget.Body>
    </Widget>
  );
}

function TargetsHelp() {
  return (
    <p className="text-muted">
      A <code>portainer.yml</code> with <code>version: 2</code> can name one of
      these targets in <code>deploy.environment</code>. A stack that names
      another environment than the one it runs on is not deployed, and Vessel HQ
      never falls back to another environment. Repository discovery deploys to
      the default target when a <code>portainer.yml</code> names none.
    </p>
  );
}

function toRows(targets: Array<PortainerGitOpsTarget>): Array<TargetRow> {
  return targets.map((target, index) => ({
    key: index,
    name: target.name ?? '',
    aliases: (target.aliases ?? []).join(', '),
    environmentId: target.environmentId ?? 0,
  }));
}

function splitAliases(aliases: string) {
  return aliases
    .split(',')
    .map((alias) => alias.trim().toLowerCase())
    .filter(Boolean);
}

export function validateTargets(rows: Array<TargetRow>): string | undefined {
  const seen = new Set<string>();

  for (const row of rows) {
    const names = [row.name.trim().toLowerCase(), ...splitAliases(row.aliases)];
    for (const name of names) {
      if (!NAME_PATTERN.test(name)) {
        return `"${name}" must be lowercase letters, digits, '.', '_' or '-', starting with a letter or digit`;
      }

      if (seen.has(name)) {
        return `"${name}" is used twice`;
      }

      seen.add(name);
    }

    if (!row.environmentId) {
      return `Choose an environment for "${row.name}"`;
    }
  }

  return undefined;
}

function TargetsForm({
  source,
  environments,
  onClose,
}: {
  source: SourceDetail;
  environments: Array<{ value: number; label: string }>;
  onClose: () => void;
}) {
  const initialRows = toRows(source.targets ?? []);
  const [rows, setRows] = useState(initialRows);
  const [defaultTarget, setDefaultTarget] = useState(
    source.defaultTarget ?? ''
  );
  const [nextKey, setNextKey] = useState(initialRows.length);
  const updateTargets = useUpdateSourceTargetsMutation(source.id);

  const dirty =
    JSON.stringify(rows) !== JSON.stringify(initialRows) ||
    defaultTarget !== (source.defaultTarget ?? '');
  usePreventFormExit(() => dirty && !updateTargets.isSuccess);

  const error = validateTargets(rows);
  const defaultOptions = [
    { value: '', label: 'No default' },
    ...rows
      .map((row) => row.name.trim().toLowerCase())
      .filter(Boolean)
      .map((name) => ({ value: name, label: name })),
  ];

  function update(key: number, change: Partial<TargetRow>) {
    setRows((current) =>
      current.map((row) => (row.key === key ? { ...row, ...change } : row))
    );
  }

  function save() {
    updateTargets.mutate(
      {
        targets: rows.map((row) => ({
          name: row.name.trim().toLowerCase(),
          aliases: splitAliases(row.aliases),
          environmentId: row.environmentId,
        })),
        defaultTarget: defaultOptions.some(
          (option) => option.value === defaultTarget
        )
          ? defaultTarget
          : '',
      },
      {
        onSuccess: () => {
          notifySuccess('Deployment targets updated', '');
          onClose();
        },
      }
    );
  }

  return (
    <StickyFooter.Container>
      <form
        className="space-y-4"
        noValidate
        onSubmit={(event) => {
          event.preventDefault();
          save();
        }}
      >
        <Widget>
          <Widget.Title title="Deployment targets" icon={Target} />
          <Widget.Body>
            <TargetsHelp />
            <table className="table" data-cy="source-targets-form">
              <thead>
                <tr>
                  <th>Name</th>
                  <th>Aliases (comma separated)</th>
                  <th>Environment</th>
                  <th aria-label="Actions" />
                </tr>
              </thead>
              <tbody>
                {rows.map((row, index) => (
                  <tr key={row.key}>
                    <td>
                      <Input
                        aria-label={`Name of target ${index + 1}`}
                        value={row.name}
                        placeholder="node4"
                        onChange={(event) =>
                          update(row.key, { name: event.target.value })
                        }
                        data-cy={`source-target-name-${index}`}
                      />
                    </td>
                    <td>
                      <Input
                        aria-label={`Aliases of target ${index + 1}`}
                        value={row.aliases}
                        placeholder="edge, primary"
                        onChange={(event) =>
                          update(row.key, { aliases: event.target.value })
                        }
                        data-cy={`source-target-aliases-${index}`}
                      />
                    </td>
                    <td>
                      <Select
                        aria-label={`Environment of target ${index + 1}`}
                        value={row.environmentId}
                        options={[
                          { value: 0, label: 'Choose an environment' },
                          ...environments,
                        ]}
                        onChange={(event) =>
                          update(row.key, {
                            environmentId: Number(event.target.value),
                          })
                        }
                        data-cy={`source-target-environment-${index}`}
                      />
                    </td>
                    <td>
                      <Button
                        type="button"
                        color="dangerlight"
                        icon={Trash2}
                        aria-label={`Remove target ${index + 1}`}
                        onClick={() =>
                          setRows((current) =>
                            current.filter((other) => other.key !== row.key)
                          )
                        }
                        data-cy={`source-target-remove-${index}`}
                      />
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>

            <Button
              type="button"
              color="default"
              icon={Plus}
              onClick={() => {
                setRows((current) => [
                  ...current,
                  { key: nextKey, name: '', aliases: '', environmentId: 0 },
                ]);
                setNextKey(nextKey + 1);
              }}
              data-cy="source-target-add"
            >
              Add target
            </Button>

            <div className="mt-4 max-w-sm">
              <label htmlFor="source-default-target">Default target</label>
              <Select
                id="source-default-target"
                value={defaultTarget}
                options={defaultOptions}
                onChange={(event) => setDefaultTarget(event.target.value)}
                data-cy="source-default-target"
              />
            </div>

            {rows.length > 0 && error && (
              <p className="text-error mt-2 mb-0" role="alert">
                {error}
              </p>
            )}
          </Widget.Body>
        </Widget>

        <StickyFooter className="gap-4">
          <Button
            type="button"
            color="default"
            onClick={onClose}
            data-cy="cancel-source-targets-button"
          >
            Cancel
          </Button>
          <LoadingButton
            isLoading={updateTargets.isLoading}
            loadingText="Saving..."
            disabled={!dirty || Boolean(error)}
            data-cy="save-source-targets-button"
          >
            Save Changes
          </LoadingButton>
        </StickyFooter>
      </form>
    </StickyFooter.Container>
  );
}
