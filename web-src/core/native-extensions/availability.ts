import type { ExtensionManifest, ExtensionRecord } from '@/domains/extensions';

import { nativeExtensionRegistrations } from './generated/registrations';
import type { NativeExtensionRegistration } from './types';

export const stackActionSlot = 'docker.stack.detail.action';
/** A page listed under App Delivery in the sidebar. */
export const appDeliveryPageSlot = 'app-delivery.page';
/** Slots that render the package's page component. */
export const pageSlots = ['extension.page', appDeliveryPageSlot];

/** The server lists stack cards only for stacks with this grant. */
const stackCardCapability = 'stacks.network.read';

type UISlot = { id: string; title: string; slot: string };

/** The compiled registration that may run this exact package, if any. */
export function findRegistration(
  manifest: Pick<ExtensionManifest, 'id' | 'packageDigest'> & {
    ui?: { entry: string };
  },
  registrations: NativeExtensionRegistration[] = nativeExtensionRegistrations
) {
  return registrations.find(
    (item) =>
      item.id === manifest.id &&
      item.packageDigest === manifest.packageDigest &&
      item.uiEntry === manifest.ui?.entry
  );
}

/** True when the compiled registration declares this exact slot. */
export function isSlotBuilt(
  registration: NativeExtensionRegistration | undefined,
  slot: UISlot
) {
  return !!registration?.slots?.some(
    (built) =>
      built.id === slot.id &&
      built.slot === slot.slot &&
      built.title === slot.title
  );
}

export interface NativeUIAvailability {
  /** `none` when the package declares no console UI. */
  state: 'active' | 'inactive' | 'none';
  /** Why the console UI does not run, in the order an administrator fixes them. */
  reasons: string[];
  /** Stacks the card is limited to, for example `stack 1 in environment 1`. */
  stackScopes: string[];
  /** Limits that do not stop the rest of the UI, such as a page without stack cards. */
  notes: string[];
}

/**
 * Explains whether this console runs the extension's UI. It mirrors the checks
 * of the server's slot list and the stack page so the settings can name the
 * exact blocker instead of hiding the card.
 */
export function nativeUIAvailability(
  record: Pick<
    ExtensionRecord,
    'manifest' | 'status' | 'grants' | 'trustedNativeUI' | 'safetyReason'
  >,
  registrations: NativeExtensionRegistration[] = nativeExtensionRegistrations
): NativeUIAvailability {
  const { manifest } = record;
  if (!manifest.ui)
    return { state: 'none', reasons: [], stackScopes: [], notes: [] };
  const reasons: string[] = [];
  const compiled = registrations.find((item) => item.id === manifest.id);
  if (!compiled) {
    reasons.push('This console build does not include this extension.');
  } else if (compiled.packageDigest !== manifest.packageDigest) {
    reasons.push(
      `Package digest mismatch: this console build contains ${compiled.packageDigest}, the uploaded package is ${manifest.packageDigest}.`
    );
  } else if (compiled.uiEntry !== manifest.ui.entry) {
    reasons.push(
      `UI entry mismatch: this console build loads ${compiled.uiEntry || 'no entry'}, the uploaded package declares ${manifest.ui.entry}.`
    );
  } else {
    manifest.ui.slots
      .filter((slot) => !isSlotBuilt(compiled, slot))
      .forEach((slot) =>
        reasons.push(`The “${slot.title}” slot is not built into this console.`)
      );
  }

  if (record.status === 'disabled') reasons.push('The extension is disabled.');
  else if (record.status !== 'approved')
    reasons.push('Permissions are not approved for this revision.');
  if (record.safetyReason)
    reasons.push(`Stopped by its safety guard (${record.safetyReason}).`);
  if (
    record.status === 'approved' &&
    !record.grants.some((grant) => grant.capability === 'ui.native')
  )
    reasons.push('Run native UI code is not approved.');
  if (record.status === 'approved' && !record.trustedNativeUI)
    reasons.push('Native UI trust is not granted.');

  // The server lists stack cards only for explicit stack grants; owned-stack
  // scopes do not apply to this capability.
  const stackScopes = record.grants
    .filter(
      (grant) =>
        grant.capability === stackCardCapability && grant.stackIds?.length
    )
    .map(
      (grant) =>
        `${grant.stackIds!.length === 1 ? 'stack' : 'stacks'} ${grant.stackIds!.join(', ')} in ${grant.environmentIds.length === 1 ? 'environment' : 'environments'} ${grant.environmentIds.join(', ')}`
    );
  const notes: string[] = [];
  if (
    record.status === 'approved' &&
    manifest.ui.slots.some((slot) => slot.slot === stackActionSlot) &&
    !stackScopes.length
  ) {
    const missing = `No stack has a ${stackCardCapability} grant, so the stack card shows on no stack.`;
    // A package with its own page still runs without a stack grant.
    if (manifest.ui.slots.every((slot) => slot.slot === stackActionSlot))
      reasons.push(missing);
    else notes.push(missing);
  }

  return {
    state: reasons.length ? 'inactive' : 'active',
    reasons,
    stackScopes,
    notes,
  };
}
