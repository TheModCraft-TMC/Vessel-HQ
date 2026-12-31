'use client';
import type { ComposeEnvEntry } from '@/core/native-extensions/sdk';

/**
 * Builds NexCore stacks inside Vessel's extension Compose profile: one YAML
 * document, literal images, declared named volumes and networks, variables
 * only in `environment` values, and labels only under `nexcore.`.
 *
 * NexCore's scaler needs the Docker socket, which the profile refuses (a bind
 * mount), so builders run as always-on containers here instead.
 */

export const IMAGE_REPOSITORY = 'themodcrafttmc/nexcore';
export const DEFAULT_CHANNEL = 'edge';
export const LABEL_PREFIX = 'nexcore.';
const MASTER_PORT = 8080;
const REPLICA_PORT = 80;

export const BUILDER_KINDS = ['node', 'java', 'go', 'rust'] as const;
export type BuilderKind = (typeof BUILDER_KINDS)[number];

export const PLATFORMS = ['linux-x64', 'linux-arm64'] as const;
export type Platform = (typeof PLATFORMS)[number];

export const ROLES = ['master', 'builders', 'replica'] as const;
export type Role = (typeof ROLES)[number];

interface CommonConfig {
  /** Image tag suffix: `master-<channel>`, `builder-node-<channel>`, … */
  channel: string;
}

export interface MasterConfig extends CommonConfig {
  role: 'master';
  /** `owner/repo[@branch]` entries. */
  buildTargets: string[];
  platforms: Platform[];
  /** Host port for webhooks, builders and replicas; `undefined` publishes nothing. */
  port?: number;
  /** Builders started next to the master, one container per kind. */
  builders: BuilderKind[];
}

export interface BuildersConfig extends CommonConfig {
  role: 'builders';
  masterUrl: string;
  builders: BuilderKind[];
  /** Containers per kind, 1–4. */
  instances: number;
}

export interface ReplicaConfig extends CommonConfig {
  role: 'replica';
  masterUrl: string;
  repository: string;
  branch: string;
  publicKey: string;
  /** Host port for the site; `undefined` publishes nothing. */
  port?: number;
}

export type StackConfig = MasterConfig | BuildersConfig | ReplicaConfig;

export interface StackFile {
  stackFileContent: string;
  env: ComposeEnvEntry[];
  publishesPorts: boolean;
}

const channelPattern = /^[a-z0-9][a-z0-9._-]{0,63}$/;
// Same rules as NexCore's NormalizeRepository / ValidBranch.
const repositoryPattern = /^[a-z0-9._-]+\/[a-z0-9._-]+$/;
const branchPattern = /^[A-Za-z0-9._/-]{1,200}$/;
// A module directory of a multi-module repository (NexCore's ValidModule): no
// part starts with a dot or a dash.
const modulePattern =
  /^[A-Za-z0-9_][A-Za-z0-9._-]*(\/[A-Za-z0-9_][A-Za-z0-9._-]*)*$/;
// The Ed25519 public key as NexCore prints it: base64 of its PKIX (DER) form.
const publicKeyPattern = /^MCowBQYDK2VwAyEA[A-Za-z0-9+/]{43}=$/;
// No credentials, query or fragment: the URL is stored as a plain variable.
const masterUrlPattern =
  /^https?:\/\/[A-Za-z0-9.-]+(:[0-9]{1,5})?(\/[A-Za-z0-9._~/-]*)?$/;

const SECRET_DESCRIPTIONS = {
  MASTER_TOKEN:
    'Shared by the master and its replicas. Must differ from every other secret.',
  BUILDER_TOKEN:
    'Shared by the master and its builders. Must differ from every other secret.',
  WEBHOOK_SECRET: 'The secret of the GitHub webhook that points at the master.',
  GITHUB_TOKEN:
    'Read access to the contents of every build target and its submodules.',
  RELEASE_SIGNING_KEY:
    'Private key from `nexcore keygen`. Stays on the master only.',
} as const;
type SecretName = keyof typeof SECRET_DESCRIPTIONS;

const githubPrefix =
  /^(?:git@github\.com:|ssh:\/\/git@github\.com\/|https?:\/\/github\.com\/|github\.com\/)/i;

