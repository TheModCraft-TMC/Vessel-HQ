import { useState } from 'react';
import { ShieldCheck } from 'lucide-react';

import { useEnvironmentList } from '@/domains/environments';
import { Button } from '@/ui/components/buttons';
import { Widget } from '@/ui/components/Widget';
import { Alert } from '@/ui/components/feedback/Alert';

import type {
  ExtensionApproval,
  ExtensionPermission,
  ExtensionRecord,
} from '../../models/types';

/** Capabilities scoped to stacks: explicit stack IDs or stacks the extension owns. */
const stackScoped: ExtensionPermission['capability'][] = [
  'stacks.network.read',
  'stacks.traffic.read',
  'stacks.delivery.read',
  'stacks.gitops.sync',
  'stacks.images.read',
  'stacks.images.update',
  'stacks.images.configure',
  'stacks.images.auto-update',
  'stacks.labels.read',
];
const composeDeploy = 'stacks.compose.deploy';
/** Capabilities granted without environment scopes. */
const unscoped: ExtensionPermission['capability'][] = [
  'ui.native',
  'storage.read',
  'storage.write',
  'storage.service.read',
  'storage.service.write',
  'settings.service.read',
  'settings.service.secrets.read',
];

/** Environments to offer for a request: its own list, or every environment. */
function offeredEnvironments(
  permission: ExtensionPermission,
  allEnvironmentIds: number[]
) {
  return permission.anyEnvironment
    ? allEnvironmentIds
    : permission.environmentIds;
}

/**
 * The checkbox keys of the saved approval, limited to what this revision
 * requests. A new revision has no grants, so it starts with a fresh review.
 */
function savedSelection(extension: ExtensionRecord) {
  if (extension.status !== 'approved')
    return {
      selected: [],
      trusted: false,
      serviceReadEnabled: false,
      composeAccepted: false,
      narrowed: [],
    };
  const narrowed: string[] = [];
  const selected = extension.manifest.permissions.flatMap((permission) => {
    const grant = extension.grants.find(
      (item) => item.capability === permission.capability
    );
    // Saving sends the requested label prefixes, so a grant saved with fewer
    // prefixes is not preselected: saving it unchanged would widen it.
    const samePrefixes =
      (grant?.labelPrefixes ?? []).length ===
        (permission.labelPrefixes ?? []).length &&
      (permission.labelPrefixes ?? []).every((prefix) =>
        grant?.labelPrefixes?.includes(prefix)
      );
    if (!grant) return [];
    if (!samePrefixes) {
      narrowed.push(permission.capability);
      return [];
    }
    const { capability } = permission;
    if (unscoped.includes(capability)) return [capability];
    return [
      ...(permission.anyEnvironment
        ? grant.environmentIds
        : permission.environmentIds.filter((id) =>
            grant.environmentIds.includes(id)
          )
      ).map((id) => `${capability}:${id}`),
      ...(permission.stackIds ?? [])
        .filter((id) => grant.stackIds?.includes(id))
        .map((id) => `${capability}:stack:${id}`),
      ...(permission.ownedStacks && grant.ownedStacks
        ? [`${capability}:owned`]
        : []),
      ...(capability === composeDeploy &&
      permission.publishPorts &&
      grant.publishPorts
        ? [`${composeDeploy}:ports`]
        : []),
    ];
  });
  return {
    selected,
    trusted: selected.includes('ui.native') && extension.trustedNativeUI,
    serviceReadEnabled:
      selected.some((key) => key.startsWith('environments.read:')) &&
      !!extension.serviceReadEnabled,
    narrowed,
    composeAccepted: selected.some((key) =>
      key.startsWith(`${composeDeploy}:`)
    ),
  };
}

