import YAML from 'yaml';

import type { StackImagePin } from '@/domains/stacks/models/types';

const SHORT_DIGEST_LENGTH = 12;

/** The digest without algorithm, shortened for display */
export function shortDigest(digest: string) {
  return digest.replace(/^sha256:/, '').slice(0, SHORT_DIGEST_LENGTH);
}

/**
 * Reads the image of each service of a stack file, by service name; undefined
 * when the file cannot be read.
 */
export function stackFileServiceImages(
  content: string
): Record<string, string> | undefined {
  try {
    const services: unknown = YAML.parse(content)?.services;
    if (!services || typeof services !== 'object') {
      return undefined;
    }

    return Object.fromEntries(
      Object.entries(services).map(([name, service]) => {
        const image: unknown =
          service && typeof service === 'object' && 'image' in service
            ? service.image
            : '';
        return [name, typeof image === 'string' ? image : ''];
      })
    );
  } catch {
    return undefined;
  }
}

/** Explains that a pinned service keeps its digest whatever its image says */
export function pinNotice(service: string, pin: StackImagePin) {
  return `${service} is pinned to ${shortDigest(pin.digest)}; unpin it to apply image changes`;
}

/** Lists the pinned services whose image an edit changes */
export function editedPinnedServices(
  pins: Record<string, StackImagePin> | undefined,
  before: string,
  after: string
) {
  if (!pins || Object.keys(pins).length === 0 || before === after) {
    return [];
  }

  const imagesBefore = stackFileServiceImages(before) ?? {};
  const imagesAfter = stackFileServiceImages(after);
  if (!imagesAfter) {
    return [];
  }

  return Object.keys(pins)
    .filter(
      (service) =>
        service in imagesAfter && imagesAfter[service] !== imagesBefore[service]
    )
    .sort((a, b) => a.localeCompare(b));
}
