'use client';
import { useEffect, useId, useRef, useState } from 'react';

import type {
  NativeExtensionProps,
  StackDeliverySnapshot,
  StackNetworkOverview,
} from '@/core/native-extensions/sdk';

import styles from './index.module.css';

const readOperation = 'stacks.images.read';
const writeOperation = 'stacks.images.update';

// Local until vessel-ref includes the SDK's `pinned` policy and StackImageUpdateResult.
type ImageRow = Omit<StackDeliverySnapshot['images'][number], 'policy'> & {
  /** `pinned`: a stack-page rollback pinned the service to its previous digest. */
  policy: StackDeliverySnapshot['images'][number]['policy'] | 'pinned';
};
type ImageSnapshot = Omit<StackDeliverySnapshot, 'images'> & {
  images: ImageRow[];
};

const pinnedLabel = 'Pinned (rolled back) — unpin on the stack page';
const rejectedWebhookMessage =
  'The webhook URL was not accepted. Use an http or https URL with a public host; local, private and link-local addresses are refused. Enter a corrected URL.';
const policyConflictMessage =
  'The policy or the extension approval changed on the server; the current state was reloaded.';
const webhookNotSaved = ' The webhook URL was not saved; enter it again.';

// Go's strings.TrimSpace also strips U+0085, which String.prototype.trim keeps.
const surroundingSpace = /^[\s\u0085]+|[\s\u0085]+$/g;

/** The typed webhook target, or why it cannot be sent. Empty input sends nothing. */
function webhookTarget(input: string) {
  const value = input.replace(surroundingSpace, '');
  if (!input) return { value: '' };
  if (!value) return { invalid: true as const };
  try {
    const url = new URL(value);
    return (url.protocol === 'http:' || url.protocol === 'https:') &&
      url.hostname
      ? { value }
      : { invalid: true as const };
  } catch {
    return { invalid: true as const };
  }
}

function validInterval(minutes: number) {
  return Number.isInteger(minutes) && minutes >= 5 && minutes <= 1440;
}

/** Host operation errors carry only the HTTP status, never request or response data. */
function errorStatus(error: unknown) {
  return typeof error === 'object' &&
    error !== null &&
    'status' in error &&
    typeof error.status === 'number'
    ? error.status
    : undefined;
}

/** `stacks.images.update` answers this (200) when only pinned services have an update. */
function isNothingToUpdate(result: unknown) {
  return (
    typeof result === 'object' &&
    result !== null &&
    'outcome' in result &&
    result.outcome === 'nothing-to-update'
  );
}

/** A pin exists and no other service has a newer digest: a repull deploys nothing. */
function onlyPinnedUpdates(images: ImageRow[]) {
  return (
    images.some((image) => image.policy === 'pinned') &&
    images.every(
      (image) =>
        image.policy === 'pinned' ||
        (image.policy === 'manual' && image.status !== 'outdated')
    )
  );
}

const nothingToUpdateMessage =
  'No update available for the services that are not pinned. Nothing was deployed.';

