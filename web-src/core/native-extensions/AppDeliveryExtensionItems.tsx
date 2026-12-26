'use client';

import { Puzzle } from 'lucide-react';

import { useNativeExtensions } from '@/domains/extensions';
import { SidebarItem } from '@/ui/layouts/navigation/SidebarItem';

import {
  appDeliveryPageSlot,
  findRegistration,
  isSlotBuilt,
} from './availability';

/**
 * Sidebar items for approved extension pages declared in the `app-delivery.page`
 * slot. Render it for administrators only: extension records are admin data, and
 * the page re-checks the approval before running any extension code.
 */
export function AppDeliveryExtensionItems() {
  const query = useNativeExtensions();
  const items = (query.isError ? [] : (query.data ?? [])).flatMap((record) => {
    const registration = findRegistration(record.manifest);
    if (
      record.status !== 'approved' ||
      !record.trustedNativeUI ||
      record.safetyReason ||
      !registration ||
      !record.grants.some((grant) => grant.capability === 'ui.native')
    )
      return [];
    return (record.manifest.ui?.slots ?? [])
      .filter(
        (slot) =>
          slot.slot === appDeliveryPageSlot && isSlotBuilt(registration, slot)
      )
      .map((slot) => ({ extensionId: record.manifest.id, slot }));
  });

  return (
    <>
      {items.map(({ extensionId, slot }) => (
        <SidebarItem
          key={`${extensionId}/${slot.id}`}
          label={slot.title}
          to={`/apps/${extensionId}/${slot.id}`}
          icon={Puzzle}
          data-cy={`portainerSidebar-extension-${extensionId}-${slot.id}`}
        />
      ))}
    </>
  );
}