function trimSlashes(value: string) {
  let start = 0;
  let end = value.length;
  while (start < end && value[start] === '/') start += 1;
  while (end > start && value[end - 1] === '/') end -= 1;
  return value.slice(start, end);
}

export function normalizeRepository(value: string) {
  const repository = trimSlashes(
    value
      .trim()
      .replace(githubPrefix, '')
      .replace(/\.git$/i, '')
  ).toLowerCase();
  return repositoryPattern.test(repository) && !repository.includes('..')
    ? repository
    : '';
}

export function validBranch(branch: string) {
  return (
    branchPattern.test(branch) &&
    !branch.includes('..') &&
    !branch.startsWith('-')
  );
}

export function validModule(module: string) {
  return module.length <= 200 && modulePattern.test(module);
}

/**
 * Splits and normalizes `owner/repo[@branch][#module]` entries, as NexCore's
 * BUILD_TARGETS reads them; returns the invalid ones too.
 */
export function parseBuildTargets(raw: string) {
  const targets: string[] = [];
  const invalid: string[] = [];
  for (const item of raw.split(/[\s,]+/).filter(Boolean)) {
    const hash = item.indexOf('#');
    const source = hash >= 0 ? item.slice(0, hash) : item;
    const module = hash >= 0 ? item.slice(hash + 1) : '';
    const at = source.lastIndexOf('@');
    const repository = normalizeRepository(
      at > 0 ? source.slice(0, at) : source
    );
    const branch = at > 0 ? source.slice(at + 1) : 'main';
    if (
      !repository ||
      !validBranch(branch) ||
      (hash >= 0 && !validModule(module))
    )
      invalid.push(item);
    else {
      const target = `${repository}@${branch}${module ? `#${module}` : ''}`;
      if (!targets.includes(target)) targets.push(target);
    }
  }
  return { targets, invalid };
}

/** `owner/repo@branch` of a build target, without its `#module`. */
export function targetSource(target: string) {
  const hash = target.indexOf('#');
  return hash >= 0 ? target.slice(0, hash) : target;
}

function validPort(port: number | undefined) {
  return (
    port === undefined || (Number.isInteger(port) && port >= 1 && port <= 65535)
  );
}

const MAX_CONFIG_BYTES = 4000;

/** Returns problems in the order the form shows its fields. Empty means valid. */
export function validate(config: StackConfig): string[] {
  const problems: string[] = [];
  if (!channelPattern.test(config.channel))
    problems.push('Image channel must be a tag such as edge or 0.10.0.');
  switch (config.role) {
    case 'master':
      if (config.buildTargets.length === 0)
        problems.push('Add at least one build target (owner/repo@branch).');
      for (const target of config.buildTargets) {
        const { invalid } = parseBuildTargets(target);
        if (invalid.length) problems.push(`Build target ${target} is invalid.`);
      }
      if (config.platforms.length === 0)
        problems.push('Choose at least one replica platform.');
      if (!validPort(config.port))
        problems.push('Webhook port must be between 1 and 65535.');
      break;
    case 'builders':
      if (!masterUrlPattern.test(config.masterUrl))
        problems.push(
          'Master URL must be http(s)://host[:port] without credentials.'
        );
      if (config.builders.length === 0)
        problems.push('Choose at least one builder kind.');
      if (
        !Number.isInteger(config.instances) ||
        config.instances < 1 ||
        config.instances > 4
      )
        problems.push('Builders per kind must be between 1 and 4.');
      break;
    case 'replica':
      if (!masterUrlPattern.test(config.masterUrl))
        problems.push(
          'Master URL must be http(s)://host[:port] without credentials.'
        );
      if (!normalizeRepository(config.repository))
        problems.push('Repository must be owner/repo.');
      if (!validBranch(config.branch)) problems.push('Branch is invalid.');
      if (!publicKeyPattern.test(config.publicKey))
        problems.push(
          'Release public key must be the RELEASE_PUBLIC_KEY value the master prints (base64, starts with MCow).'
        );
      if (!validPort(config.port))
        problems.push('Site port must be between 1 and 65535.');
      break;
    default:
      problems.push('Unknown role.');
  }
  // Vessel caps a label value at 4096 bytes; the settings are stored as one.
  if (new TextEncoder().encode(configLabel(config)).length > MAX_CONFIG_BYTES)
    problems.push(
      'These settings are too long to store on the stack. Use fewer build targets.'
    );
  return problems;
}

