type CleanAssetsOptions = {
  platformPath: string;
};

type AssetFile = {
  path: string;
  identifier: string;
};

type AndroidCleanAssetsOptions = CleanAssetsOptions & {
  platformAssetsPath: string;
  shouldUseFontXMLFiles: boolean;
  isResourceFile: boolean;
};

type IOSCleanAssetsOptions = CleanAssetsOptions & {
  pbxprojFilePath: string;
  isFontAsset: boolean;
};

type CleanAssets = (
  assetFiles: AssetFile[],
  options: AndroidCleanAssetsOptions | IOSCleanAssetsOptions,
) => void;

export {
  AssetFile,
  CleanAssets,
  AndroidCleanAssetsOptions,
  IOSCleanAssetsOptions,
};
