import { describe, expect, it } from 'vitest';

import {
  parseBuildTargets,
  parseConfigLabel,
  targetSource,
  validate,
  type StackConfig,
} from './compose';

// Labels shaped like the ones NexCore stacks carry (example values).
const masterLabel = JSON.stringify({
  role: 'master',
  channel: 'edge',
  buildTargets: [
    'owner/site@dev',
    'owner/docs@main',
    'owner/api@main#game-api',
  ],
  platforms: ['linux-x64'],
  port: 8080,
  builders: ['node', 'java'],
});

const replicaLabel = JSON.stringify({
  role: 'replica',
  channel: 'edge',
  masterUrl: 'http://master.example:8080',
  repository: 'owner/site',
  branch: 'dev',
  publicKey: 'MCowBQYDK2VwAyEAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=',
});

describe('NexCore stack settings', () => {
  it('reads a master that builds modules of one repository', () => {
    const config = parseConfigLabel(masterLabel);
    expect(config?.role).toBe('master');
  });

  it('reads a replica pinned to the key the master prints', () => {
    const config = parseConfigLabel(replicaLabel);
    expect(config?.role).toBe('replica');
  });

  it('rejects a raw 32-byte key, which NexCore cannot parse', () => {
    const config = JSON.parse(replicaLabel) as StackConfig;
    const raw = {
      ...config,
      publicKey: 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA',
    };
    expect(validate(raw as StackConfig)).toContain(
      'Release public key must be the RELEASE_PUBLIC_KEY value the master prints (base64, starts with MCow).'
    );
  });
});

describe('parseBuildTargets', () => {
  it('keeps the module and normalizes the repository', () => {
    expect(
      parseBuildTargets(
        'Owner/API@main#auth-api, https://github.com/owner/repo.git#services/my-api owner/site'
      )
    ).toEqual({
      targets: [
        'owner/api@main#auth-api',
        'owner/repo@main#services/my-api',
        'owner/site@main',
      ],
      invalid: [],
    });
  });

  it('rejects modules that could leave the repository or read as options', () => {
    const { targets, invalid } = parseBuildTargets(
      'owner/repo@main#../etc owner/repo@main#-x owner/repo@main# owner/repo@main#a/.b'
    );
    expect(targets).toEqual([]);
    expect(invalid).toHaveLength(4);
  });

  it('counts the same module once', () => {
    expect(
      parseBuildTargets('owner/repo#api owner/repo@main#api').targets
    ).toEqual(['owner/repo@main#api']);
  });
});

describe('targetSource', () => {
  it('drops the module', () => {
    expect(targetSource('owner/repo@main#api')).toBe('owner/repo@main');
    expect(targetSource('owner/repo@dev')).toBe('owner/repo@dev');
  });
});
