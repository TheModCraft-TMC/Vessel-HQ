import { notFound } from 'next/navigation';

import { AppDeliveryExtensionPage as ExtensionPage } from '@/core/native-extensions';

const idPattern = /^[a-z0-9][a-z0-9.-]{1,126}[a-z0-9]$/;

/** An extension page declared in the `app-delivery.page` slot. */
export default async function AppDeliveryExtensionPage({
  params,
}: {
  params: Promise<{ extensionId: string; slotId: string }>;
}) {
  const { extensionId, slotId } = await params;
  if (
    !idPattern.test(extensionId) ||
    !idPattern.test(slotId) ||
    extensionId.includes('..') ||
    slotId.includes('..')
  ) {
    notFound();
  }
  return <ExtensionPage extensionId={extensionId} slotId={slotId} />;
}
