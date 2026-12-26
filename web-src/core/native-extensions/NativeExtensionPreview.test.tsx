import { act, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, beforeEach, vi } from 'vitest';

import { useIsPureAdmin } from '@/core/session/useUser';
import {
  useNativeExtensions,
  type ExtensionRecord,
} from '@/domains/extensions';
import { withTestQueryProvider } from '@/core/query/test-support/withTestQuery';

import { nativeExtensionRegistrations } from './generated/registrations';
import { NativeExtensionPreview as NativeExtensionPreviewComponent } from './NativeExtensionPreview';

let NativeExtensionPreview = withTestQueryProvider(
  NativeExtensionPreviewComponent
);

vi.mock('@/core/session/useUser', () => ({ useIsPureAdmin: vi.fn() }));
vi.mock('@/domains/extensions', () => ({
  useNativeExtensions: vi.fn(),
  extensionStorage: vi.fn(() => ({ read: vi.fn(), write: vi.fn() })),
  tripExtensionRuntime: vi.fn().mockResolvedValue(undefined),
}));
vi.mock('./generated/registrations', () => ({
  nativeExtensionRegistrations: [],
}));

const digest = `sha256:${'a'.repeat(64)}`;
const extensionId = 'org.example.inspector';
const load = vi.fn();

function record(overrides: Partial<ExtensionRecord> = {}): ExtensionRecord {
  return {
    id: 1,
    manifest: {
      id: extensionId,
      name: 'Inspector',
      version: '1.0.0',
      apiVersion: 'v1',
      packageDigest: digest,
      permissions: [{ capability: 'ui.native', environmentIds: [] }],
      ui: {
        entry: 'ui/index.tsx',
        slots: [{ id: 'overview', title: 'Inspector', slot: 'extension.page' }],
      },
    },
    revision: 1,
    status: 'approved',
    grants: [{ capability: 'ui.native', environmentIds: [] }],
    trustedNativeUI: true,
    updatedAt: 1,
    ...overrides,
  };
}

function setQuery(records: ExtensionRecord[], extra: object = {}) {
  vi.mocked(useNativeExtensions).mockReturnValue({
    data: records,
    isLoading: false,
    isFetching: false,
    isError: false,
    ...extra,
  } as ReturnType<typeof useNativeExtensions>);
}

beforeEach(() => {
  sessionStorage.clear();
  NativeExtensionPreview = withTestQueryProvider(
    NativeExtensionPreviewComponent
  );
  vi.clearAllMocks();
  vi.mocked(useIsPureAdmin).mockReturnValue(true);
  load.mockResolvedValue({
    default: () => <div>Inspector native content</div>,
  });
  nativeExtensionRegistrations.splice(0, nativeExtensionRegistrations.length, {
    id: extensionId,
    packageDigest: digest,
    uiEntry: 'ui/index.tsx',
    load,
  });
  setQuery([record()]);
});

afterEach(() => vi.restoreAllMocks());

it('does not fetch approvals or load extension code for non-administrators', () => {
  vi.mocked(useIsPureAdmin).mockReturnValue(false);
  render(<NativeExtensionPreview extensionId={extensionId} />);
  expect(screen.getByRole('alert')).toHaveTextContent('Only administrators');
  expect(useNativeExtensions).not.toHaveBeenCalled();
  expect(load).not.toHaveBeenCalled();
});

it.each([
  ['pending approval', { status: 'pending_approval' }],
  ['disabled', { status: 'disabled' }],
  ['missing native grant', { grants: [] }],
  ['missing native trust', { trustedNativeUI: false }],
] as const)('never loads code when %s', (_reason, overrides) => {
  setQuery([record(overrides as Partial<ExtensionRecord>)]);
  render(<NativeExtensionPreview extensionId={extensionId} />);
  expect(screen.getByRole('alert')).toHaveTextContent(
    'Preview requires administrator approval'
  );
  expect(load).not.toHaveBeenCalled();
});

it('never loads a compiled package whose digest differs from the approval', () => {
  nativeExtensionRegistrations[0].packageDigest = `sha256:${'b'.repeat(64)}`;
  render(<NativeExtensionPreview extensionId={extensionId} />);
  expect(screen.getByRole('alert')).toHaveTextContent(
    'Preview requires administrator approval'
  );
  expect(load).not.toHaveBeenCalled();
});

it('loads matching code only after native UI approval and trust', async () => {
  render(<NativeExtensionPreview extensionId={extensionId} />);
  expect(await screen.findByText('Inspector native content')).toBeVisible();
  expect(load).toHaveBeenCalledOnce();
  expect(screen.getByRole('status')).toHaveTextContent(
    'Infrastructure runtime access is unavailable'
  );
});

it('blocks cached approval if verification refetch fails', () => {
  setQuery([record()], { isError: true });
  render(<NativeExtensionPreview extensionId={extensionId} />);
  expect(screen.getByRole('alert')).toHaveTextContent(
    'Unable to verify extension approval'
  );
  expect(load).not.toHaveBeenCalled();
});

it('blocks cached approval while verification is in flight', () => {
  setQuery([record()], { isFetching: true });
  render(<NativeExtensionPreview extensionId={extensionId} />);
  expect(screen.getByText('Checking current approval…')).toBeVisible();
  expect(load).not.toHaveBeenCalled();
});

