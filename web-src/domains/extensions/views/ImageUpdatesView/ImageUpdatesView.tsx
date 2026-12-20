'use client';

import { useId, useState, type FormEvent } from 'react';
import Link from 'next/link';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';

import { useIsPureAdmin } from '@/core/session/useUser';
import { statusIcon } from '@/core/docker/components/ImageStatus/helpers';
import type {
  StackDeliverySnapshot,
  StackImageUpdateResult,
} from '@/core/native-extensions/sdk';
import { StackStatus, StackType, useStacks } from '@/domains/stacks';
import { Button } from '@/ui/components/buttons';
import { Alert } from '@/ui/components/feedback/Alert';
import { Icon } from '@/ui/components/icons/Icon';

import type { ExtensionPermission, ExtensionRecord } from '../../models/types';
import { useExtensions } from '../../queries/useExtensions';
import { invokeStackExtension } from '../../services/slots.service';

interface Props {
  environmentId: number;
  initialStackId?: number;
}

export function StackImageSchedules({ environmentId, initialStackId }: Props) {
  const isAdmin = useIsPureAdmin();
  return (
    isAdmin && (
      <ImageUpdates
        key={environmentId}
        environmentId={environmentId}
        initialStackId={initialStackId}
      />
    )
  );
}

function hasGrant(
  extension: ExtensionRecord,
  capability: ExtensionPermission['capability'],
  environmentId: number,
  stackId: number
) {
  return extension.grants.some(
    (grant) =>
      grant.capability === capability &&
      grant.environmentIds.includes(environmentId) &&
      grant.stackIds?.includes(stackId)
  );
}

function ImageUpdates({ environmentId, initialStackId }: Props) {
  const stacks = useStacks();
  const extensions = useExtensions();
  const [stackId, setStackId] = useState(initialStackId);
  const field = useId();
  if (stacks.isLoading || extensions.isLoading)
    return <p role="status">Loading stacks and approvals…</p>;
  if (stacks.isError || extensions.isError)
    return (
      <p role="alert">Unable to load stacks or verify extension approval.</p>
    );

  const approvals = (extensions.data || []).filter(
    (record) =>
      record.status === 'approved' &&
      record.trustedNativeUI &&
      record.grants.some((grant) => grant.capability === 'ui.native')
  );
  const available = (stacks.data || []).flatMap((stack) => {
    if (
      stack.EndpointId !== environmentId ||
      stack.ReadOnly ||
      stack.Type === StackType.Kubernetes
    )
      return [];
    const readable = approvals.filter((record) =>
      hasGrant(record, 'stacks.images.read', environmentId, stack.Id)
    );
    const extension =
      readable.find((record) =>
        hasGrant(record, 'stacks.images.configure', environmentId, stack.Id)
      ) || readable[0];
    return extension ? [{ stack, extension }] : [];
  });
  const selected = available.find(({ stack }) => stack.Id === stackId);

  return (
    <div className="space-y-5">
      {!available.length ? (
        <p>
          No image update grants cover stacks in this environment. Review the
          stack image update permissions in{' '}
          <Link href="/extensions">Extensions</Link>.
        </p>
      ) : (
        <div className="flex flex-wrap items-center gap-2">
          <label htmlFor={field}>Stack</label>
          <select
            id={field}
            value={selected?.stack.Id || ''}
            onChange={(event) =>
              setStackId(Number(event.target.value) || undefined)
            }
          >
            <option value="">Select a stack</option>
            {available.map(({ stack }) => (
              <option key={stack.Id} value={stack.Id}>
                {stack.Name}
              </option>
            ))}
          </select>
        </div>
      )}
      {selected && (
        <SelectedStack
          key={`${environmentId}:${selected.stack.Id}:${selected.extension.id}:${selected.extension.revision}`}
          environmentId={environmentId}
          stackId={selected.stack.Id}
          extension={selected.extension}
        />
      )}
    </div>
  );
}

