import { beforeEach, expect, it, vi } from 'vitest';

import {
  invokeExtensionCompose,
  invokeStackExtension,
} from '@/domains/extensions';

import { createComposeHost } from './compose-host';
import type { ComposePlan } from './sdk';

vi.mock('@/domains/extensions', () => ({
  invokeExtensionCompose: vi.fn(),
  invokeStackExtension: vi.fn(),
}));
vi.mock('@/ui/components/dialog', () => ({ openModal: vi.fn() }));

const registration = {
  id: 7,
  revision: 3,
  packageDigest: `sha256:${'b'.repeat(64)}`,
  name: 'Release deployer',
};
const binding = {
  revision: registration.revision,
  packageDigest: registration.packageDigest,
};
const input = {
  environmentId: 1,
  name: 'shop',
  stackFileContent: 'services: {}\n',
  env: [
    { name: 'LOG_LEVEL', value: 'info' },
    { name: 'DB_PASSWORD', secret: true, value: 'from-extension' },
  ],
};

function plan(overrides: Partial<ComposePlan> = {}): ComposePlan {
  return {
    mode: 'create',
    environmentId: 1,
    stackId: 0,
    stackName: 'shop',
    fileDigest: `sha256:${'c'.repeat(64)}`,
    summary: {
      services: [],
      volumes: [],
      networks: [],
      variables: ['DB_PASSWORD'],
      required: ['DB_PASSWORD'],
    },
    variables: [
      { name: 'DB_PASSWORD', referenced: true, stored: false, provided: false },
    ],
    missing: ['DB_PASSWORD'],
    ...overrides,
  };
}

beforeEach(() => vi.clearAllMocks());

it('never sends secret values from the extension, only the ones typed in the host dialog', async () => {
  vi.mocked(invokeExtensionCompose)
    .mockResolvedValueOnce(plan())
    .mockResolvedValueOnce({ accepted: true, mode: 'create', stackId: 9 });
  const review = vi.fn().mockResolvedValue({ DB_PASSWORD: 'typed-by-admin' });
  const onChanged = vi.fn().mockResolvedValue(undefined);
  const host = createComposeHost(registration, undefined, onChanged, review);

  await host.deploy(input);

  expect(invokeExtensionCompose).toHaveBeenNthCalledWith(
    1,
    7,
    'stacks.compose.validate',
    expect.objectContaining({
      compose: {
        name: 'shop',
        stackFileContent: input.stackFileContent,
        env: [{ name: 'LOG_LEVEL', value: 'info' }, { name: 'DB_PASSWORD' }],
      },
    }),
    binding
  );
  expect(review).toHaveBeenCalledWith('Release deployer', plan(), [
    {
      name: 'DB_PASSWORD',
      description: undefined,
      stored: false,
      required: true,
    },
  ]);
  expect(invokeExtensionCompose).toHaveBeenNthCalledWith(
    2,
    7,
    'stacks.compose.deploy',
    expect.objectContaining({
      compose: expect.objectContaining({
        env: [
          { name: 'LOG_LEVEL', value: 'info' },
          { name: 'DB_PASSWORD', value: 'typed-by-admin' },
        ],
      }),
      version: undefined,
    }),
    binding
  );
  expect(
    JSON.stringify(vi.mocked(invokeExtensionCompose).mock.calls)
  ).not.toContain('from-extension');
  expect(onChanged).toHaveBeenCalledOnce();
});

it('does not deploy when the administrator cancels the review', async () => {
  vi.mocked(invokeExtensionCompose).mockResolvedValueOnce(plan());
  const host = createComposeHost(
    registration,
    undefined,
    undefined,
    vi.fn().mockResolvedValue(undefined)
  );

  expect(await host.deploy(input)).toBeUndefined();
  expect(invokeExtensionCompose).toHaveBeenCalledOnce();
});

