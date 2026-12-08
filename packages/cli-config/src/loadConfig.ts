import path from 'path';
import {
  UserDependencyConfig,
  ProjectConfig,
  DependencyConfig,
  UserConfig,
  Config,
} from '@react-native-community/cli-types';
import {
  findProjectRoot,
  version,
  resolveNodeModuleDir,
  UnknownProjectError,
  logger,
} from '@react-native-community/cli-tools';
import findDependencies from './findDependencies';
import resolveReactNativePath from './resolveReactNativePath';
import {
  readConfigFromDisk,
  readConfigFromDiskAsync,
  readDependencyConfigFromDisk,
  readDependencyConfigFromDiskAsync,
} from './readConfigFromDisk';
import assign from './assign';
import merge from './merge';
import resolveCommands, {
  CommandLayer,
  CommandSourceRank,
  PROJECT_COMMAND_SOURCE,
} from './resolveCommands';

const BUILT_IN_PLATFORM_SOURCE = '<built-in>';

function getDependencyConfig(
  root: string,
  dependencyName: string,
  finalConfig: Config,
  config: UserDependencyConfig,
  userConfig: UserConfig,
): DependencyConfig {
  return merge(
    {
      root,
      name: dependencyName,
      platforms: Object.keys(finalConfig.platforms).reduce(
        (dependency, platform) => {
          const platformConfig = finalConfig.platforms[platform];
          dependency[platform] =
            // Linking platforms is not supported
            Object.keys(config.platforms).length > 0 || !platformConfig
              ? null
              : platformConfig.dependencyConfig(
                  root,
                  config.dependency.platforms?.[platform],
                );
          return dependency;
        },
        {} as Config['platforms'],
      ),
    },
    userConfig.dependencies[dependencyName] || {},
  ) as DependencyConfig;
}

// Try our best to figure out what version of React Native we're running. This is
// currently being used to get our deeplinks working, so it's only worried with
// the major and minor version.
function getReactNativeVersion(reactNativePath: string) {
  try {
    let semver = version.current(reactNativePath);
    if (semver) {
      // Retain only these version, since they correspond with our documentation.
      return `${semver.major}.${semver.minor}`;
    }
  } catch (e) {
    // If we don't seem to be in a well formed project, give up quietly.
    if (!(e instanceof UnknownProjectError)) {
      throw e;
    }
  }
  return 'unknown';
}

/**
 * `react-native` provides the platforms that dependencies are linked into, so
 * it is never linked as a dependency itself.
 */
const isLinkableDependency = (dependencyName: string) =>
  dependencyName !== 'react-native';

/**
 * Returns the platforms contributed by a dependency, honoring the
 * `selectedPlatform` filter the same way the final config does.
 */
const selectIncomingPlatforms = (
  platforms: Config['platforms'],
  selectedPlatform: string | undefined,
): Config['platforms'] => {
  if (!selectedPlatform) {
    return platforms;
  }
  return (
    platforms[selectedPlatform]
      ? {[selectedPlatform]: platforms[selectedPlatform]}
      : {}
  ) as Config['platforms'];
};

/**
 * Merges a dependency's platform object into the accumulated one. Platforms
 * are keyed objects, so each key is overwritten independently; when two
 * sources claim the same platform name the collision is reported instead of
 * silently dropping one of the definitions. The winner is still
 * deterministic because dependencies are processed in a sorted order.
 */
function mergePlatforms(
  current: Config['platforms'],
  incoming: Config['platforms'],
  source: string,
  platformSources: Map<string, PlatformRegistration>,
): Config['platforms'] {
  const merged = {...current} as Config['platforms'];

  Object.keys(incoming).forEach((platformName) => {
    merged[platformName] = incoming[platformName];

    const registration = platformSources.get(platformName);
    if (registration) {
      if (!registration.sources.includes(source)) {
        registration.sources.push(source);
      }
      if (incoming[platformName] != null) {
        registration.winner = source;
      }
    } else {
      platformSources.set(platformName, {sources: [source], winner: source});
    }
  });

  return merged;
}

/**
 * The project's own `react-native.config.js` may also contribute platforms.
 */
function recordUserPlatforms(
  platforms: Config['platforms'],
  platformSources: Map<string, PlatformRegistration>,
): void {
  Object.keys(platforms).forEach((platformName) => {
    platformSources.set(platformName, {
      sources: [PROJECT_COMMAND_SOURCE],
      winner: PROJECT_COMMAND_SOURCE,
    });
  });
}

