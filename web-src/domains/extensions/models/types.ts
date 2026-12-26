export interface ExtensionPermission {
  capability:
    | 'ui.native'
    | 'storage.read'
    | 'storage.write'
    | 'storage.service.read'
    | 'storage.service.write'
    | 'settings.service.read'
    | 'settings.service.secrets.read'
    | 'environments.read'
    | 'containers.read'
    | 'stacks.read'
    | 'stacks.delivery.read'
    | 'stacks.gitops.sync'
    | 'stacks.images.read'
    | 'stacks.images.update'
    | 'stacks.images.configure'
    | 'stacks.images.auto-update'
    | 'stacks.network.read'
    | 'stacks.traffic.read'
    | 'stacks.compose.deploy'
    | 'stacks.labels.read';
  environmentIds: number[];
  stackIds?: number[];
  /** Applies to stacks this extension created through `stacks.compose.deploy`. */
  ownedStacks?: boolean;
  /** Label namespaces the extension may write (deploy) or read (`stacks.labels.read`). */
  labelPrefixes?: string[];
  /** `stacks.compose.deploy` only: allows `ports:` that publish on the host. */
  publishPorts?: boolean;
  /**
   * Manifest requests only: the administrator chooses the environments at
   * approval. `environmentIds` is empty in the request and lists them in the grant.
   */
  anyEnvironment?: boolean;
}

export interface ExtensionManifest {
  id: string;
  name: string;
  version: string;
  description?: string;
  apiVersion: 'v1';
  packageDigest: string;
  permissions: ExtensionPermission[];
  settings?: {
    fields: Record<
      string,
      {
        type: 'string' | 'boolean' | 'integer';
        required?: boolean;
        secret?: boolean;
        enum?: string[];
      }
    >;
  };
  ui?: {
    entry: string;
    slots: {
      id: string;
      title: string;
      slot:
        | 'extension.page'
        | 'app-delivery.page'
        | 'docker.stack.detail.action';
    }[];
  };
  backend?: {
    type: 'executable';
    entrypoints: Partial<Record<'linux-amd64' | 'linux-arm64', string>>;
  };
}

export interface ExtensionRecord {
  safetyReason?: string;
  id: number;
  manifest: ExtensionManifest;
  revision: number;
  status: 'pending_approval' | 'approved' | 'disabled';
  grants: ExtensionPermission[];
  trustedNativeUI: boolean;
  serviceReadEnabled?: boolean;
  packageAvailable?: boolean;
  archiveDigest?: string;
  updatedAt: number;
}

export interface ExtensionApproval {
  revision: number;
  trustedNativeUI: boolean;
  serviceReadEnabled: boolean;
  grants: ExtensionPermission[];
}

/** A newer extension hub version of an installed extension. */
export interface ExtensionUpdate {
  /** Registration ID. */
  id: number;
  extensionId: string;
  name: string;
  installedVersion: string;
  availableVersion: string;
  source?: string;
}

export interface ExtensionUpdates {
  /** False when the server runs with an empty `--extension-hub-url`. */
  enabled: boolean;
  hubURL?: string;
  updates: ExtensionUpdate[];
}

/** An extension hub catalog entry, with what is installed of it. */
export interface HubExtension {
  extensionId: string;
  name: string;
  version: string;
  description?: string;
  category?: string;
  source?: string;
  /** Registration ID; absent when the extension is not installed. */
  installedId?: number;
  installedVersion?: string;
  updateAvailable: boolean;
}

export interface HubCatalog {
  /** False when the server runs with an empty `--extension-hub-url`. */
  enabled: boolean;
  hubURL?: string;
  extensions: HubExtension[];
}