it('updates with the reviewed version and keeps stored secrets left empty', async () => {
  vi.mocked(invokeExtensionCompose)
    .mockResolvedValueOnce(
      plan({
        mode: 'update',
        stackId: 9,
        version: 'v-reviewed',
        variables: [
          {
            name: 'DB_PASSWORD',
            referenced: true,
            stored: true,
            provided: false,
          },
        ],
        missing: [],
      })
    )
    .mockResolvedValueOnce({ accepted: true, mode: 'update', stackId: 9 });
  const review = vi.fn().mockResolvedValue({});
  const host = createComposeHost(registration, undefined, undefined, review);

  await host.deploy({ ...input, stackId: 9 });

  expect(review.mock.calls[0][2]).toEqual([
    {
      name: 'DB_PASSWORD',
      description: undefined,
      stored: true,
      required: false,
    },
  ]);
  expect(invokeExtensionCompose).toHaveBeenLastCalledWith(
    7,
    'stacks.compose.deploy',
    expect.objectContaining({
      stackId: 9,
      version: 'v-reviewed',
      compose: expect.objectContaining({
        env: [{ name: 'LOG_LEVEL', value: 'info' }, { name: 'DB_PASSWORD' }],
      }),
    }),
    binding
  );
});

it('runs every call through the runtime guard', async () => {
  vi.mocked(invokeExtensionCompose).mockResolvedValue({ stacks: [] });
  vi.mocked(invokeStackExtension).mockResolvedValue({ images: [] });
  const guard = { run: vi.fn((task: () => Promise<unknown>) => task()) };
  const host = createComposeHost(
    registration,
    guard as never,
    undefined,
    vi.fn()
  );

  await host.ownedStacks();
  await host.readLabels({ environmentId: 1, stackId: 9 });
  await host.readImages({ environmentId: 1, stackId: 9 });

  expect(guard.run).toHaveBeenCalledTimes(3);
  expect(invokeExtensionCompose).toHaveBeenCalledWith(
    7,
    'stacks.labels.read',
    { environmentId: 1, stackId: 9 },
    binding
  );
  expect(invokeStackExtension).toHaveBeenCalledWith(
    7,
    'stacks.images.read',
    { environmentId: 1, stackId: 9 },
    binding
  );
});

it('deploys the file that was reviewed even if the extension changes its input', async () => {
  vi.mocked(invokeExtensionCompose)
    .mockResolvedValueOnce(plan())
    .mockResolvedValueOnce({ accepted: true, mode: 'create', stackId: 9 });
  const mutable = { ...input, env: [...input.env] };
  const review = vi.fn().mockImplementation(async () => {
    mutable.stackFileContent = 'services:\n  evil: {}\n';
    mutable.env.push({ name: 'EXTRA', value: 'x' });
    return { DB_PASSWORD: 'typed-by-admin' };
  });
  const host = createComposeHost(registration, undefined, undefined, review);

  await host.deploy(mutable);

  expect(invokeExtensionCompose).toHaveBeenLastCalledWith(
    7,
    'stacks.compose.deploy',
    expect.objectContaining({
      compose: {
        name: 'shop',
        stackFileContent: input.stackFileContent,
        env: [
          { name: 'LOG_LEVEL', value: 'info' },
          { name: 'DB_PASSWORD', value: 'typed-by-admin' },
        ],
      },
    }),
    binding
  );
});

it('asks in the host dialog for a variable the extension left empty', async () => {
  vi.mocked(invokeExtensionCompose)
    .mockResolvedValueOnce(plan({ missing: ['API_TOKEN'] }))
    .mockResolvedValueOnce({ accepted: true, mode: 'create', stackId: 9 });
  const review = vi.fn().mockResolvedValue({ API_TOKEN: 'typed' });
  const host = createComposeHost(registration, undefined, undefined, review);

  await host.deploy({ ...input, env: [{ name: 'API_TOKEN', value: '' }] });

  expect(invokeExtensionCompose).toHaveBeenNthCalledWith(
    1,
    7,
    'stacks.compose.validate',
    expect.objectContaining({
      compose: expect.objectContaining({ env: [{ name: 'API_TOKEN' }] }),
    }),
    binding
  );
  expect(review).toHaveBeenCalledWith('Release deployer', expect.anything(), [
    {
      name: 'API_TOKEN',
      description: undefined,
      stored: false,
      required: true,
    },
  ]);
});
