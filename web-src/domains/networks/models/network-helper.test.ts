import { describe, expect, it } from 'vitest';

import { isSystemNetwork } from './network-helper';

describe('isSystemNetwork', () => {
  it.each([
    ['bridge', 'bridge'],
    ['host', 'host'],
    ['none', 'null'],
  ])('treats the built-in %s network as a system network', (Name, Driver) => {
    expect(isSystemNetwork({ Name, Driver })).toBe(true);
  });

  it('treats the Windows nat network as a system network', () => {
    expect(isSystemNetwork({ Name: 'nat', Driver: 'nat' })).toBe(true);
  });

  it('does not treat a user-made nat network on Linux as a system network', () => {
    expect(isSystemNetwork({ Name: 'nat', Driver: 'bridge' })).toBe(false);
  });

  it('treats the swarm ingress network as a system network', () => {
    expect(
      isSystemNetwork({ Name: 'ingress', Driver: 'overlay', Ingress: true })
    ).toBe(true);
  });

  it('does not treat a user-made local ingress network as a system network', () => {
    expect(isSystemNetwork({ Name: 'ingress', Driver: 'bridge' })).toBe(false);
    expect(
      isSystemNetwork({ Name: 'ingress', Driver: 'overlay', Ingress: false })
    ).toBe(false);
  });

  it('does not treat a user-made network as a system network', () => {
    expect(isSystemNetwork({ Name: 'mynet', Driver: 'nat' })).toBe(false);
  });
});
