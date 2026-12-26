import { useState } from 'react';
import { Download } from 'lucide-react';
import { Link } from '@console/navigation/Link';

import { Button } from '@/ui/components/buttons';
import { Widget } from '@/ui/components/Widget';
import { Alert } from '@/ui/components/feedback/Alert';

import type { ExtensionUpdate } from '../../models/types';
import {
  useExtensionActions,
  useExtensionUpdates,
} from '../../queries/useExtensions';

import styles from './ExtensionsView.module.css';

/** Lists newer extension hub versions of installed extensions and installs them. */
export function ExtensionUpdates({ disabled }: { disabled?: boolean }) {
  const updates = useExtensionUpdates();
  const { update } = useExtensionActions();
  const [updated, setUpdated] = useState<ExtensionUpdate>();
  const [error, setError] = useState('');

  async function install(item: ExtensionUpdate) {
    setError('');
    setUpdated(undefined);
    try {
      await update.mutateAsync({
        id: item.id,
        version: item.availableVersion,
      });
      setUpdated(item);
    } catch (failure) {
      setError(
        failure instanceof Error
          ? failure.message
          : 'Unable to update extension'
      );
    }
  }

  if (updates.isError) {
    return (
      <p className="text-muted" role="status">
        Vessel could not reach the extension hub to check for updates.
      </p>
    );
  }

  const available = updates.data?.updates ?? [];
  if (!updated && !error && available.length === 0) {
    return null;
  }

  return (
    <div className={styles.updates}>
      {updated && (
        <Alert color="success" title={`${updated.name} updated`}>
          Version {updated.availableVersion} is installed and paused until you
          approve its permissions again.{' '}
          <Link to={`/extensions/${encodeURIComponent(updated.extensionId)}`}>
            Review {updated.name}
          </Link>
        </Alert>
      )}
      {error && <Alert color="error">{error}</Alert>}
      {available.length > 0 && (
        <Widget>
          <Widget.Title icon={Download} title="Updates available" />
          <Widget.Body>
            <p className="text-muted">
              Updates come from the extension hub and are checked against its
              checksum. An updated extension stays paused until you approve its
              permissions again.
            </p>
            <ul className={styles.updateList} aria-label="Extension updates">
              {available.map((item) => (
                <li key={item.id} className={styles.updateRow}>
                  <span className={styles.cardText}>
                    <strong>{item.name}</strong>
                    <span className="text-muted">
                      {item.installedVersion} → {item.availableVersion}
                      {item.source && (
                        <>
                          {' · '}
                          <a
                            href={item.source}
                            target="_blank"
                            rel="noreferrer"
                          >
                            Release notes
                          </a>
                        </>
                      )}
                    </span>
                  </span>
                  <Button
                    icon={Download}
                    disabled={disabled || update.isLoading}
                    onClick={() => void install(item)}
                    aria-label={`Update ${item.name} to ${item.availableVersion}`}
                    data-cy="extension-update"
                  >
                    {update.isLoading && update.variables?.id === item.id
                      ? 'Updating…'
                      : 'Update'}
                  </Button>
                </li>
              ))}
            </ul>
          </Widget.Body>
        </Widget>
      )}
    </div>
  );
}
