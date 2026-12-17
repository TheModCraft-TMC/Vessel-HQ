import {
  invokeExtensionCompose,
  invokeStackExtension,
} from '@/domains/extensions';
import { openModal } from '@/ui/components/dialog';

import type {
  ComposeDeployInput,
  ComposeDeployResult,
  ComposePlan,
  NativeExtensionCompose,
  OwnedStacks,
  StackDeliverySnapshot,
  StackLabels,
} from './sdk';
import type { RuntimeWatchdog } from './runtime-watchdog';
import {
  ComposeReviewDialog,
  type ComposeReviewSecret,
} from './ComposeReviewDialog/ComposeReviewDialog';

interface Registration {
  id: number;
  revision: number;
  packageDigest: string;
  name: string;
}

/**
 * Copies the extension's input into plain host-owned values once, so the file
 * the administrator reviews is the file that is deployed.
 */
function snapshot(input: ComposeDeployInput): ComposeDeployInput {
  return {
    environmentId: Number(input.environmentId),
    stackId: input.stackId === undefined ? undefined : Number(input.stackId),
    version: input.version === undefined ? undefined : String(input.version),
    name: String(input.name),
    stackFileContent: String(input.stackFileContent),
    env: Array.from(input.env, (entry) => ({
      name: String(entry.name),
      value: optionalText(entry.value),
      secret: entry.secret === true,
      description:
        entry.description === undefined ? undefined : String(entry.description),
    })),
  };
}

/** An empty value counts as missing, so the host dialog asks for it. */
function optionalText(value: unknown) {
  if (value === undefined) return undefined;
  const text = String(value);
  return text === '' ? undefined : text;
}

/** Plain variables are sent with the plan; secrets only after the host dialog. */
function plainEnv(input: ComposeDeployInput) {
  return input.env.map((entry) =>
    entry.secret || entry.value === undefined
      ? { name: entry.name }
      : { name: entry.name, value: entry.value }
  );
}

function composePayload(input: ComposeDeployInput, env = plainEnv(input)) {
  return {
    environmentId: input.environmentId,
    stackId: input.stackId,
    version: input.version,
    compose: {
      name: input.name,
      stackFileContent: input.stackFileContent,
      env,
    },
  };
}

/**
 * Builds the host object behind `props.compose`. Calls run through the
 * extension's runtime watchdog. `onChanged` refreshes host data after a write.
 */
export function createComposeHost(
  registration: Registration,
  guard: RuntimeWatchdog | undefined,
  onChanged?: () => Promise<unknown>,
  review: typeof reviewComposeDeployment = reviewComposeDeployment
): NativeExtensionCompose {
  const binding = {
    revision: registration.revision,
    packageDigest: registration.packageDigest,
  };
  function run<T>(task: () => Promise<T>) {
    return guard ? guard.run(task) : task();
  }
  function plan(input: ComposeDeployInput) {
    return planSnapshot(snapshot(input));
  }
  function planSnapshot(input: ComposeDeployInput) {
    return run(() =>
      invokeExtensionCompose<ComposePlan>(
        registration.id,
        'stacks.compose.validate',
        composePayload(input),
        binding
      )
    );
  }
  return {
    plan,
    async deploy(extensionInput) {
      const input = snapshot(extensionInput);
      const planned = await planSnapshot(input);
      const secretNames = new Set(
        input.env
          .filter((entry) => entry.secret || entry.value === undefined)
          .map((entry) => entry.name)
      );
      const secrets: ComposeReviewSecret[] = input.env
        .filter((entry) => secretNames.has(entry.name))
        .map((entry) => ({
          name: entry.name,
          description: entry.description,
          stored: planned.variables.some(
            (variable) => variable.name === entry.name && variable.stored
          ),
          required: planned.missing.includes(entry.name),
        }));
      const values = await review(registration.name, planned, secrets);
      if (!values) return undefined;
      const env = input.env.map((entry) =>
        secretNames.has(entry.name)
          ? values[entry.name]
            ? { name: entry.name, value: values[entry.name] }
            : { name: entry.name }
          : { name: entry.name, value: entry.value }
      );
      const result = await run(() =>
        invokeExtensionCompose<ComposeDeployResult>(
          registration.id,
          'stacks.compose.deploy',
          {
            ...composePayload(input, env),
            version: input.stackId
              ? (input.version ?? planned.version)
              : undefined,
          },
          binding
        )
      );
      await onChanged?.();
      return result;
    },
    ownedStacks() {
      return run(() =>
        invokeExtensionCompose<OwnedStacks>(
          registration.id,
          'stacks.compose.owned',
          {},
          binding
        )
      );
    },
    readLabels(target) {
      return run(() =>
        invokeExtensionCompose<StackLabels>(
          registration.id,
          'stacks.labels.read',
          target,
          binding
        )
      );
    },
    readImages(target) {
      return run(() =>
        invokeStackExtension<StackDeliverySnapshot>(
          registration.id,
          'stacks.images.read',
          target,
          binding
        )
      );
    },
  };
}

export function reviewComposeDeployment(
  extensionName: string,
  plan: ComposePlan,
  secrets: ComposeReviewSecret[]
) {
  return openModal(ComposeReviewDialog, { extensionName, plan, secrets });
}
