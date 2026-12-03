type CopyAssetsOptions = {
  platformPath: string;
};

type AssetFile = {
  path: string;
  identifier: string;
};

type AndroidCopyAssetsOptions = CopyAssetsOptions & {
  platformAssetsPath: string;
  shouldUseFontXMLFiles: boolean;
  isResourceFile: boolean;
};

type IOSCopyAssetsOptions = CopyAssetsOptions & {
  pbxprojFilePath: string;
  isFontAsset: boolean;
};

type CopyAssets = (
  assetFiles: AssetFile[],
  options: AndroidCopyAssetsOptions | IOSCopyAssetsOptions,
) => void;

export {AssetFile, CopyAssets, AndroidCopyAssetsOptions, IOSCopyAssetsOptions};
