'use client';

import {
  Component,
  lazy,
  Suspense,
  useSyncExternalStore,
  useMemo,
  type ComponentType,
} from 'react';

import { useIsPureAdmin } from '@/core/session/useUser';
import { extensionStorage, useNativeExtensions } from '@/domains/extensions';

import { nativeExtensionRegistrations } from './generated/registrations';
import type { NativeExtensionRegistration } from './types';
import type {
  NativeExtensionCompose,
  NativeExtensionPageProps,
  NativeExtensionStorage,
} from './sdk';
import { useVerifiedExtensionData } from './useVerifiedExtensionData';
import { useRuntimeWatchdog } from './useRuntimeWatchdog';
import type { RuntimeWatchdog } from './runtime-watchdog';
import { createComposeHost } from './compose-host';
import { appDeliveryPageSlot, isSlotBuilt, pageSlots } from './availability';
import styles from './ExtensionSurface.module.css';

/** Grants that make the host Compose object available to a page. */
const composeCapabilities = new Set([
  'stacks.compose.deploy',
  'stacks.labels.read',
]);

/** True when the package only renders inside Docker stack details. */
function isStackOnly(registration?: NativeExtensionRegistration) {
  const slots = registration?.slots ?? [];
  return (
    slots.some((slot) => slot.slot === 'docker.stack.detail.action') &&
    !slots.some((slot) => pageSlots.includes(slot.slot))
  );
}

function subscribeToBrowser() {
  return () => undefined;
}
function browserSnapshot() {
  return true;
}
function serverSnapshot() {
  return false;
}

interface PreviewBoundaryProps {
  registration: NativeExtensionRegistration;
  storage: NativeExtensionStorage;
  compose?: NativeExtensionCompose;
  watchdog?: RuntimeWatchdog;
  slot: string;
}

class PreviewBoundary extends Component<
  PreviewBoundaryProps,
  { failed: boolean }
> {
  state = { failed: false };

  private Preview;

  constructor(props: PreviewBoundaryProps) {
    super(props);
    this.Preview = lazy(async () => {
      const module = await props.registration.load();
      return {
        default: module.default as unknown as ComponentType<
          NativeExtensionPageProps & { slot: string }
        >,
      };
    });
  }

  static getDerivedStateFromError() {
    return { failed: true };
  }

  componentDidCatch() {
    const { watchdog } = this.props;
    watchdog?.trip('render-error');
  }

  render() {
    const { failed } = this.state;
    const { Preview } = this;
    const { storage, compose, slot } = this.props;
    if (failed) {
      return (
        <p role="alert">
          Extension preview failed. Return to Extensions to disable it.
        </p>
      );
    }
    return (
      <Suspense fallback={<p>Loading extension…</p>}>
        <Preview storage={storage} compose={compose} slot={slot} />
      </Suspense>
    );
  }
}

/**
 * Runs an approved extension page. Without `slotId` it is the administrator
 * preview under Extensions; with one it renders that `app-delivery.page` slot.
 */
export function NativeExtensionPreview({
  extensionId,
  slotId,
}: {
  extensionId: string;
  slotId?: string;
}) {
  const isAdmin = useIsPureAdmin();
  const isBrowser = useSyncExternalStore(
    subscribeToBrowser,
    browserSnapshot,
    serverSnapshot
  );
  if (!isAdmin) {
    return (
      <p role="alert">Only administrators can preview native extensions.</p>
    );
  }
  if (!isBrowser) return <p>Preparing extension preview…</p>;
  return (
    <ApprovedPreview
      key={`${extensionId}/${slotId ?? ''}`}
      extensionId={extensionId}
      slotId={slotId}
    />
  );
}