it('retains an already verified editor during background approval refresh and stops on revocation', async () => {
  const data = [record()];
  setQuery(data);
  load.mockResolvedValue({
    default: () => <input aria-label="Draft" defaultValue="" />,
  });
  const view = render(<NativeExtensionPreview extensionId={extensionId} />);
  const editor = await screen.findByRole('textbox', { name: 'Draft' });
  fireEvent.change(editor, { target: { value: 'unsaved text' } });
  setQuery(data, { isFetching: true });
  view.rerender(<NativeExtensionPreview extensionId={extensionId} />);
  expect(screen.getByRole('textbox', { name: 'Draft' })).toBe(editor);
  expect(editor).toHaveValue('unsaved text');
  expect(load).toHaveBeenCalledOnce();
  setQuery([record({ status: 'disabled' })]);
  view.rerender(<NativeExtensionPreview extensionId={extensionId} />);
  expect(screen.queryByRole('textbox')).not.toBeInTheDocument();
});

it('stops and revokes an extension when loading the bundle fails', async () => {
  vi.spyOn(console, 'error').mockImplementation(() => undefined);
  load.mockRejectedValue(new Error('Candidate bundle unavailable'));
  await act(async () => {
    render(<NativeExtensionPreview extensionId={extensionId} />);
  });
  expect(await screen.findByRole('alert')).toHaveTextContent(
    'Extension stopped by its safety guard'
  );
});

it('shows a recovery message when extension rendering fails', async () => {
  vi.spyOn(console, 'error').mockImplementation(() => undefined);
  load.mockResolvedValue({
    default: () => {
      throw new Error('Extension render failed');
    },
  });
  render(<NativeExtensionPreview extensionId={extensionId} />);
  expect(await screen.findByRole('alert')).toHaveTextContent(
    'Extension stopped by its safety guard'
  );
});

it('never loads a component compiled from a different entry with the same source digest', () => {
  nativeExtensionRegistrations[0].uiEntry = 'ui/other.tsx';
  render(<NativeExtensionPreview extensionId={extensionId} />);
  expect(screen.getByRole('alert')).toHaveTextContent(
    'Preview requires administrator approval'
  );
  expect(load).not.toHaveBeenCalled();
});

it('keeps stack-only packages off the page but renders packages that also have a page slot', async () => {
  nativeExtensionRegistrations[0].slots = [
    { id: 'drawer', title: 'Drawer', slot: 'docker.stack.detail.action' },
  ];
  const { unmount } = render(
    <NativeExtensionPreview extensionId={extensionId} />
  );
  expect(
    screen.getByText(
      'This extension opens from the details of an approved Docker stack.'
    )
  ).toBeVisible();
  unmount();
  expect(load).not.toHaveBeenCalled();

  nativeExtensionRegistrations[0].slots.push({
    id: 'overview',
    title: 'Inspector',
    slot: 'extension.page',
  });
  const props = vi.fn();
  load.mockResolvedValue({
    default: (value: object) => {
      props(value);
      return <div>Inspector native content</div>;
    },
  });
  setQuery([
    record({
      grants: [
        { capability: 'ui.native', environmentIds: [] },
        { capability: 'stacks.compose.deploy', environmentIds: [1] },
      ],
    }),
  ]);
  render(<NativeExtensionPreview extensionId={extensionId} />);
  expect(await screen.findByText('Inspector native content')).toBeVisible();
  expect(screen.getByRole('status')).toHaveTextContent(
    'approved Compose deployment'
  );
  expect(props).toHaveBeenCalledWith(
    expect.objectContaining({
      compose: expect.objectContaining({ deploy: expect.any(Function) }),
    })
  );
});

it('does not claim Compose deployment for a page that only reads labels', async () => {
  setQuery([
    record({
      grants: [
        { capability: 'ui.native', environmentIds: [] },
        {
          capability: 'stacks.labels.read',
          environmentIds: [1],
          ownedStacks: true,
          labelPrefixes: ['example.'],
        },
      ],
    }),
  ]);
  render(<NativeExtensionPreview extensionId={extensionId} />);
  expect(await screen.findByText('Inspector native content')).toBeVisible();
  expect(screen.getByRole('status')).not.toHaveTextContent('Compose');
});

describe('app-delivery pages', () => {
  const repos = {
    id: 'repos',
    title: 'Repositories',
    slot: 'app-delivery.page' as const,
  };

  it('renders the requested slot and tells the page which one it is', async () => {
    load.mockResolvedValue({
      default: ({ slot }: { slot: string }) => <div>slot {slot}</div>,
    });
    nativeExtensionRegistrations[0].slots = [repos];
    setQuery([
      record({
        manifest: {
          ...record().manifest,
          ui: { entry: 'ui/index.tsx', slots: [repos] },
        },
      }),
    ]);
    render(<NativeExtensionPreview extensionId={extensionId} slotId="repos" />);
    expect(await screen.findByText('slot repos')).toBeVisible();
  });

  it('does not load code for a slot the console did not build', () => {
    setQuery([
      record({
        manifest: {
          ...record().manifest,
          ui: { entry: 'ui/index.tsx', slots: [repos] },
        },
      }),
    ]);
    render(<NativeExtensionPreview extensionId={extensionId} slotId="repos" />);
    expect(
      screen.getByText(
        'This extension page is not available in this console build.'
      )
    ).toBeVisible();
    expect(load).not.toHaveBeenCalled();
  });

  it('refuses an extension.page slot as an app-delivery page', () => {
    render(
      <NativeExtensionPreview extensionId={extensionId} slotId="overview" />
    );
    expect(
      screen.getByText(
        'This extension page is not available in this console build.'
      )
    ).toBeVisible();
    expect(load).not.toHaveBeenCalled();
  });
});
