import { StackImageSchedules } from '@/domains/extensions/views/ImageUpdatesView/ImageUpdatesView';
import { ImageUpdatesView } from '@/domains/images/views/ImageUpdatesView/ImageUpdatesView';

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
  const environmentId = Number(endpointId);
  const initialStackId = Number(stackId) || undefined;
  return (
    <ImageUpdatesView
      environmentId={environmentId}
      showSchedules={!!initialStackId}
    >
      <StackImageSchedules
        environmentId={environmentId}
        initialStackId={initialStackId}
      />
    </ImageUpdatesView>
  );
}
