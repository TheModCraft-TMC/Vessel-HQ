import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';

import {
  approveExtension,
  disableExtension,
  getExtensionUpdates,
  getHubCatalog,
  installHubExtension,
  getExtensions,
  registerExtension,
  removeExtension,
  updateExtension,
  uploadExtension,
} from '../services/extensions.service';
import type { ExtensionApproval } from '../models/types';

const queryKey = ['native-extensions'];

export function useExtensions() {
  return useQuery({
    queryKey,
    queryFn: getExtensions,
    // Approval is authority for loading native code, not ordinary warm view data.
    staleTime: 0,
    refetchOnMount: 'always',
    retry: false,
    networkMode: 'always',
  });
}

export function useExtensionUpdates() {
  return useQuery({
    queryKey: [...queryKey, 'updates'],
    queryFn: getExtensionUpdates,
    // The hub is a remote site: check once per visit, not on every focus.
    staleTime: 5 * 60_000,
    refetchOnWindowFocus: false,
    retry: false,
  });
}

export function useExtensionHub({ enabled }: { enabled: boolean }) {
  return useQuery({
    queryKey: [...queryKey, 'hub'],
    queryFn: getHubCatalog,
    enabled,
    staleTime: 5 * 60_000,
    refetchOnWindowFocus: false,
    retry: false,
  });
}

export function useExtensionActions() {
  const client = useQueryClient();
  const options = { onSuccess: () => client.invalidateQueries(queryKey) };
  return {
    register: useMutation(registerExtension, options),
    upload: useMutation(
      ({ file, signal }: { file: File; signal: AbortSignal }) =>
        uploadExtension(file, signal),
      { onSettled: options.onSuccess }
    ),
    approve: useMutation(
      ({ id, approval }: { id: number; approval: ExtensionApproval }) =>
        approveExtension(id, approval),
      options
    ),
    update: useMutation(
      ({ id, version }: { id: number; version: string }) =>
        updateExtension(id, version),
      options
    ),
    install: useMutation(
      ({ extensionId, version }: { extensionId: string; version: string }) =>
        installHubExtension(extensionId, version),
      options
    ),
    disable: useMutation(disableExtension, options),
    remove: useMutation(removeExtension, options),
  };
}
