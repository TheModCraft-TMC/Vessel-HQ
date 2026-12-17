'use client';

import { useNativeExtensions } from '@/domains/extensions';
import { Alert } from '@/ui/components/feedback/Alert';

import { nativeUIAvailability, stackActionSlot } from './availability';

/** Shows whether this console runs the extension's UI and, if not, why. */
export function NativeUIStatus({ extensionId }: { extensionId: string }) {
  const query = useNativeExtensions();
  const record = query.data?.find((item) => item.manifest.id === extensionId);
  if (!record?.manifest.ui) return null;
  const { state, reasons, stackScopes, notes } = nativeUIAvailability(record);
  const stackCard = record.manifest.ui.slots.some(
    (slot) => slot.slot === stackActionSlot
  );
  const scopes =
    stackCard && stackScopes.length ? (
      <p>The stack card is limited to {stackScopes.join('; ')}.</p>
    ) : null;
  if (state === 'active')
    return (
      <Alert color="success" title="Console UI active">
        This console build contains the approved package.
        {scopes}
        {notes.map((note, index) => (
          <p key={index}>{note}</p>
        ))}
      </Alert>
    );
  return (
    <Alert color="warn" title="Console UI not active">
      <ul className="mb-0 [overflow-wrap:anywhere]">
        {reasons.map((reason, index) => (
          <li key={index}>{reason}</li>
        ))}
      </ul>
    </Alert>
  );
}