const stackNamePattern = /^[a-z0-9][a-z0-9_-]{0,62}$/;

export function validStackName(name: string) {
  return stackNamePattern.test(name);
}

/** A JSON string is a valid YAML double-quoted scalar. */
function q(value: string | number) {
  return JSON.stringify(String(value));
}

function image(kind: string, channel: string) {
  return q(`${IMAGE_REPOSITORY}:${kind}-${channel}`);
}

function required(name: string) {
  return q(`\${${name}:?required}`);
}

function secretEntries(names: SecretName[]): ComposeEnvEntry[] {
  return names.map((name) => ({
    name,
    secret: true,
    description: SECRET_DESCRIPTIONS[name],
  }));
}

/** The non-secret settings, stored on the stack so the page can edit it later. */
export function configLabel(config: StackConfig) {
  return JSON.stringify(config);
}

function labels(entries: Record<string, string>) {
  return [
    '    labels:',
    ...Object.entries(entries).map(
      ([key, value]) => `      ${q(`${LABEL_PREFIX}${key}`)}: ${q(value)}`
    ),
  ];
}

function builderService(
  name: string,
  kind: BuilderKind,
  config: CommonConfig,
  masterUrl: string,
  dependsOnMaster: boolean,
  extraLabels: Record<string, string> = {}
) {
  return [
    `  ${name}:`,
    `    image: ${image(`builder-${kind}`, config.channel)}`,
    '    environment:',
    `      MASTER_URL: ${masterUrl}`,
    `      BUILDER_TOKEN: ${required('BUILDER_TOKEN')}`,
    `      BUILDER_CACHE_DIR: ${q('/var/lib/nexcore-cache')}`,
    '    volumes:',
    `      - ${q('builder-cache:/var/lib/nexcore-cache')}`,
    ...(dependsOnMaster ? ['    depends_on:', `      - ${q('master')}`] : []),
    '    networks:',
    `      - ${q('nexcore')}`,
    // Builders run repository code; NexCore's own scaler drops all capabilities too.
    '    cap_drop:',
    `      - ${q('ALL')}`,
    `    restart: ${q('unless-stopped')}`,
    ...labels({ role: 'builder', kind, ...extraLabels }),
  ];
}

function footer(volumes: string[]) {
  return [
    'networks:',
    '  nexcore: {}',
    ...(volumes.length
      ? ['volumes:', ...volumes.map((volume) => `  ${volume}: {}`)]
      : []),
  ];
}