function SelectedStack({
  environmentId,
  stackId,
  extension,
}: {
  environmentId: number;
  stackId: number;
  extension: ExtensionRecord;
}) {
  const client = useQueryClient();
  const [confirm, setConfirm] = useState(false);
  const context = { environmentId, stackId };
  const binding = {
    revision: extension.revision,
    packageDigest: extension.manifest.packageDigest,
  };
  function grant(capability: ExtensionPermission['capability']) {
    return hasGrant(extension, capability, environmentId, stackId);
  }
  const snapshot = useQuery(
    [
      'native-extensions',
      'image-updates',
      environmentId,
      stackId,
      extension.id,
      binding.revision,
      binding.packageDigest,
    ],
    () =>
      invokeStackExtension<StackDeliverySnapshot>(
        extension.id,
        'stacks.images.read',
        context,
        binding
      ),
    { retry: false }
  );
  const update = useMutation(
    (version: string) =>
      invokeStackExtension<StackImageUpdateResult>(
        extension.id,
        'stacks.images.update',
        { ...context, version },
        binding
      ),
    { onSuccess: () => client.invalidateQueries(['stacks']) }
  );

  const data = snapshot.data;
  if (snapshot.isLoading) return <p role="status">Checking image status…</p>;
  if (
    snapshot.isError ||
    !data ||
    data.environmentId !== environmentId ||
    data.stackId !== stackId
  )
    return (
      <p role="alert">
        Unable to check image status. Verify the current stack grants.
      </p>
    );

  return (
    <div className="space-y-5">
      <section aria-label="Stack images" className="space-y-3">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <h2 className="text-lg font-semibold">{data.name}</h2>
          <Button
            data-cy="image-updates-refresh"
            disabled={snapshot.isFetching || update.isLoading}
            onClick={() => {
              setConfirm(false);
              update.reset();
              void snapshot.refetch();
            }}
          >
            Reload image indicators
          </Button>
        </div>
        {data.images.length ? (
          <div className="overflow-auto">
            <table className="table">
              <thead>
                <tr>
                  <th scope="col">Workload</th>
                  <th scope="col">Image</th>
                  <th scope="col">Images up to date</th>
                  <th scope="col">Policy</th>
                </tr>
              </thead>
              <tbody>
                {data.images.map((image) => (
                  <tr key={image.workloadId}>
                    <td>{image.name}</td>
                    <td className="break-all">{image.reference}</td>
                    <td>
                      <span className="inline-flex items-center gap-2">
                        <Icon
                          icon={statusIcon({
                            Status: image.status,
                            Message: '',
                          })}
                        />
                        {statusLabel(image.status)}
                      </span>
                    </td>
                    <td>{image.policy}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <p>No running workloads were found for an image check.</p>
        )}
        {grant('stacks.images.update') &&
          !confirm &&
          !update.isSuccess &&
          !update.isError && (
            <Button
              data-cy="image-updates-redeploy"
              disabled={
                snapshot.isFetching ||
                update.isLoading ||
                data.status === StackStatus.Deploying ||
                !data.images.length ||
                data.images.some((image) => image.policy !== 'manual')
              }
              onClick={() => setConfirm(true)}
            >
              Repull and redeploy stack
            </Button>
          )}
        {confirm && (
          <div
            role="group"
            aria-label="Confirm stack redeployment"
            className="flex flex-wrap items-center gap-2"
          >
            <p>
              Pull the current image tags and redeploy this stack? Workloads may
              restart.
            </p>
            <Button
              data-cy="image-updates-confirm"
              disabled={snapshot.isFetching}
              onClick={() => {
                setConfirm(false);
                update.mutate(data.version);
              }}
            >
              Confirm redeployment
            </Button>
            <Button
              data-cy="image-updates-cancel"
              color="secondary"
              onClick={() => setConfirm(false)}
            >
              Cancel
            </Button>
          </div>
        )}
        {update.isSuccess && (
          <p role="status">
            {'outcome' in update.data
              ? 'No update is available for the services that are not pinned. Nothing was redeployed.'
              : 'Redeployment accepted. Reload indicators to check the result.'}
          </p>
        )}
        {update.isError && (
          <p role="alert">
            Redeployment was not confirmed. Reload indicators before retrying.
          </p>
        )}
      </section>
      {grant('stacks.images.configure') ? (
        <ScheduleForm
          key={data.automation?.version || 0}
          policy={data.automation}
          canSchedule={grant('stacks.images.auto-update')}
          canUpdate={grant('stacks.images.update')}
          onSave={async (automation) => {
            await invokeStackExtension(
              extension.id,
              'stacks.images.configure',
              { ...context, automation },
              binding
            );
            await snapshot.refetch();
          }}
        />
      ) : (
        <>
          {data.automation?.notifyNeedsConfiguration &&
            !data.automation.notifyConfigured && (
              <Alert color="warn" title="Alerts need configuration">
                This schedule sent webhook alerts, but its URL is not kept in
                backups. No alerts are sent until the webhook URL is entered
                again.
              </Alert>
            )}
          <p>
            This approval allows image checks. Editing schedules requires a
            schedule configuration grant.
          </p>
        </>
      )}
    </div>
  );
}

function statusLabel(status: string) {
  if (status === 'updated') return 'Up to date';
  if (status === 'outdated') return 'Update available';
  if (status === 'skipped') return 'Skipped by policy';
  if (status === 'error') return 'Check failed';
  return 'Unknown';
}

type Schedule = Pick<
  NonNullable<StackDeliverySnapshot['automation']>,
  'version' | 'enabled' | 'mode' | 'intervalMinutes'
> & { notifyWebhookUrl?: string };

/** The host answers 400 for a refused target; the error carries only the status. */
function rejectedWebhook(error: unknown, schedule?: Schedule) {
  return (
    !!schedule?.notifyWebhookUrl &&
    typeof error === 'object' &&
    error !== null &&
    'status' in error &&
    error.status === 400
  );
}

function ScheduleForm({
  policy,
  canSchedule,
  canUpdate,
  onSave,
}: {
  policy?: StackDeliverySnapshot['automation'];
  canSchedule: boolean;
  canUpdate: boolean;
  onSave(schedule: Schedule): Promise<void>;
}) {
  const [enabled, setEnabled] = useState(policy?.enabled ?? false);
  const [mode, setMode] = useState<Schedule['mode']>(
    policy?.mode ?? 'monitor-only'
  );
  const [interval, setInterval] = useState(
    policy?.intervalMinutes.toString() ?? '60'
  );
  // The webhook URL is write-only: the host only reports whether one is set.
  const [webhook, setWebhook] = useState('');
  const [removeWebhook, setRemoveWebhook] = useState(false);
  const save = useMutation(onSave);
  const modeId = useId();
  const intervalId = useId();
  const webhookId = useId();
  const scheduleAllowed = canSchedule && (mode !== 'automatic' || canUpdate);
  // Backups leave webhook URLs out: after a restore the target is entered again.
  const needsWebhook =
    !policy?.notifyConfigured && !!policy?.notifyNeedsConfiguration;
  const storedWebhook = !!policy?.notifyConfigured || needsWebhook;

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const intervalMinutes = Number(interval);
    if (
      (enabled && !scheduleAllowed) ||
      !Number.isInteger(intervalMinutes) ||
      intervalMinutes < 5 ||
      intervalMinutes > 1440
    )
      return;
    const target = webhook.trim();
    save.mutate({
      version: policy?.version || 0,
      enabled,
      mode,
      intervalMinutes,
      ...(removeWebhook
        ? { notifyWebhookUrl: '' }
        : target
          ? { notifyWebhookUrl: target }
          : {}),
    });
  }

  return (
    <form
      onSubmit={submit}
      className="space-y-3"
      aria-label="Image update schedule"
    >
      <h2 className="text-lg font-semibold">Image update schedule</h2>
      <label className="flex items-center gap-2">
        <input
          type="checkbox"
          checked={enabled}
          disabled={save.isLoading || (!canSchedule && !enabled)}
          onChange={(event) => setEnabled(event.target.checked)}
        />
        Enable scheduled checks
      </label>
      <div className="flex flex-wrap items-center gap-2">
        <label htmlFor={modeId}>Mode</label>
        <select
          id={modeId}
          value={mode}
          disabled={save.isLoading}
          onChange={(event) =>
            setMode(
              event.target.value === 'automatic' ? 'automatic' : 'monitor-only'
            )
          }
        >
          <option value="monitor-only">Monitor only</option>
          <option value="automatic" disabled={!canUpdate}>
            Automatically redeploy
          </option>
        </select>
        <label htmlFor={intervalId}>Interval (minutes)</label>
        <input
          id={intervalId}
          type="number"
          required
          min={5}
          max={1440}
          step={1}
          value={interval}
          disabled={save.isLoading}
          onChange={(event) => setInterval(event.target.value)}
        />
      </div>
      <div className="flex flex-col gap-2">
        {needsWebhook && (
          <Alert color="warn" title="Alerts need configuration">
            This schedule sent webhook alerts, but its URL is not kept in
            backups. Enter the webhook URL again, or remove the webhook to turn
            alerts off. No alerts are sent until then.
          </Alert>
        )}
        <label htmlFor={webhookId}>Notification webhook</label>
        <div className="flex flex-wrap items-center gap-2">
          <input
            id={webhookId}
            type="url"
            className="w-full max-w-xl"
            inputMode="url"
            autoComplete="off"
            spellCheck={false}
            placeholder={
              policy?.notifyConfigured
                ? 'Configured. Enter a new URL to replace it'
                : needsWebhook
                  ? 'Enter the webhook URL again'
                  : 'https://hooks.example.com/…'
            }
            value={webhook}
            disabled={save.isLoading || removeWebhook}
            onChange={(event) => setWebhook(event.target.value)}
          />
          {storedWebhook && (
            <label className="flex items-center gap-2">
              <input
                type="checkbox"
                checked={removeWebhook}
                disabled={save.isLoading}
                onChange={(event) => setRemoveWebhook(event.target.checked)}
              />
              Remove webhook
            </label>
          )}
        </div>
        <p>
          {policy?.notifyConfigured
            ? 'Scheduled checks send one webhook notification per new image digest. The stored URL is not shown.'
            : needsWebhook
              ? 'Scheduled checks send one notification per new image digest to a public http or https URL.'
              : 'Optional. Scheduled checks send one notification per new image digest to a public http or https URL.'}
        </p>
      </div>
      {enabled && mode === 'automatic' && (
        <p>Automatic redeployment can restart this stack’s workloads.</p>
      )}
      {(!canSchedule || (enabled && !scheduleAllowed)) && (
        <p>
          Enabling this schedule requires the corresponding extension grants.
        </p>
      )}
      {policy?.lastCheck ? (
        <p>
          Last checked {new Date(policy.lastCheck * 1000).toLocaleString()} ·{' '}
          {policy.lastOutcome.replaceAll('-', ' ')}
        </p>
      ) : null}
      <Button
        data-cy="image-updates-save-schedule"
        type="submit"
        disabled={save.isLoading || (enabled && !scheduleAllowed)}
      >
        Save schedule
      </Button>
      {save.isError && (
        <p role="alert">
          {rejectedWebhook(save.error, save.variables)
            ? 'The webhook URL was not accepted. Use an http or https URL with a public host; local, private and link-local addresses are refused.'
            : 'Schedule could not be saved. Reload image indicators and verify the current grants.'}
        </p>
      )}
    </form>
  );
}