export default function Extension({ context, invoke }: NativeExtensionProps) {
  const [snapshot, setSnapshot] = useState<ImageSnapshot>();
  const [, setNetwork] = useState<StackNetworkOverview>();
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState(false);
  const [confirm, setConfirm] = useState(false);
  const [attempt, setAttempt] = useState(0);
  const [blocked, setBlocked] = useState(false);
  const key = `${context.environmentId}:${context.stackId}`;
  const [loadedKey, setLoadedKey] = useState('');
  // Shown once the reload after a refused schedule save has succeeded.
  const noticeAfterReload = useRef('');
  // Async results apply only to the stack they were started for.
  const currentKey = useRef(key);
  useEffect(() => {
    currentKey.current = key;
  }, [key]);
  useEffect(() => {
    let disposed = false;
    setLoading(true);
    setError('');
    setSnapshot(undefined);
    setNetwork(undefined);
    setConfirm(false);
    void Promise.all([
      invoke<ImageSnapshot>(readOperation, context),
      invoke<StackNetworkOverview>('stacks.network.read', context),
    ])
      .then(([data, graph]) => {
        if (disposed) return null;
        if (
          data.environmentId !== context.environmentId ||
          data.stackId !== context.stackId ||
          graph.environmentId !== context.environmentId ||
          graph.stackId !== context.stackId
        )
          throw new Error('Scope mismatch');
        setSnapshot(data);
        setNetwork(graph);
        setLoadedKey(key);
        setBlocked(false);
        if (noticeAfterReload.current) setNotice(noticeAfterReload.current);
        noticeAfterReload.current = '';
        return null;
      })
      .catch(() => {
        if (disposed) return;
        noticeAfterReload.current = '';
        setError(
          'Unable to load this stack. Check its current extension grants and environment access.'
        );
      })
      .finally(() => {
        if (!disposed) setLoading(false);
      });
    return () => {
      disposed = true;
    };
  }, [invoke, context, key, attempt]);
  const data = loadedKey === key ? snapshot : undefined;
  async function deploy() {
    if (!data || busy || blocked) return;
    setBusy(true);
    setConfirm(false);
    setError('');
    setNotice('');
    const started = key;
    // Until refreshed, no second request: a refused or no-op repeat only adds
    // failed calls to the runtime safety budget.
    setBlocked(true);
    try {
      const result = await invoke(writeOperation, {
        ...context,
        version: data.version,
      });
      if (currentKey.current !== started) return;
      setNotice(
        isNothingToUpdate(result)
          ? nothingToUpdateMessage
          : 'Deployment accepted. Refresh status to follow the result.'
      );
    } catch (failure) {
      if (currentKey.current !== started) return;
      if (
        errorStatus(failure) === 409 &&
        (await oldHostNothingToUpdate(started))
      )
        setNotice(nothingToUpdateMessage);
      else if (currentKey.current === started)
        setError(
          'Deployment was not confirmed. Refresh status before retrying.'
        );
    } finally {
      setBusy(false);
    }
  }
  /**
   * Hosts before the `nothing-to-update` outcome answered a 409 instead. Only
   * then, re-read once and accept it if nothing but pinned services could change.
   */
  async function oldHostNothingToUpdate(started: string) {
    try {
      const fresh = await invoke<ImageSnapshot>(readOperation, context);
      if (
        currentKey.current !== started ||
        fresh.environmentId !== context.environmentId ||
        fresh.stackId !== context.stackId
      )
        return false;
      setSnapshot(fresh);
      return onlyPinnedUpdates(fresh.images);
    } catch {
      return false;
    }
  }
  const pinned = data?.images.some((image) => image.policy === 'pinned');
  const updatable = data?.images.filter((image) => image.policy !== 'pinned');
  const blockingPolicy = updatable?.some((image) => image.policy !== 'manual');
  const nothingButPins = !!data && onlyPinnedUpdates(data.images);
  return (
    <section className={styles.root} aria-label="Stack image updates">
      <header className={styles.header}>
        <div>
          <h3>Stack image updates</h3>
          <p>
            {context.stackName} · Environment {context.environmentId}
          </p>
        </div>
        <button
          type="button"
          className={styles.button}
          disabled={loading || busy}
          onClick={() => {
            setNotice('');
            setAttempt((value) => value + 1);
          }}
        >
          Refresh status
        </button>
      </header>
      {loading && <p role="status">Loading stack status…</p>}
      {error && <p role="alert">{error}</p>}
      {notice && <p role="status">{notice}</p>}
      {data && (
        <>
          <div className={styles.summary}>
            <span className={styles.badge}>Revision: {data.syncStatus}</span>
            <span className={styles.badge}>
              Deployment:{' '}
              {(
                {
                  1: 'Active',
                  2: 'Inactive',
                  3: 'Deploying',
                  4: 'Error',
                } as Record<number, string>
              )[data.status] || 'Unknown'}
            </span>
            <span>
              {data.updatedAt
                ? `Updated ${new Date(data.updatedAt * 1000).toLocaleString()}`
                : 'No deployment timestamp'}
            </span>
          </div>
          <div className={styles.table}>
            <table>
              <caption>Image update checks for {data.name}</caption>
              <thead>
                <tr>
                  <th>Workload</th>
                  <th>Image</th>
                  <th>Registry status</th>
                  <th>Policy</th>
                </tr>
              </thead>
              <tbody>
                {data.images.map((image) => (
                  <tr key={image.workloadId}>
                    <td>{image.name}</td>
                    <td>{image.reference}</td>
                    <td>{image.status}</td>
                    <td>
                      {image.policy === 'pinned' ? pinnedLabel : image.policy}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          {data.images.length === 0 && (
            <p>No workloads found for image checks.</p>
          )}
          <p>
            Registry digests are checked on request. Repull redeploys the entire
            stack using its current image references; it does not select newer
            version tags. Excluded and monitor-only labels block stack-wide
            updates. Background checks run only when explicitly enabled below.
          </p>
          {blockingPolicy && (
            <p role="status">
              This stack includes excluded or monitor-only workloads. Review
              their labels before a stack-wide image update.
            </p>
          )}
          {pinned && (
            <p role="status">
              Rolled-back services stay pinned to their previous digest and are
              skipped by repulls and background updates. Unpin them on the stack
              page to update them again.
              {nothingButPins &&
                ' No other service has an update, so there is nothing to repull.'}
            </p>
          )}
          <AutomationPolicy
            key={data.automation?.version || 0}
            data={data}
            context={context}
            invoke={invoke}
            onSaved={() => {
              noticeAfterReload.current = '';
              setNotice('');
              setAttempt((value) => value + 1);
            }}
            onConflict={(urlLost) => {
              noticeAfterReload.current =
                policyConflictMessage + (urlLost ? webhookNotSaved : '');
              setNotice('');
              setAttempt((value) => value + 1);
            }}
          />
          <div className={styles.actions}>
            <button
              type="button"
              className={styles.button}
              disabled={
                busy ||
                loading ||
                blocked ||
                data.status === 3 ||
                !updatable?.length ||
                blockingPolicy ||
                nothingButPins
              }
              onClick={() => setConfirm(true)}
            >
              Repull and redeploy stack
            </button>
          </div>
          {confirm && (
            <div
              className={styles.card}
              role="group"
              aria-label="Confirm deployment"
            >
              <p>
                Pull the current image references and recreate this stack?
                Running workloads may restart; persistent volumes remain
                governed by the existing deployment configuration.
                {pinned && ' Pinned services keep their rolled-back digest.'}
              </p>
              <div className={styles.actions}>
                <button
                  type="button"
                  className={styles.button}
                  disabled={busy}
                  onClick={() => void deploy()}
                >
                  Confirm deployment
                </button>
                <button
                  type="button"
                  className={styles.button}
                  onClick={() => setConfirm(false)}
                >
                  Cancel deployment
                </button>
              </div>
            </div>
          )}
        </>
      )}
    </section>
  );
}

function AutomationPolicy({
  data,
  context,
  invoke,
  onSaved,
  onConflict,
}: {
  data: ImageSnapshot;
  context: NativeExtensionProps['context'];
  invoke: NativeExtensionProps['invoke'];
  onSaved: () => void;
  /** The stored policy or approval changed; the caller reloads it. */
  onConflict: (urlLost: boolean) => void;
}) {
  const policy = data.automation;
  const [enabled, setEnabled] = useState(policy?.enabled || false);
  const [mode, setMode] = useState<'monitor-only' | 'automatic'>(
    policy?.mode || 'monitor-only'
  );
  const [interval, setInterval] = useState(policy?.intervalMinutes || 60);
  // Write-only: the host reports only whether a webhook is stored.
  const [webhook, setWebhook] = useState('');
  const [removeWebhook, setRemoveWebhook] = useState(false);
  const [confirm, setConfirm] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const webhookId = useId();
  // Backups leave webhook URLs out: after a restore the target is entered again.
  const needsWebhook =
    !policy?.notifyConfigured && !!policy?.notifyNeedsConfiguration;
  const storedWebhook = !!policy?.notifyConfigured || needsWebhook;
  const typed = webhookTarget(removeWebhook ? '' : webhook);
  const target = typed.value || '';
  const canSave = validInterval(interval) && !typed.invalid;
  async function save() {
    if (!canSave) return;
    setBusy(true);
    setError('');
    // Keep the URL only for this request; it is never shown again.
    setWebhook('');
    // "" removes the stored webhook, so it is sent only for "Remove webhook".
    const notify = removeWebhook
      ? { notifyWebhookUrl: '' }
      : target
        ? { notifyWebhookUrl: target }
        : {};
    try {
      await invoke('stacks.images.configure', {
        ...context,
        automation: {
          version: policy?.version || 0,
          enabled,
          mode,
          intervalMinutes: interval,
          ...notify,
        },
      });
      onSaved();
    } catch (failure) {
      const status = errorStatus(failure);
      if (status === 409) {
        onConflict(!!target);
      } else if (status === 400 && target) {
        setError(rejectedWebhookMessage);
      } else {
        setError(
          'Unable to save the background policy. Refresh status and check the explicit automation grant.' +
            (target ? webhookNotSaved : '')
        );
      }
    } finally {
      setBusy(false);
      setConfirm(false);
    }
  }
  return (
    <section className={styles.card} aria-label="Background image updates">
      <h4>Background image updates</h4>
      <p>
        Runs on the Vessel server while this page is closed. Each run rechecks
        the extension approval and the configuring administrator. Package
        updates and disable turn the job off.
      </p>
      <p>
        Last check:{' '}
        {policy?.lastCheck
          ? new Date(policy.lastCheck * 1000).toLocaleString()
          : 'Never'}{' '}
        · {policy?.lastOutcome || 'Not scheduled'}
      </p>
      <fieldset className={styles.policy} disabled={busy}>
        <legend>Update policy</legend>
        <div className={styles.row}>
          <label>
            <input
              type="checkbox"
              checked={enabled}
              onChange={(event) => setEnabled(event.target.checked)}
            />
            Enable background checks
          </label>
          <label>
            Mode{' '}
            <select
              value={mode}
              onChange={(event) =>
                setMode(event.target.value as 'monitor-only' | 'automatic')
              }
            >
              <option value="monitor-only">Monitor only</option>
              <option value="automatic">
                Automatically repull outdated stacks
              </option>
            </select>
          </label>
          <label>
            Interval in minutes{' '}
            <input
              type="number"
              min={5}
              max={1440}
              value={interval}
              onChange={(event) => setInterval(Number(event.target.value))}
            />
          </label>
        </div>
        <div className={styles.field}>
          {needsWebhook && (
            <p role="alert">
              Alerts need configuration. This schedule sent webhook alerts, but
              its URL is not kept in backups. Enter the webhook URL again, or
              remove the webhook to turn alerts off. No alerts are sent until
              then.
            </p>
          )}
          <label htmlFor={`${webhookId}-url`}>Notification webhook</label>
          <input
            id={`${webhookId}-url`}
            type="url"
            aria-describedby={
              typed.invalid
                ? `${webhookId}-error ${webhookId}-help`
                : `${webhookId}-help`
            }
            aria-invalid={typed.invalid || undefined}
            inputMode="url"
            autoComplete="off"
            spellCheck={false}
            placeholder={
              policy?.notifyConfigured
                ? 'Enter a new URL to replace the stored one'
                : needsWebhook
                  ? 'Enter the webhook URL again'
                  : 'https://hooks.example.com/…'
            }
            value={webhook}
            disabled={removeWebhook}
            onChange={(event) => setWebhook(event.target.value)}
          />
          {typed.invalid && (
            <p id={`${webhookId}-error`} role="alert">
              Enter an http or https URL, or clear the field.
            </p>
          )}
          <p id={`${webhookId}-help`} className={styles.help}>
            {policy?.notifyConfigured
              ? 'Webhook: configured. Scheduled checks send one notification per new image digest; the stored URL is not shown.'
              : needsWebhook
                ? 'Webhook: needs its URL again after a restore. Scheduled checks send one notification per new image digest to a public http or https URL.'
                : 'Webhook: not configured. Optional: scheduled checks send one notification per new image digest to a public http or https URL.'}
          </p>
        </div>
        {storedWebhook && (
          <label>
            <input
              type="checkbox"
              checked={removeWebhook}
              onChange={(event) => setRemoveWebhook(event.target.checked)}
            />
            Remove webhook
          </label>
        )}
        <div className={styles.actions}>
          <button
            type="button"
            className={styles.button}
            disabled={!canSave}
            onClick={() => setConfirm(true)}
          >
            Save background policy
          </button>
        </div>
        {confirm && (
          <div
            className={styles.confirm}
            role="group"
            aria-label="Confirm background policy"
          >
            <p>
              {enabled && mode === 'automatic'
                ? 'Allow Vessel to restart this entire stack automatically when a registry digest changes?'
                : 'Save this background image-check policy?'}
              {removeWebhook
                ? ' The stored webhook is removed.'
                : target
                  ? ' The new webhook URL replaces any stored one and is not shown again.'
                  : ''}
            </p>
            <button
              type="button"
              className={styles.button}
              disabled={!canSave}
              onClick={() => void save()}
            >
              Confirm policy
            </button>
            <button
              type="button"
              className={styles.button}
              onClick={() => setConfirm(false)}
            >
              Cancel policy
            </button>
          </div>
        )}
      </fieldset>
      {error && <p role="alert">{error}</p>}
    </section>
  );
}
