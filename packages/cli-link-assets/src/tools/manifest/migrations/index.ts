import {AssetPathAndSHA1} from '..';
import {Platform} from '../../linkPlatform';
import migration0 from './migration0';
import migration1 from './migration1';
import migration2 from './migration2';
import migration3 from './migration3';

type MigrationFn = (
  assets: string[] | AssetPathAndSHA1[],
  _platform: Platform,
) => AssetPathAndSHA1[];

const migrations: MigrationFn[] = [
  migration0,
  migration1,
  migration2,
  migration3,
];

export default migrations;
export type {MigrationFn};