type PlatformRegistration = {
  sources: string[];
  winner: string;
};

function reportPlatformCollisions(
  platformSources: Map<string, PlatformRegistration>,
): void {
  platformSources.forEach(({sources, winner}, platformName) => {
    if (sources.length < 2) {
      return;
    }
    logger.warn(
      `Platform '${platformName}' is registered by more than one source ` +
        `(${sources.join(', ')}). Using the definition from '${winner}'.`,
    );
  });
}

type AssemblyState = {
  config: Config;
  commandLayers: CommandLayer[];
  platformSources: Map<string, PlatformRegistration>;
};

/**
 * Returns the built-in platforms to seed the config with, honoring the
 * `selectedPlatform` filter the same way dependency platforms are filtered. The
 * project's own and dependencies' platforms are layered on top of these.
 */
const getBasePlatforms = (
  platforms: Config['platforms'] | undefined,
  selectedPlatform: string | undefined,
): {[platform: string]: Config['platforms'][string]} => {
  if (!platforms) {
    return {};
  }
  if (selectedPlatform != null) {
    return platforms[selectedPlatform]
      ? {[selectedPlatform]: platforms[selectedPlatform]}
      : {};
  }
  return platforms;
};

type ConfigHolder = {current: Config};

function createInitialState(
  projectRoot: string,
  selectedPlatform: string | undefined,
  platforms: Config['platforms'] | undefined,
  userConfig: UserConfig,
): {state: AssemblyState; holder: ConfigHolder} {
  let lazyProject: ProjectConfig;
  // The reducer replaces the accumulated config object on every dependency,
  // while the lazy getters defined below have to read whatever the current
  // accumulated object is. A mutable holder bridges both.
  const holder: ConfigHolder = {} as ConfigHolder;

  const initialConfig: Config = {
    root: projectRoot,
    get reactNativePath() {
      return userConfig.reactNativePath
        ? path.resolve(projectRoot, userConfig.reactNativePath)
        : resolveReactNativePath(projectRoot);
    },
    get reactNativeVersion() {
      return getReactNativeVersion(holder.current.reactNativePath);
    },
    dependencies: userConfig.dependencies,
    commands: userConfig.commands,
    healthChecks: userConfig.healthChecks || [],
    platforms: {
      ...getBasePlatforms(platforms, selectedPlatform),
      ...userConfig.platforms,
    },
    assets: userConfig.assets,
    get project() {
      if (lazyProject) {
        return lazyProject;
      }

      lazyProject = {};
      for (const platform in holder.current.platforms) {
        const platformConfig = holder.current.platforms[platform];
        if (platformConfig) {
          lazyProject[platform] = platformConfig.projectConfig(
            projectRoot,
            userConfig.project[platform] || {},
          );
        }
      }

      return lazyProject;
    },
  };

  holder.current = initialConfig;
  const platformSources = new Map<string, PlatformRegistration>(
    Object.keys(initialConfig.platforms).map((platformName) => [
      platformName,
      {
        sources: [BUILT_IN_PLATFORM_SOURCE],
        winner: BUILT_IN_PLATFORM_SOURCE,
      },
    ]),
  );
  recordUserPlatforms(userConfig.platforms, platformSources);

  const state: AssemblyState = {
    config: initialConfig,
    commandLayers: [],
    platformSources,
  };

  return {state, holder};
}

/**
 * Sorted union of explicitly configured and package.json-declared
 * dependencies. Sorting removes the only source of scan-order nondeterminism.
 */
function getDependencyNames(
  projectRoot: string,
  userConfig: UserConfig,
): string[] {
  return Array.from(
    new Set([
      ...Object.keys(userConfig.dependencies),
      ...findDependencies(projectRoot),
    ]),
  ).sort();
}

