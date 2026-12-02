import type { DockerNetwork, IPConfig } from './network';

const builtInNetworkNames = ['host', 'bridge', 'ingress', 'none'];

// The default network of Windows engines. On Linux any user can create a
// network with this name, so it is only a system network with the nat driver.
const windowsNatNetworkName = 'nat';

export function isSystemNetwork({
  Name,
  Driver,
}: Pick<DockerNetwork, 'Name' | 'Driver'>) {
  if (Name === windowsNatNetworkName) {
    return Driver === windowsNatNetworkName;
  }

  return builtInNetworkNames.includes(Name);
}

export function getIPv4Configs(configs: IPConfig[] = []) {
  return configs.filter((config) =>
    /^([0-9]{1,3}\.){3}[0-9]{1,3}(\/([0-9]|[1-2][0-9]|3[0-2]))?$/.test(
      config.Subnet
    )
  );
}

export function getIPv6Configs(configs: IPConfig[] = []) {
  return configs.filter((config) => !getIPv4Configs(configs).includes(config));
}
