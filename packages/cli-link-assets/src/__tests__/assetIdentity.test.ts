import type {Config as CLIConfig} from '@react-native-community/cli-types';
import {logger} from '@react-native-community/cli-tools';
import type FS from 'fs';
import type Path from 'path';
import {PartialDeep} from 'type-fest';
import xcode from 'xcode';
import {cleanup, getTempDirectory, writeFiles} from '../../../../jest/helpers';
import {baseProjectKotlin, fixtureFilePaths} from '../__fixtures__/projects';
import {linkAssets} from '../linkAssets';
import getGroup from '../tools/helpers/xcode/getGroup';
import getManifest, {ManifestFile} from '../tools/manifest';
import '../xcode.d.ts';

const fs = jest.requireActual<typeof FS>('fs');
const path = jest.requireActual<typeof Path>('path');

const DIR = getTempDirectory('asset-identity-project');

const config: PartialDeep<CLIConfig> = {
  root: DIR,
  assets: ['./assets/shared'],
  project: {
    android: {
      sourceDir: `${DIR}/android`,
      appName: 'app',
      assets: ['./assets/android'],
    },
    ios: {
      sourceDir: `${DIR}/ios`,
      assets: ['./assets/ios'],
    },
  },
};

const readManifest = (platform: 'android' | 'ios') =>
  JSON.parse(
    fs.readFileSync(
      path.resolve(DIR, platform, 'link-assets-manifest.json'),
      'utf8',
    ),
  ) as ManifestFile;

const getIOSResources = () => {
  const project = xcode
    .project(path.resolve(DIR, fixtureFilePaths.projectPbxproj))
    .parseSync();
  return getGroup(project, 'Resources');
};

describe('asset identity', () => {
  beforeEach(() => {
    cleanup(DIR);
    jest.clearAllMocks();
  });

  afterEach(() => cleanup(DIR));

  it('deduplicates colliding Android resources but keeps both iOS resources', async () => {
    writeFiles(DIR, baseProjectKotlin);
    writeFiles(DIR, {
      'assets/shared/A-B.png': Buffer.from('hyphen'),
      'assets/shared/A_B.png': Buffer.from('underscore'),
    });

    await linkAssets([], config as CLIConfig);

    const androidManifest = readManifest('android')!;
    const androidCollisionEntries = androidManifest.data.filter(
      ({identifier}) => identifier === 'a_b.png' || identifier === 'A-B.png',
    );
    expect(androidCollisionEntries).toHaveLength(1);
    expect(
      fs.readdirSync(path.resolve(DIR, 'android/app/src/main/res/drawable')),
    ).toContain('a_b.png');

    const iosManifest = readManifest('ios')!;
    expect(iosManifest.data.map(({identifier}) => identifier)).toEqual(
      expect.arrayContaining(['A-B.png', 'A_B.png']),
    );

    const resources = getIOSResources();
    expect(resources?.children.length).toBe(11);
    expect(
      resources?.children.some((r) => r.comment === 'A-B.png'),
    ).toBeTruthy();
    expect(
      resources?.children.some((r) => r.comment === 'A_B.png'),
    ).toBeTruthy();
  });

  it('overwrites changed content without cleaning the old asset', async () => {
    writeFiles(DIR, baseProjectKotlin);
    writeFiles(DIR, {
      'assets/shared/changeable.png': Buffer.from('before'),
    });

    await linkAssets([], config as CLIConfig);
    jest.clearAllMocks();

    writeFiles(DIR, {
      'assets/shared/changeable.png': Buffer.from('after'),
    });
    await linkAssets([], config as CLIConfig);

    expect(
      fs.readFileSync(
        path.resolve(DIR, 'android/app/src/main/res/drawable/changeable.png'),
        'utf8',
      ),
    ).toBe('after');
    expect(
      readManifest('android')!.data.find(
        ({identifier}) => identifier === 'changeable.png',
      )?.sha1,
    ).not.toBe('before');
    expect(
      (logger.info as jest.Mock).mock.calls.some(([message]) =>
        String(message).includes(
          'Cleaning previously linked png assets from Android project',
        ),
      ),
    ).toBe(false);
  });

  it('moves a renamed asset through both cleanup and linking', async () => {
    writeFiles(DIR, baseProjectKotlin);
    writeFiles(DIR, {
      'assets/shared/original.png': Buffer.from('content'),
    });

    await linkAssets([], config as CLIConfig);

    fs.renameSync(
      path.resolve(DIR, 'assets/shared/original.png'),
      path.resolve(DIR, 'assets/shared/renamed.png'),
    );
    await linkAssets([], config as CLIConfig);

    expect(() =>
      fs.readFileSync(
        path.resolve(DIR, 'android/app/src/main/res/drawable/original.png'),
        'utf8',
      ),
    ).toThrow();
    expect(
      fs.readFileSync(
        path.resolve(DIR, 'android/app/src/main/res/drawable/renamed.png'),
        'utf8',
      ),
    ).toBe('content');
    expect(
      readManifest('android')!.data.some(
        ({identifier}) => identifier === 'original.png',
      ),
    ).toBe(false);
    expect(
      readManifest('android')!.data.some(
        ({identifier}) => identifier === 'renamed.png',
      ),
    ).toBe(true);
  });

  it('migrates manifests that only contain source paths', async () => {
    writeFiles(DIR, baseProjectKotlin);
    writeFiles(DIR, {
      'assets/shared/changeable.png': Buffer.from('content'),
      'android/link-assets-manifest.json': JSON.stringify(
        {
          migIndex: 2,
          data: [
            {
              path: 'assets/shared/changeable.png',
              sha1: 'some-sha1',
            },
          ],
        },
        undefined,
        2,
      ),
      'ios/link-assets-manifest.json': JSON.stringify(
        {
          migIndex: 2,
          data: [
            {
              path: 'assets/shared/changeable.png',
              sha1: 'some-sha1',
            },
          ],
        },
        undefined,
        2,
      ),
    });

    const manifest = getManifest(path.resolve(DIR, 'android'), 'android');
    const firstRead = manifest.read();
    expect(firstRead).toEqual(manifest.read());
    expect(
      firstRead.find(({identifier}) => identifier === 'changeable.png'),
    ).toBeDefined();

    await linkAssets([], config as CLIConfig);

    expect(
      readManifest('android')!.data.find(
        ({identifier}) => identifier === 'changeable.png',
      ),
    ).toBeDefined();
    expect(
      readManifest('ios')!.data.find(
        ({identifier}) => identifier === 'changeable.png',
      ),
    ).toBeDefined();
  });
});