function assembleDependency(
  state: AssemblyState,
  holder: ConfigHolder,
  dependencyName: string,
  dependencyConfig: UserDependencyConfig,
  dependencyRoot: string,
  userConfig: UserConfig,
  selectedPlatform: string | undefined,
): AssemblyState {
  const {config: acc, commandLayers, platformSources} = state;

  if (dependencyConfig.commands.length > 0) {
    commandLayers.push({
      commands: dependencyConfig.commands,
      rank: CommandSourceRank.Dependency,
      source: dependencyName,
    });
  }

  const incomingPlatforms = selectIncomingPlatforms(
    dependencyConfig.platforms,
    selectedPlatform,
  );

  const nextConfig = assign({}, acc, {
    dependencies: isLinkableDependency(dependencyName)
      ? assign({}, acc.dependencies, {
          get [dependencyName](): DependencyConfig {
            return getDependencyConfig(
              dependencyRoot,
              dependencyName,
              holder.current,
              dependencyConfig,
              userConfig,
            );
          },
        })
      : acc.dependencies,
    commands: acc.commands,
    platforms: mergePlatforms(
      acc.platforms,
      incomingPlatforms,
      dependencyName,
      platformSources,
    ),
    healthChecks: [...acc.healthChecks, ...dependencyConfig.healthChecks],
  }) as Config;

  return {
    config: nextConfig,
    commandLayers,
    platformSources,
  };
}

function resolveFinalCommands(state: AssemblyState, userConfig: UserConfig) {
  const projectLayer: CommandLayer[] =
    userConfig.commands.length > 0
      ? [
          {
            commands: userConfig.commands,
            rank: CommandSourceRank.Project,
            source: PROJECT_COMMAND_SOURCE,
          },
        ]
      : [];

  return resolveCommands([...state.commandLayers, ...projectLayer]);
}

/**
 * Loads CLI configuration
 */
export default function loadConfig({
  projectRoot = findProjectRoot(),
  selectedPlatform,
  platforms,
}: {
  projectRoot?: string;
  selectedPlatform?: string;
  platforms?: Config['platforms'];
}): Config {
  const userConfig = readConfigFromDisk(projectRoot);
  const {state: initialState, holder} = createInitialState(
    projectRoot,
    selectedPlatform,
    platforms,
    userConfig,
  );

  const state = getDependencyNames(projectRoot, userConfig).reduce(
    (acc, dependencyName) => {
      const localDependencyRoot =
        userConfig.dependencies[dependencyName] &&
        userConfig.dependencies[dependencyName].root;
      try {
        const root =
          localDependencyRoot ||
          resolveNodeModuleDir(projectRoot, dependencyName);
        const dependencyConfig = readDependencyConfigFromDisk(
          root,
          dependencyName,
        );

        return assembleDependency(
          acc,
          holder,
          dependencyName,
          dependencyConfig,
          root,
          userConfig,
          selectedPlatform,
        );
      } catch {
        return acc;
      }
    },
    initialState,
  );

  holder.current = state.config;
  reportPlatformCollisions(state.platformSources);
  holder.current.commands = resolveFinalCommands(
    state,
    userConfig,
  ) as Config['commands'];

  return holder.current;
}

/**
 * Load CLI configuration asynchronously, which supports reading ESM modules.
 */
export async function loadConfigAsync({
  projectRoot = findProjectRoot(),
  selectedPlatform,
  platforms,
}: {
  projectRoot?: string;
  selectedPlatform?: string;
  platforms?: Config['platforms'];
}): Promise<Config> {
  const userConfig = await readConfigFromDiskAsync(projectRoot);
  const {state: initialState, holder} = createInitialState(
    projectRoot,
    selectedPlatform,
    platforms,
    userConfig,
  );

  const state = await getDependencyNames(projectRoot, userConfig).reduce(
    async (accPromise: Promise<AssemblyState>, dependencyName) => {
      const acc = await accPromise;
      const localDependencyRoot =
        userConfig.dependencies[dependencyName] &&
        userConfig.dependencies[dependencyName].root;
      try {
        const root =
          localDependencyRoot ||
          resolveNodeModuleDir(projectRoot, dependencyName);
        const dependencyConfig = await readDependencyConfigFromDiskAsync(
          root,
          dependencyName,
        );

        return assembleDependency(
          acc,
          holder,
          dependencyName,
          dependencyConfig,
          root,
          userConfig,
          selectedPlatform,
        );
      } catch {
        return acc;
      }
    },
    Promise.resolve(initialState),
  );

  holder.current = state.config;
  reportPlatformCollisions(state.platformSources);
  holder.current.commands = resolveFinalCommands(
    state,
    userConfig,
  ) as Config['commands'];

  return holder.current;
}
