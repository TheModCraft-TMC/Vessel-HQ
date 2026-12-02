import type { DockerNetwork, IPConfig } from './network';

const builtInNetworkNames = ['host', 'bridge', 'none'];

// The default swarm routing-mesh network. Outside swarm mode any user can
// create a local network with this name, so it is only a system network when
// the engine reports it as the ingress network.
const swarmIngressNetworkName = 'ingress';

// The default network of Windows engines. On Linux any user can create a
// network with this name, so it is only a system network with the nat driver.
const windowsNatNetworkName = 'nat';

export function isSystemNetwork({
  Name,
  Driver,
  Ingress,
}: Pick<DockerNetwork, 'Name' | 'Driver' | 'Ingress'>) {
  if (Name === windowsNatNetworkName) {
    return Driver === windowsNatNetworkName;
  }

  if (Name === swarmIngressNetworkName) {
    return Ingress === true;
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
