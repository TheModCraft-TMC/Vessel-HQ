import {
  buildStack,
  defaultConfig,
  normalizeRepository,
  parseBuildTargets,
  parseConfigLabel,
  validate,
  type StackConfig,
} from './compose';

const publicKey = 'MCowBQYDK2VwAyEAabcdefghijklmnopqrstuvwxyz0=';

const master: StackConfig = {
  role: 'master',
  channel: 'edge',
  buildTargets: ['owner/site@main'],
  platforms: ['linux-x64', 'linux-arm64'],
  port: 8080,
  builders: ['node', 'go'],
};

const replica: StackConfig = {
  role: 'replica',
  channel: 'edge',
  masterUrl: 'https://nexcore.example.com',
  repository: 'https://github.com/Owner/Site.git',
  branch: 'main',
  publicKey,
  port: 8081,
};

it('normalizes build targets like NexCore and reports the invalid ones', () => {
  expect(
    parseBuildTargets(
      'Owner/Site\nhttps://github.com/owner/api.git@release/v2, owner/site@main bad'
    )
  ).toEqual({
    targets: ['owner/site@main', 'owner/api@release/v2'],
    invalid: ['bad'],
  });
});

it('builds a master with local builders inside the extension Compose profile', () => {
  const { stackFileContent, env, publishesPorts } = buildStack(master);
  expect(publishesPorts).toBe(true);
  expect(stackFileContent).toContain(
    'image: "themodcrafttmc/nexcore:master-edge"'
  );
  expect(stackFileContent).toContain(
    'image: "themodcrafttmc/nexcore:builder-go-edge"'
  );
  expect(stackFileContent).toContain('- "8080:8080"');
  expect(stackFileContent).toContain('MASTER_URL: "http://master:8080"');
  // Profile rules: no bind mounts, socket, anchors, profiles or host settings.
  expect(stackFileContent).not.toMatch(
    /docker\.sock|profiles:|&|\*|privileged|network_mode/
  );
  // Variables appear only in environment values.
  for (const line of stackFileContent
    .split('\n')
    .filter((l) => l.includes('$')))
    expect(line).toMatch(/^ {6}[A-Z_]+: "\$\{[A-Z_]+:\?required\}"$/);
  expect(env.filter((e) => e.secret).map((e) => e.name)).toEqual([
    'MASTER_TOKEN',
    'BUILDER_TOKEN',
    'WEBHOOK_SECRET',
    'GITHUB_TOKEN',
    'RELEASE_SIGNING_KEY',
  ]);
  expect(env.filter((e) => e.secret).every((e) => e.value === undefined)).toBe(
    true
  );
  expect(env).toContainEqual({
    name: 'REPLICA_PLATFORMS',
    value: 'linux-x64,linux-arm64',
  });
});

it('keeps secrets the role does not need out of its stack', () => {
  const builders = buildStack({
    role: 'builders',
    channel: 'edge',
    masterUrl: 'https://nexcore.example.com',
    builders: ['node'],
    instances: 2,
  });
  expect(builders.publishesPorts).toBe(false);
  expect(builders.env.map((e) => e.name)).toEqual([
    'MASTER_URL',
    'BUILDER_TOKEN',
  ]);
  expect(builders.stackFileContent).toContain('builder-node-2:');
  expect(builders.stackFileContent).not.toContain('ports:');

  const site = buildStack(replica);
  expect(site.env.map((e) => e.name)).not.toContain('GITHUB_TOKEN');
  expect(site.env.map((e) => e.name)).not.toContain('RELEASE_SIGNING_KEY');
  expect(site.env).toContainEqual({
    name: 'GITHUB_REPOSITORY',
    value: 'owner/site',
  });
});

it('publishes no port when the field is empty', () => {
  expect(buildStack({ ...master, port: undefined }).publishesPorts).toBe(false);
  expect(
    buildStack({ ...master, port: undefined }).stackFileContent
  ).not.toContain('ports:');
});

it('round-trips the settings label so a stack can be edited later', () => {
  const { stackFileContent } = buildStack(replica);
  const line = stackFileContent
    .split('\n')
    .find((l) => l.includes('"nexcore.config"'));
  const value = JSON.parse(line!.split('": ')[1]) as string;
  expect(parseConfigLabel(value)).toEqual({
    ...replica,
    repository: 'owner/site',
  });
  expect(parseConfigLabel('{"role":"other"}')).toBeUndefined();
  expect(parseConfigLabel('not json')).toBeUndefined();
});

it('rejects values Vessel or NexCore would refuse', () => {
  expect(validate(master)).toEqual([]);
  expect(validate(replica)).toEqual([]);
  expect(validate({ ...master, channel: 'Edge$' })).toHaveLength(1);
  expect(validate({ ...master, buildTargets: [] })).toHaveLength(1);
  expect(validate({ ...master, port: 70000 })).toHaveLength(1);
  expect(
    validate({ ...replica, masterUrl: 'https://user:pass@host' })
  ).toHaveLength(1);
  expect(validate({ ...replica, publicKey: 'short' })).toHaveLength(1);
  expect(validate({ ...replica, branch: '../main' })).toHaveLength(1);
  expect(
    validate({
      ...master,
      buildTargets: Array.from(
        { length: 200 },
        (_, i) => `owner/site-${i}@main`
      ),
    })
  ).toContain(
    'These settings are too long to store on the stack. Use fewer build targets.'
  );
  // The defaults need input before they are valid, except the channel.
  expect(validate(defaultConfig('replica')).length).toBeGreaterThan(0);
});

describe('normalizeRepository', () => {
  it.each([
    ['https://github.com/Owner/Repo.git', 'owner/repo'],
    ['http://github.com/owner/repo/', 'owner/repo'],
    ['git@github.com:owner/repo.git', 'owner/repo'],
    ['ssh://git@github.com/owner/repo', 'owner/repo'],
    ['github.com/owner/repo', 'owner/repo'],
    ['  /owner/repo//  ', 'owner/repo'],
  ])('normalizes %s', (input, expected) => {
    expect(normalizeRepository(input)).toBe(expected);
  });

  it.each([
    'https://gitlab.com/owner/repo',
    'owner',
    'owner/../repo',
    '/'.repeat(5000) + 'x',
  ])('rejects %s', (input) => {
    expect(normalizeRepository(input)).toBe('');
  });
});
