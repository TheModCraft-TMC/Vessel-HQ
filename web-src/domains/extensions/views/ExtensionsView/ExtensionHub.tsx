import { useState } from 'react';
import { Download, Store } from 'lucide-react';
import { Link } from '@console/navigation/Link';

import { Button } from '@/ui/components/buttons';
import { Alert } from '@/ui/components/feedback/Alert';

import type { HubExtension } from '../../models/types';
import {
  useExtensionActions,
  useExtensionHub,
} from '../../queries/useExtensions';

import styles from './ExtensionsView.module.css';

/** Browses the extension hub and installs extensions that are not installed yet. */
export function ExtensionHub({ disabled }: { disabled?: boolean }) {
  const [open, setOpen] = useState(false);
  const hub = useExtensionHub({ enabled: open });
  const { install } = useExtensionActions();
  const [installed, setInstalled] = useState<HubExtension>();
  const [error, setError] = useState('');

  async function run(item: HubExtension) {
    setError('');
    setInstalled(undefined);
    try {
      await install.mutateAsync({
        extensionId: item.extensionId,
        version: item.version,
      });
      setInstalled(item);
    } catch (failure) {
      setError(
        failure instanceof Error
          ? failure.message
          : 'Unable to install extension'
      );
    }
  }

  return (
    <details
      className={styles.advanced}
      onToggle={(event) => setOpen(event.currentTarget.open)}
    >
      <summary className="cursor-pointer font-semibold">
        <Store size={16} aria-hidden="true" className="mr-2 inline" />
        Browse the extension hub
      </summary>
      <div className={styles.updates}>
        <p className="text-muted">
          Vessel downloads hub packages itself and checks them against the hub
          checksum. An installed extension does nothing until you approve its
          permissions.
        </p>
        {installed && (
          <Alert color="success" title={`${installed.name} installed`}>
            It is paused until you approve its permissions.{' '}
            <Link
              to={`/extensions/${encodeURIComponent(installed.extensionId)}`}
            >
              Review {installed.name}
            </Link>
          </Alert>
        )}
        {error && <Alert color="error">{error}</Alert>}
        {hub.isLoading && open && <p role="status">Loading the hub…</p>}
        {hub.isError && (
          <Alert color="error">Vessel could not reach the extension hub.</Alert>
        )}
        {hub.data && !hub.data.enabled && (
          <p className="text-muted">
            The extension hub is turned off on this server.
          </p>
        )}
        {hub.data?.enabled && (
          <ul className={styles.updateList} aria-label="Extension hub">
            {hub.data.extensions.map((item) => (
              <li key={item.extensionId} className={styles.updateRow}>
                <span className={styles.cardText}>
                  <strong>{item.name}</strong>
                  <span className="text-muted">
                    {[item.category, `v${item.version}`]
                      .filter(Boolean)
                      .join(' · ')}
                    {item.source && (
                      <>
                        {' · '}
                        <a href={item.source} target="_blank" rel="noreferrer">
                          Details
                        </a>
                      </>
                    )}
                  </span>
                  {item.description && <span>{item.description}</span>}
                </span>
                {item.installedId ? (
                  <span className="text-muted">
                    {item.updateAvailable
                      ? `Installed ${item.installedVersion}, update above`
                      : 'Installed'}
                  </span>
                ) : (
                  <Button
                    icon={Download}
                    disabled={disabled || install.isLoading}
                    onClick={() => void run(item)}
                    aria-label={`Install ${item.name} ${item.version}`}
                    data-cy="extension-hub-install"
                  >
                    {install.isLoading &&
                    install.variables?.extensionId === item.extensionId
                      ? 'Installing…'
                      : 'Install'}
                  </Button>
                )}
              </li>
            ))}
          </ul>
        )}
      </div>
    </details>
  );
}