/** Compose file and variables for one stack. Call `validate` first. */
export function buildStack(input: StackConfig): StackFile {
  const config: StackConfig =
    input.role === 'replica'
      ? { ...input, repository: normalizeRepository(input.repository) }
      : input;
  const lines = ['services:'];
  let env: ComposeEnvEntry[];
  let publishesPorts = false;
  const meta = configLabel(config);
  switch (config.role) {
    case 'master': {
      publishesPorts = config.port !== undefined;
      lines.push(
        '  master:',
        `    image: ${image('master', config.channel)}`,
        '    environment:',
        `      MASTER_TOKEN: ${required('MASTER_TOKEN')}`,
        `      BUILDER_TOKEN: ${required('BUILDER_TOKEN')}`,
        `      WEBHOOK_SECRET: ${required('WEBHOOK_SECRET')}`,
        `      GITHUB_TOKEN: ${required('GITHUB_TOKEN')}`,
        `      RELEASE_SIGNING_KEY: ${required('RELEASE_SIGNING_KEY')}`,
        `      BUILD_TARGETS: ${required('BUILD_TARGETS')}`,
        `      REPLICA_PLATFORMS: ${required('REPLICA_PLATFORMS')}`,
        '    volumes:',
        `      - ${q('master-data:/var/lib/nexcore')}`,
        ...(publishesPorts
          ? ['    ports:', `      - ${q(`${config.port}:${MASTER_PORT}`)}`]
          : []),
        '    networks:',
        `      - ${q('nexcore')}`,
        '    cap_drop:',
        `      - ${q('ALL')}`,
        `    restart: ${q('unless-stopped')}`,
        ...labels({ role: 'master', config: meta })
      );
      for (const kind of config.builders)
        lines.push(
          ...builderService(
            `builder-${kind}`,
            kind,
            config,
            q(`http://master:${MASTER_PORT}`),
            true
          )
        );
      lines.push(
        ...footer(
          config.builders.length
            ? ['master-data', 'builder-cache']
            : ['master-data']
        )
      );
      env = [
        ...secretEntries([
          'MASTER_TOKEN',
          'BUILDER_TOKEN',
          'WEBHOOK_SECRET',
          'GITHUB_TOKEN',
          'RELEASE_SIGNING_KEY',
        ]),
        { name: 'BUILD_TARGETS', value: config.buildTargets.join(',') },
        { name: 'REPLICA_PLATFORMS', value: config.platforms.join(',') },
      ];
      break;
    }
    case 'builders': {
      let first = true;
      for (const kind of config.builders)
        for (let index = 1; index <= config.instances; index++) {
          lines.push(
            ...builderService(
              `builder-${kind}-${index}`,
              kind,
              config,
              required('MASTER_URL'),
              false,
              first ? { config: meta } : {}
            )
          );
          first = false;
        }
      lines.push(...footer(['builder-cache']));
      env = [
        { name: 'MASTER_URL', value: config.masterUrl },
        ...secretEntries(['BUILDER_TOKEN']),
      ];
      break;
    }
    case 'replica': {
      publishesPorts = config.port !== undefined;
      lines.push(
        '  site:',
        `    image: ${image('replica', config.channel)}`,
        '    environment:',
        `      MASTER_URL: ${required('MASTER_URL')}`,
        `      MASTER_TOKEN: ${required('MASTER_TOKEN')}`,
        `      RELEASE_PUBLIC_KEY: ${required('RELEASE_PUBLIC_KEY')}`,
        `      GITHUB_REPOSITORY: ${required('GITHUB_REPOSITORY')}`,
        `      GITHUB_BRANCH: ${required('GITHUB_BRANCH')}`,
        '    volumes:',
        `      - ${q('site-data:/var/lib/nexcore-replica')}`,
        ...(publishesPorts
          ? ['    ports:', `      - ${q(`${config.port}:${REPLICA_PORT}`)}`]
          : []),
        '    networks:',
        `      - ${q('nexcore')}`,
        `    restart: ${q('unless-stopped')}`,
        ...labels({
          role: 'replica',
          repository: normalizeRepository(config.repository),
          branch: config.branch,
          config: meta,
        }),
        ...footer(['site-data'])
      );
      env = [
        { name: 'MASTER_URL', value: config.masterUrl },
        ...secretEntries(['MASTER_TOKEN']),
        { name: 'RELEASE_PUBLIC_KEY', value: config.publicKey },
        {
          name: 'GITHUB_REPOSITORY',
          value: normalizeRepository(config.repository),
        },
        { name: 'GITHUB_BRANCH', value: config.branch },
      ];
      break;
    }
    default:
      throw new Error('Unknown role');
  }
  return {
    stackFileContent: `${lines.join('\n')}\n`,
    env,
    publishesPorts,
  };
}

/** Reads back a config label written by `buildStack`; `undefined` if it is not one. */
export function parseConfigLabel(value: string | undefined) {
  if (!value) return undefined;
  try {
    const parsed = JSON.parse(value) as Partial<StackConfig> | null;
    if (
      !parsed ||
      typeof parsed !== 'object' ||
      !ROLES.includes(parsed.role as Role)
    )
      return undefined;
    const config = parsed as StackConfig;
    return validate(config).length === 0 ? config : undefined;
  } catch {
    return undefined;
  }
}

export function defaultConfig(role: Role): StackConfig {
  switch (role) {
    case 'master':
      return {
        role,
        channel: DEFAULT_CHANNEL,
        buildTargets: [],
        platforms: ['linux-x64'],
        port: MASTER_PORT,
        builders: ['node'],
      };
    case 'builders':
      return {
        role,
        channel: DEFAULT_CHANNEL,
        masterUrl: '',
        builders: ['node'],
        instances: 1,
      };
    case 'replica':
    default:
      return {
        role: 'replica',
        channel: DEFAULT_CHANNEL,
        masterUrl: '',
        repository: '',
        branch: 'main',
        publicKey: '',
        port: 8081,
      };
  }
}
