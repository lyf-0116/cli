import {MigrationFn} from '.';
import {AssetPathAndSHA1} from '..';
import getAssetIdentifier from '../../assetIdentifier';
import {Platform} from '../../linkPlatform';

const migration3: MigrationFn = (
  assets: string[] | AssetPathAndSHA1[],
  platform: Platform,
): AssetPathAndSHA1[] => {
  return (assets as AssetPathAndSHA1[]).map((asset) => ({
    ...asset,
    identifier: asset.identifier ?? getAssetIdentifier(asset.path, platform),
  }));
};

export default migration3;
