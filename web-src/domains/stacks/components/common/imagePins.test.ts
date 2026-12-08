import {
  editedPinnedServices,
  pinNotice,
  stackFileServiceImages,
} from './imagePins';

const digest = `sha256:${'a'.repeat(64)}`;
const pins = {
  web: {
    image: `nginx:1.27@${digest}`,
    digest,
    pinnedAt: 1,
    pinnedBy: 'admin',
  },
};

describe('imagePins', () => {
  it('reads the image of each service', () => {
    expect(
      stackFileServiceImages(
        'services:\n  web:\n    image: nginx:1.27\n  build:\n    build: .\n'
      )
    ).toEqual({ web: 'nginx:1.27', build: '' });
    expect(stackFileServiceImages('services: [')).toBeUndefined();
    expect(stackFileServiceImages('version: "3"\n')).toBeUndefined();
  });

  it('finds pinned services whose image an edit changes', () => {
    const before =
      'services:\n  web:\n    image: nginx:1.27\n  db:\n    image: postgres:16\n';

    expect(editedPinnedServices(pins, before, before)).toEqual([]);
    expect(
      editedPinnedServices(
        pins,
        before,
        before.replace('postgres:16', 'postgres:17')
      )
    ).toEqual([]);
    expect(
      editedPinnedServices(
        pins,
        before,
        before.replace('nginx:1.27', 'nginx:1.28')
      )
    ).toEqual(['web']);
    expect(editedPinnedServices(undefined, before, 'x')).toEqual([]);
  });

  it('explains the pin', () => {
    expect(pinNotice('web', pins.web)).toBe(
      'web is pinned to aaaaaaaaaaaa; unpin it to apply image changes'
    );
  });
});
