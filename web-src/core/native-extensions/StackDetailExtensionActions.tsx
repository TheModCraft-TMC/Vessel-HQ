'use client';

import {
  Component,
  Suspense,
  lazy,
  useCallback,
  useEffect,
  useId,
  useRef,
  useMemo,
  useState,
} from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { Blocks, ChevronDown, ChevronUp, RefreshCw, X } from 'lucide-react';

import {
  useExtensionSlots,
  invokeStackExtension,
  watchStackTraffic,
  type ExtensionSlotRegistration,
} from '@/domains/extensions';
import { ButtonWithRef } from '@/ui/components/buttons';
import { Widget, WidgetBody, WidgetTitle } from '@/ui/components/Widget';
import { Alert } from '@/ui/components/feedback/Alert';

import { findRegistration, isSlotBuilt, stackActionSlot } from './availability';
import { nativeExtensionRegistrations } from './generated/registrations';
import type { NativeExtensionRegistration } from './types';
import type {
  NativeExtensionProps,
  StackDetailContext,
  StackTrafficOverview,
} from './sdk';
import { useVerifiedExtensionData } from './useVerifiedExtensionData';
import { useRuntimeWatchdog } from './useRuntimeWatchdog';
import type { RuntimeWatchdog } from './runtime-watchdog';
import { createComposeHost } from './compose-host';

/** Slot metadata comes from the authenticated host, never the extension bundle. */
export function StackDetailExtensionActions({
  context,
}: {
  context: StackDetailContext;
}) {
  const query = useExtensionSlots(context.environmentId, context.stackId);
  const data = useVerifiedExtensionData(query);
  if (!data?.length) return null;
  const cards = data.flatMap((record) => {
    const registration = findRegistration(
      record.manifest,
      nativeExtensionRegistrations
    );
    return record.manifest.ui.slots
      .filter((slot) => slot.slot === stackActionSlot)
      .map((slot) => {
        const key = `${record.id}:${record.revision}:${slot.id}:${context.environmentId}:${context.stackId}`;
        // The server approved this card, but this console cannot run the
        // exact package. Say so instead of hiding the card.
        if (!registration || !isSlotBuilt(registration, slot))
          return (
            <Alert
              key={key}
              color="warn"
              title={`${slot.title} is not available`}
            >
              {record.manifest.name} is approved for this stack, but this
              console build does not include the approved package. An
              administrator can see the reason in Extensions →{' '}
              {record.manifest.name} → Settings.
            </Alert>
          );
        return (
          <ExtensionAction
            key={key}
            record={record}
            registration={registration}
            slotId={slot.id}
            title={slot.title}
            context={context}
          />
        );
      });
  });
  if (!cards.length) return null;
  return (
    <div className="row">
      <div className="col-sm-12 space-y-4">{cards}</div>
    </div>
  );
}

class ExtensionBoundary extends Component<
  NativeExtensionProps & {
    registration: NativeExtensionRegistration;
    watchdog?: RuntimeWatchdog;
  },
  { failed: boolean }
> {
  state = { failed: false };

  private View;

  constructor(
    props: NativeExtensionProps & { registration: NativeExtensionRegistration }
  ) {
    super(props);
    this.View = lazy(props.registration.load);
  }

  static getDerivedStateFromError() {
    return { failed: true };
  }

  componentDidCatch() {
    const { watchdog } = this.props;
    watchdog?.trip('render-error');
  }

  render() {
    const { View } = this;
    const { context, invoke, watchTraffic, compose } = this.props;
    const { failed } = this.state;
    if (failed)
      return (
        <p role="alert">
          The extension could not render. Close the drawer or refresh to try
          again.
        </p>
      );
    return (
      <Suspense fallback={<p role="status">Loading extension…</p>}>
        <View
          context={context}
          invoke={invoke}
          watchTraffic={watchTraffic}
          compose={compose}
        />
      </Suspense>
    );
  }
}