export function PermissionReview({
  extension,
  busy,
  onCancel,
  onApprove,
}: {
  extension: ExtensionRecord;
  busy: boolean;
  onCancel: () => void;
  onApprove: (approval: ExtensionApproval) => Promise<unknown>;
}) {
  const saved = savedSelection(extension);
  const requestsAnyEnvironment = extension.manifest.permissions.some(
    (permission) => permission.anyEnvironment
  );
  const environmentList = useEnvironmentList(
    { pageLimit: 0 },
    { enabled: requestsAnyEnvironment }
  );
  const environmentNames = new Map(
    environmentList.environments.map((environment) => [
      environment.Id,
      environment.Name,
    ])
  );
  // Saved grants stay offered even if the environment list does not show them.
  const allEnvironmentIds = [
    ...new Set([
      ...environmentList.environments.map((environment) => environment.Id),
      ...extension.grants.flatMap((grant) => grant.environmentIds),
    ]),
  ].sort((a, b) => a - b);
  const [selected, setSelected] = useState<string[]>(saved.selected);
  const [trusted, setTrusted] = useState(saved.trusted);
  const [serviceReadEnabled, setServiceReadEnabled] = useState(
    saved.serviceReadEnabled
  );
  const [composeAccepted, setComposeAccepted] = useState(saved.composeAccepted);
  const requestsNativeUI = extension.manifest.permissions.some(
    (permission) => permission.capability === 'ui.native'
  );
  const nativeSelected = selected.includes('ui.native');
  const environmentReadSelected = selected.some((key) =>
    key.startsWith('environments.read:')
  );
  const requestsCompose = extension.manifest.permissions.some(
    (permission) => permission.capability === composeDeploy
  );
  const composeSelected = selected.some(
    (key) =>
      key.startsWith(`${composeDeploy}:`) && key !== `${composeDeploy}:ports`
  );

  function toggle(key: string) {
    if (key.startsWith('environments.read:')) {
      setServiceReadEnabled(false);
    }
    // Widening Compose access needs a fresh acknowledgement.
    if (key.startsWith(`${composeDeploy}:`) && !selected.includes(key)) {
      setComposeAccepted(false);
    }
    setSelected((previous) =>
      previous.includes(key)
        ? previous.filter((value) => value !== key)
        : [...previous, key]
    );
  }

  function submit() {
    const grants = extension.manifest.permissions.flatMap<ExtensionPermission>(
      (permission) => {
        if (unscoped.includes(permission.capability)) {
          return selected.includes(permission.capability)
            ? [{ capability: permission.capability, environmentIds: [] }]
            : [];
        }
        const environmentIds = offeredEnvironments(
          permission,
          allEnvironmentIds
        ).filter((id) => selected.includes(`${permission.capability}:${id}`));
        if (stackScoped.includes(permission.capability)) {
          const stackIds =
            permission.stackIds?.filter((id) =>
              selected.includes(`${permission.capability}:stack:${id}`)
            ) || [];
          const ownedStacks =
            !!permission.ownedStacks &&
            selected.includes(`${permission.capability}:owned`);
          return environmentIds.length && (stackIds.length || ownedStacks)
            ? [
                {
                  capability: permission.capability,
                  environmentIds,
                  ...(stackIds.length ? { stackIds } : {}),
                  ...(ownedStacks ? { ownedStacks } : {}),
                  ...(permission.labelPrefixes?.length
                    ? { labelPrefixes: permission.labelPrefixes }
                    : {}),
                },
              ]
            : [];
        }
        if (permission.capability === composeDeploy) {
          const publishPorts =
            !!permission.publishPorts &&
            selected.includes(`${composeDeploy}:ports`);
          return environmentIds.length && composeAccepted
            ? [
                {
                  capability: composeDeploy,
                  environmentIds,
                  ...(permission.labelPrefixes?.length
                    ? { labelPrefixes: permission.labelPrefixes }
                    : {}),
                  ...(publishPorts ? { publishPorts } : {}),
                },
              ]
            : [];
        }
        return environmentIds.length
          ? [{ capability: permission.capability, environmentIds }]
          : [];
      }
    );
    void onApprove({
      revision: extension.revision,
      trustedNativeUI: nativeSelected && trusted,
      serviceReadEnabled: environmentReadSelected && serviceReadEnabled,
      grants,
    });
  }

  return (
    <Widget>
      <Widget.Title
        icon={ShieldCheck}
        title={`Review ${extension.manifest.name} permissions`}
      />
      <Widget.Body>
        <p>
          {extension.status === 'approved'
            ? `Revision ${extension.revision}. The saved approval is selected. Change it and save to update the approval.`
            : `Revision ${extension.revision}. Nothing is selected automatically. Select only the capabilities, environments, and stacks you approve.`}
        </p>
        {saved.narrowed.length > 0 && (
          <p>
            Saved with fewer labels than requested, so not selected:{' '}
            {saved.narrowed.join(', ')}. Saving now removes them. Select them
            again only if you approve all the listed labels.
          </p>
        )}
        {requestsNativeUI && (
          <Alert color="warn" title="Native UI is trusted code">
            Native frontend code runs inside the console and can access your
            browser session. Backend capability grants do not isolate browser
            code. Only approve packages you trust.
          </Alert>
        )}
        {requestsCompose && (
          <Alert
            color="error"
            title="Compose deploy is close to root on the host"
          >
            This lets the extension create Docker Compose stacks in the selected
            environments and rewrite the stacks it created. Running containers
            from any image you did not build is close to root access on that
            host. Vessel blocks host mounts, privileged settings and host
            networking, and shows every deployment for your confirmation, but
            the images themselves are not checked. A malicious native package
            can already call admin APIs from your session, so these limits
            mainly contain mistakes and untrusted files. Only approve packages
            you trust.
          </Alert>
        )}
        <fieldset disabled={busy} className="mt-3 space-y-2">
          <legend className="text-sm">Requested permissions</legend>
          {extension.manifest.permissions.length === 0 && (
            <p>No permissions requested.</p>
          )}
          {extension.manifest.permissions.map((permission) => (
            <div key={permission.capability}>
              {permission.capability === 'ui.native' ? (
                <label className="flex items-center gap-2">
                  <input
                    type="checkbox"
                    checked={nativeSelected}
                    onChange={() => toggle('ui.native')}
                  />
                  Run native UI code
                </label>
              ) : permission.capability === 'storage.read' ||
                permission.capability === 'storage.write' ||
                permission.capability === 'storage.service.read' ||
                permission.capability === 'storage.service.write' ||
                permission.capability === 'settings.service.read' ||
                permission.capability === 'settings.service.secrets.read' ? (
                <label className="flex items-center gap-2">
                  <input
                    type="checkbox"
                    checked={selected.includes(permission.capability)}
                    onChange={() => toggle(permission.capability)}
                  />
                  {permission.capability === 'storage.read'
                    ? 'Read this extension’s saved notes'
                    : permission.capability === 'storage.write'
                      ? 'Write this extension’s saved notes'
                      : permission.capability === 'storage.service.read'
                        ? 'Allow the service to read its saved notes without a user session'
                        : permission.capability === 'storage.service.write'
                          ? 'Allow the service to write its saved notes without a user session'
                          : permission.capability === 'settings.service.read'
                            ? 'Allow the service to read its public settings'
                            : 'Allow the service to read its secret settings'}
                </label>
              ) : (
                <>
                  {permission.anyEnvironment && (
                    <p className="text-muted">
                      {permission.capability}: the package lets you choose the
                      environments.
                      {environmentList.isLoading
                        ? ' Loading environments…'
                        : ''}
                    </p>
                  )}
                  {offeredEnvironments(permission, allEnvironmentIds).map(
                    (id) => (
                      <label key={id} className="flex items-center gap-2">
                        <input
                          type="checkbox"
                          checked={selected.includes(
                            `${permission.capability}:${id}`
                          )}
                          onChange={() =>
                            toggle(`${permission.capability}:${id}`)
                          }
                        />
                        {permission.capability} — environment{' '}
                        {environmentNames.get(id)
                          ? `${environmentNames.get(id)} (${id})`
                          : id}
                      </label>
                    )
                  )}
                </>
              )}
              {permission.capability === composeDeploy && (
                <div className="mt-2 ml-4 space-y-2">
                  <p className="text-muted">
                    Creates new stacks and updates only stacks this extension
                    created.{' '}
                    {permission.labelPrefixes?.length
                      ? `Labels allowed: ${permission.labelPrefixes.join(', ')}`
                      : 'No labels allowed.'}
                  </p>
                  {permission.publishPorts && (
                    <label className="flex items-center gap-2">
                      <input
                        type="checkbox"
                        checked={selected.includes(`${composeDeploy}:ports`)}
                        onChange={() => toggle(`${composeDeploy}:ports`)}
                      />
                      Allow publishing ports on the host
                    </label>
                  )}
                  <label className="flex items-center gap-2">
                    <input
                      type="checkbox"
                      checked={composeAccepted}
                      onChange={(event) =>
                        setComposeAccepted(event.target.checked)
                      }
                      data-cy="extension-compose-accept"
                    />
                    I understand Compose deploy is close to root on these hosts.
                  </label>
                </div>
              )}
              {stackScoped.includes(permission.capability) && (
                <div className="mt-2 ml-4 space-y-2">
                  <p className="text-muted">
                    Applies only to the selected stacks in the selected
                    environments.
                    {permission.labelPrefixes?.length
                      ? ` Labels read: ${permission.labelPrefixes.join(', ')}`
                      : ''}
                  </p>
                  {permission.ownedStacks && (
                    <label className="flex items-center gap-2">
                      <input
                        type="checkbox"
                        checked={selected.includes(
                          `${permission.capability}:owned`
                        )}
                        onChange={() =>
                          toggle(`${permission.capability}:owned`)
                        }
                      />
                      {permission.capability} — stacks this extension created
                    </label>
                  )}
                  {permission.stackIds?.map((id) => (
                    <label key={id} className="flex items-center gap-2">
                      <input
                        type="checkbox"
                        checked={selected.includes(
                          `${permission.capability}:stack:${id}`
                        )}
                        onChange={() =>
                          toggle(`${permission.capability}:stack:${id}`)
                        }
                      />
                      {permission.capability} — stack {id}
                    </label>
                  ))}
                </div>
              )}
            </div>
          ))}
          {nativeSelected && (
            <label className="flex items-center gap-2">
              <input
                type="checkbox"
                checked={trusted}
                onChange={(event) => setTrusted(event.target.checked)}
              />
              I trust this package to run code inside the Vessel console.
            </label>
          )}
          {environmentReadSelected && (
            <div>
              <label className="flex items-center gap-2">
                <input
                  type="checkbox"
                  checked={serviceReadEnabled}
                  onChange={(event) =>
                    setServiceReadEnabled(event.target.checked)
                  }
                />
                Allow unattended read-only gRPC access to selected environments
              </label>
              <p className="text-muted">
                Allows the extension service to read approved environment
                metadata without an active user session, using its mTLS
                identity. No credentials or infrastructure operations are
                exposed. Changing environment scopes clears this
                acknowledgement.
              </p>
            </div>
          )}
        </fieldset>
        <div className="mt-4 flex gap-2">
          <Button
            disabled={
              busy ||
              (nativeSelected && !trusted) ||
              (composeSelected && !composeAccepted)
            }
            onClick={submit}
            data-cy="extension-approve"
          >
            Save permission approval
          </Button>
          <Button
            color="secondary"
            disabled={busy}
            onClick={onCancel}
            data-cy="extension-cancel-review"
          >
            Cancel
          </Button>
        </div>
      </Widget.Body>
    </Widget>
  );
}
