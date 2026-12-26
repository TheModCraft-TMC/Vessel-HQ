import type { ComponentType } from 'react';

import type { NativeExtensionPageProps, NativeExtensionProps } from './sdk';

export interface NativeExtensionRegistration {
  id: string;
  packageDigest: string;
  uiEntry?: string;
  slots?: { id: string; title: string; slot: string }[];
  /** Stack actions take `NativeExtensionProps`; page slots take `NativeExtensionPageProps`. */
  load: () => Promise<{
    default:
      | ComponentType<NativeExtensionProps>
      | ComponentType<NativeExtensionPageProps>;
  }>;
}