function ApprovedPreview({
  extensionId,
  slotId,
}: {
  extensionId: string;
  slotId?: string;
}) {
  const query = useNativeExtensions();
  const verifiedData = useVerifiedExtensionData(query);
  const record = verifiedData?.find((item) => item.manifest.id === extensionId);
  const registration = nativeExtensionRegistrations.find(
    (item) => item.id === extensionId
  );
  const id = record?.id ?? 0;
  const revision = record?.revision ?? 0;
  const packageDigest = record?.manifest.packageDigest ?? '';
  const updatedAt = record?.updatedAt ?? 0;
  const binding = useMemo(
    () => (id ? { id, revision, packageDigest, updatedAt } : undefined),
    [id, revision, packageDigest, updatedAt]
  );
  const { guard, state: safety } = useRuntimeWatchdog(
    binding,
    'preview',
    !!record &&
      record.status === 'approved' &&
      record.trustedNativeUI &&
      registration?.packageDigest === record.manifest.packageDigest &&
      !isStackOnly(registration)
  );
  const storage = useMemo(
    () => guardStorage(extensionStorage(id, revision, packageDigest), guard),
    [id, revision, packageDigest, guard]
  );
  const name = record?.manifest.name ?? extensionId;
  const hasCompose = !!record?.grants.some((p) =>
    composeCapabilities.has(p.capability)
  );
  const canDeploy = !!record?.grants.some(
    (p) => p.capability === 'stacks.compose.deploy'
  );
  const compose = useMemo(
    () =>
      hasCompose
        ? createComposeHost({ id, revision, packageDigest, name }, guard)
        : undefined,
    [hasCompose, id, revision, packageDigest, name, guard]
  );
  const allowed =
    !query.isError &&
    record?.status === 'approved' &&
    record.trustedNativeUI &&
    record.manifest.permissions.some((p) => p.capability === 'ui.native') &&
    record.grants.some((p) => p.capability === 'ui.native') &&
    registration?.packageDigest === record.manifest.packageDigest &&
    registration?.uiEntry === record.manifest.ui?.entry;

  if (query.isLoading || (query.isFetching && !verifiedData))
    return <p>Checking current approval…</p>;
  if (query.isError) {
    return (
      <p role="alert">Unable to verify extension approval. Preview blocked.</p>
    );
  }
  if (!registration) {
    return <p>This extension is not included in this console build.</p>;
  }
  const pageSlot = slotId
    ? record?.manifest.ui?.slots.find(
        (slot) => slot.id === slotId && slot.slot === appDeliveryPageSlot
      )
    : record?.manifest.ui?.slots.find((slot) => pageSlots.includes(slot.slot));
  if (slotId && (!pageSlot || !isSlotBuilt(registration, pageSlot))) {
    return <p>This extension page is not available in this console build.</p>;
  }
  if (isStackOnly(registration)) {
    return (
      <p>This extension opens from the details of an approved Docker stack.</p>
    );
  }
  if (!allowed) {
    return (
      <p role="alert">
        Preview requires administrator approval for this exact package and its
        native UI permission.
      </p>
    );
  }
  if (safety.reason)
    return (
      <p role="alert">
        Extension stopped by its safety guard ({safety.reason}).{' '}
        {safety.reportFailed
          ? 'Server revocation failed; disable it in extension settings.'
          : safety.disabled
            ? 'Permissions revoked. Review settings before approving again.'
            : 'Revoking extension permissions…'}
      </p>
    );
  return (
    <>
      <p role="status" className={slotId ? 'sr-only' : undefined}>
        {canDeploy
          ? 'Native extension page with approved Compose deployment. Every deployment opens a Vessel review first.'
          : 'Native extension preview. Infrastructure runtime access is unavailable.'}{' '}
        This code is trusted to run in your console browser context.
      </p>
      <div className={styles.surface}>
        <PreviewBoundary
          key={`${extensionId}:${record?.revision}`}
          registration={registration}
          storage={storage}
          compose={compose}
          watchdog={guard}
          slot={pageSlot?.id ?? ''}
        />
      </div>
    </>
  );
}

function guardStorage(
  storage: NativeExtensionStorage,
  guard?: RuntimeWatchdog
): NativeExtensionStorage {
  return {
    read: () => (guard ? guard.run(() => storage.read()) : storage.read()),
    write: (note) =>
      guard ? guard.run(() => storage.write(note)) : storage.write(note),
  };
}
