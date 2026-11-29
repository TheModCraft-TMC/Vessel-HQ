import { ImageUpdatesView } from '@/domains/extensions/views/ImageUpdatesView/ImageUpdatesView';

export default async function Page({
  params,
  searchParams,
}: {
  params: Promise<{ endpointId: string }>;
  searchParams: Promise<{ stackId?: string }>;
}) {
  const [{ endpointId }, { stackId }] = await Promise.all([
    params,
    searchParams,
  ]);
  return (
    <ImageUpdatesView
      environmentId={Number(endpointId)}
      initialStackId={Number(stackId) || undefined}
    />
  );
}
