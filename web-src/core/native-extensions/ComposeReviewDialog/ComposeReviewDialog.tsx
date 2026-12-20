'use client';

import { useState } from 'react';

import { Button } from '@/ui/components/buttons';
import { Modal, ModalType, type OnSubmit } from '@/ui/components/dialog';
import { Input } from '@/ui/components/forms/Input';

import type { ComposePlan } from '../sdk';

import styles from './ComposeReviewDialog.module.css';

export interface ComposeReviewSecret {
  name: string;
  description?: string;
  /** The stack already stores a value; leaving the field empty keeps it. */
  stored: boolean;
  /** The file has no default for it, so a value is needed. */
  required: boolean;
}

function placeholder(secret: ComposeReviewSecret) {
  if (secret.stored) return 'Leave empty to keep the stored value';
  if (!secret.required)
    return "Optional: leave empty to use the file's default";
  return '';
}

/**
 * Host-owned review of an extension's Compose write. It shows the server's own
 * summary of the file and collects secret values, which the extension never sees.
 */
export function ComposeReviewDialog({
  extensionName,
  plan,
  secrets,
  onSubmit,
}: {
  extensionName: string;
  plan: ComposePlan;
  secrets: ComposeReviewSecret[];
  onSubmit: OnSubmit<Record<string, string>>;
}) {
  const [values, setValues] = useState<Record<string, string>>({});
  const missing = secrets.filter(
    (secret) => secret.required && !secret.stored && !values[secret.name]
  );
  const { summary } = plan;
  return (
    <Modal
      aria-label="Review extension deployment"
      onDismiss={() => onSubmit()}
      size="lg"
      className={styles.root}
    >
      <Modal.Header
        title={
          plan.mode === 'create'
            ? `${extensionName} wants to create stack ${plan.stackName}`
            : `${extensionName} wants to update stack ${plan.stackName}`
        }
        modalType={ModalType.Warn}
      />
      <Modal.Body>
        <p>
          Environment {plan.environmentId}. Vessel checked this file against the
          extension Compose profile: no bind mounts, host namespaces, privileged
          mode, devices or builds. The images below still run code you are
          trusting.
        </p>
        <table className={styles.table}>
          <thead>
            <tr>
              <th>Service</th>
              <th>Image</th>
              <th>Ports</th>
              <th>Volumes</th>
            </tr>
          </thead>
          <tbody>
            {(summary.services ?? []).map((service) => (
              <tr key={service.name}>
                <td>{service.name}</td>
                <td>
                  <code className={styles.image}>{service.image}</code>
                </td>
                <td>{(service.ports ?? []).join(', ') || 'none'}</td>
                <td>{(service.volumes ?? []).join(', ') || 'none'}</td>
              </tr>
            ))}
          </tbody>
        </table>
        <p className="text-muted">
          Docker volumes: {(summary.volumes ?? []).join(', ') || 'none'}. File{' '}
          <code>{plan.fileDigest.slice(0, 19)}…</code>
        </p>
        {secrets.length > 0 && (
          <fieldset className={styles.secrets}>
            <legend>Secret values</legend>
            <p className="text-muted">
              Typed here, sent only with this deployment and stored with the
              stack. The extension does not receive them.
            </p>
            {secrets.map((secret) => (
              <label key={secret.name} className={styles.secret}>
                <span>
                  <code>{secret.name}</code>
                  {secret.description ? ` — ${secret.description}` : ''}
                </span>
                <Input
                  type="password"
                  autoComplete="new-password"
                  aria-label={secret.name}
                  data-cy={`compose-review-secret-${secret.name}`}
                  placeholder={placeholder(secret)}
                  value={values[secret.name] || ''}
                  onChange={(event) =>
                    setValues((previous) => ({
                      ...previous,
                      [secret.name]: event.target.value,
                    }))
                  }
                />
              </label>
            ))}
          </fieldset>
        )}
      </Modal.Body>
      <Modal.Footer>
        <Button
          color="default"
          onClick={() => onSubmit()}
          data-cy="compose-review-cancel"
        >
          Cancel
        </Button>
        <Button
          color="warning"
          disabled={missing.length > 0}
          data-cy="compose-review-confirm"
          onClick={() =>
            onSubmit(
              Object.fromEntries(
                Object.entries(values).filter(([, value]) => value !== '')
              )
            )
          }
        >
          {plan.mode === 'create' ? 'Create and deploy' : 'Update and deploy'}
        </Button>
      </Modal.Footer>
    </Modal>
  );
}
