import path from 'path';
import {audioTypes, fontTypes, imageTypes} from '../fileTypes';
import {convertToAndroidResourceName} from './helpers/font/androidFontAssetHelpers';

type Platform = 'android' | 'ios';

const resourceTypes = [...fontTypes, ...imageTypes, ...audioTypes];

function getAssetIdentifier(filePath: string, platform: Platform): string {
  if (platform === 'android') {
    const extension = path.extname(filePath).substring(1);

    if (resourceTypes.includes(extension as (typeof resourceTypes)[number])) {
      return convertToAndroidResourceName(path.basename(filePath));
    }
  }

  return path.basename(filePath);
}

export default getAssetIdentifier;