function ExtensionAction({
  record,
  registration,
  slotId,
  title,
  context,
}: {
  record: ExtensionSlotRegistration;
  registration: NativeExtensionRegistration;
  slotId: string;
  title: string;
  context: StackDetailContext;
}) {
  const { environmentId, stackId, stackName } = context;
  const scopedContext = useMemo(
    () => Object.freeze({ environmentId, stackId, stackName }),
    [environmentId, stackId, stackName]
  );
  const [open, setOpen] = useState(false);
  const binding = useMemo(
    () => ({
      id: record.id,
      revision: record.revision,
      packageDigest: record.manifest.packageDigest,
      updatedAt: record.updatedAt ?? 0,
    }),
    [
      record.id,
      record.revision,
      record.manifest.packageDigest,
      record.updatedAt,
    ]
  );
  const { guard, state: safety } = useRuntimeWatchdog(
    binding,
    `stack:${environmentId}:${stackId}:${slotId}`,
    open
  );
  const drawerId = useId();
  const trigger = useRef<HTMLButtonElement>(null);
  const drawer = useRef<HTMLElement>(null);
  const card = useRef<HTMLDivElement>(null);
  const close = useCallback(() => {
    setOpen(false);
    trigger.current?.focus();
  }, []);
  useEffect(() => {
    if (!open) return undefined;
    function escape(event: KeyboardEvent) {
      if (
        event.key === 'Escape' &&
        card.current?.contains(document.activeElement)
      )
        close();
    }
    document.addEventListener('keydown', escape);
    return () => document.removeEventListener('keydown', escape);
  }, [open, close]);
  const [generation, setGeneration] = useState(0);
  const client = useQueryClient();
  const invokeUnchecked = useCallback<NativeExtensionProps['invoke']>(
    <T,>(
      operation:
        | 'stacks.network.read'
        | 'stacks.traffic.read'
        | 'stacks.delivery.read'
        | 'stacks.gitops.sync'
        | 'stacks.images.read'
        | 'stacks.images.update'
        | 'stacks.images.configure'
        | 'stacks.labels.read',
      input: {
        environmentId: number;
        stackId: number;
        version?: string;
        automation?: {
          version: number;
          enabled: boolean;
          mode: 'monitor-only' | 'automatic';
          intervalMinutes: number;
          /** Write-only webhook target. Omit to keep the stored one, `''` removes it. */
          notifyWebhookUrl?: string;
        };
      }
    ) => {
      const scopedInput = {
        environmentId: input.environmentId,
        stackId: input.stackId,
        version: input.version,
        automation: input.automation,
      };
      if (
        ![
          'stacks.network.read',
          'stacks.traffic.read',
          'stacks.delivery.read',
          'stacks.gitops.sync',
          'stacks.images.read',
          'stacks.images.update',
          'stacks.images.configure',
          'stacks.labels.read',
        ].includes(operation) ||
        scopedInput.environmentId !== environmentId ||
        scopedInput.stackId !== stackId
      ) {
        return Promise.reject(
          new Error('Extension request is outside the current stack.')
        );
      }
      if (
        operation === 'stacks.gitops.sync' ||
        operation === 'stacks.images.update' ||
        operation === 'stacks.images.configure'
      ) {
        return invokeStackExtension<T>(record.id, operation, scopedInput, {
          revision: record.revision,
          packageDigest: record.manifest.packageDigest,
        }).then(async (result) => {
          await Promise.all([
            client.invalidateQueries(['stacks']),
            client.invalidateQueries(['docker', environmentId]),
          ]);
          return result;
        });
      }
      return client.fetchQuery<T>({
        queryKey: [
          'native-extensions',
          'invoke',
          record.id,
          record.revision,
          record.manifest.packageDigest,
          operation,
          scopedInput.environmentId,
          scopedInput.stackId,
        ],
        queryFn: () =>
          invokeStackExtension<T>(record.id, operation, scopedInput, {
            revision: record.revision,
            packageDigest: record.manifest.packageDigest,
          }),
        staleTime: 0,
        cacheTime: 0,
        retry: false,
      });
    },
    [client, record, environmentId, stackId]
  );
  const invoke = useCallback(
    <T,>(...args: Parameters<NativeExtensionProps['invoke']>) =>
      guard!.run(() => invokeUnchecked<T>(...args)),
    [guard, invokeUnchecked]
  );
  // The server refuses Compose operations the package was not granted.
  const compose = useMemo(
    () =>
      createComposeHost(
        {
          id: record.id,
          revision: record.revision,
          packageDigest: record.manifest.packageDigest,
          name: record.manifest.name,
        },
        guard,
        () =>
          Promise.all([
            client.invalidateQueries(['stacks']),
            client.invalidateQueries(['docker', environmentId]),
          ])
      ),
    [record, guard, client, environmentId]
  );

  const watchTraffic = useCallback<
    NonNullable<NativeExtensionProps['watchTraffic']>
  >(
    (onSnapshot, signal) =>
      guard!.run(async () => {
        const controller = new AbortController();
        function abort() {
          controller.abort();
        }
        signal.addEventListener('abort', abort, { once: true });
        guard!.signal.addEventListener('abort', abort, { once: true });
        if (signal.aborted || guard!.signal.aborted) controller.abort();
        try {
          await watchStackTraffic<StackTrafficOverview>(
            record.id,
            scopedContext,
            {
              revision: record.revision,
              packageDigest: record.manifest.packageDigest,
            },
            (snapshot) => {
              if (
                snapshot.environmentId !== environmentId ||
                snapshot.stackId !== stackId
              )
                throw new Error(
                  'Traffic response is outside the current stack.'
                );
              onSnapshot(snapshot);
            },
            controller.signal
          );
        } finally {
          signal.removeEventListener('abort', abort);
          guard!.signal.removeEventListener('abort', abort);
        }
      }),
    [record, scopedContext, environmentId, stackId, guard]
  );

  return (
    <Widget mRef={card} aria-label={`${title} extension`}>
      <WidgetTitle
        title={
          <ButtonWithRef
            ref={trigger}
            icon={open ? ChevronUp : ChevronDown}
            color="none"
            aria-expanded={open}
            aria-controls={drawerId}
            onClick={() => setOpen((value) => !value)}
            data-cy={`extension-action-${record.manifest.id}`}
          >
            {title}
          </ButtonWithRef>
        }
        icon={Blocks}
      >
        {open && (
          <div className="flex gap-2">
            <ButtonWithRef
              icon={RefreshCw}
              color="default"
              onClick={() => setGeneration((value) => value + 1)}
              aria-label="Refresh drawer content"
              data-cy="extension-drawer-refresh"
            />
            <ButtonWithRef
              icon={X}
              color="default"
              onClick={close}
              aria-label="Close"
              data-cy="extension-drawer-close"
            />
          </div>
        )}
      </WidgetTitle>
      {open && safety.reason && (
        <p role="alert">
          Extension stopped by its safety guard ({safety.reason}).{' '}
          {safety.reportFailed
            ? 'Server revocation failed; disable it in extension settings.'
            : 'Review settings before approving again.'}
        </p>
      )}
      {open && !safety.reason && (
        <WidgetBody>
          <section id={drawerId} ref={drawer} aria-label={`${title} drawer`}>
            <ExtensionBoundary
              key={generation}
              registration={registration}
              context={scopedContext}
              invoke={invoke}
              watchTraffic={watchTraffic}
              compose={compose}
              watchdog={guard}
            />
          </section>
        </WidgetBody>
      )}
    </Widget>
  );
}
