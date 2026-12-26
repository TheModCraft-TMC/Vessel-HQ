'use client';

import { PageHeader } from '@/ui/layouts/view-layout';

import { nativeExtensionRegistrations } from './generated/registrations';
import { NativeExtensionPreview } from './NativeExtensionPreview';
import { appDeliveryPageSlot } from './availability';

/** An `app-delivery.page` slot with its title from the compiled registration. */
export function AppDeliveryExtensionPage({
  extensionId,
  slotId,
}: {
  extensionId: string;
  slotId: string;
}) {
  const title =
    nativeExtensionRegistrations
      .find((registration) => registration.id === extensionId)
      ?.slots?.find(
        (slot) => slot.id === slotId && slot.slot === appDeliveryPageSlot
      )?.title ?? 'Extension';
  return (
    <>
      <PageHeader title={title} breadcrumbs={title} />
      <NativeExtensionPreview extensionId={extensionId} slotId={slotId} />
    </>
  );
}
