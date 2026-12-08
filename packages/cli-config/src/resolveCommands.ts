import type {Command} from '@react-native-community/cli-types';
import {logger} from '@react-native-community/cli-tools';

/**
 * Origin of a layer of commands inside the assembled configuration. The
 * numeric value defines the deterministic precedence: a command coming from a
 * layer with a higher rank always wins over a command with the same name from
 * a lower rank, regardless of the dependency scan order.
 */
export enum CommandSourceRank {
  // Commands bundled with the CLI itself.
  BuiltIn = 0,
  // Commands contributed by installed plugin dependencies.
  Dependency = 1,
  // Commands declared in the project's own `react-native.config.js`.
  Project = 2,
}

export type CommandLayer<T extends boolean = boolean> = {
  commands: Command<T>[];
  rank: CommandSourceRank;
  /**
   * Stable identifier of the layer's origin: either the name of the plugin
   * package, or one of the well-known labels for built-in/project layers.
   */
  source: string;
};

export const BUILT_IN_COMMAND_SOURCE = '<built-in>';
export const PROJECT_COMMAND_SOURCE = '<project>';

/**
 * Commander identifies a command by the first whitespace-separated token of
 * its name (arguments such as `<name>` are not part of the identity). Two
 * commands sharing that token are the same command as far as registration is
 * concerned and must be reduced to a single entry, otherwise the underlying
 * library throws on duplicate registration.
 */
export const getCommandKey = (commandName: string): string =>
  commandName.split(/\s+/)[0];

/**
 * Reduces command layers into a single, deterministic array.
 *
 * Ownership of a duplicated name is decided by:
 * 1. the layer rank (project > dependency > built-in);
 * 2. for equal ranks, the lexicographically greatest source name.
 *
 * Using the source name as a tie-breaker makes the result independent of the
 * order in which packages are scanned or installed. Within one layer, later
 * entries still override earlier ones, so a single plugin shipping two
 * commands with the same name keeps its last definition.
 *
 * The relative order of distinct commands is the order of their first
 * appearance across the provided layers. Layers are processed in a fixed
 * order, therefore adding one more plugin can never flip the order of the
 * commands contributed by previously installed plugins.
 */
export default function resolveCommands<T extends boolean>(
  layers: CommandLayer<T>[],
): Command<T>[] {
  const orderedLayers = [...layers].sort((left, right) => {
    if (left.rank !== right.rank) {
      return left.rank - right.rank;
    }
    if (left.source !== right.source) {
      return left.source < right.source ? -1 : 1;
    }
    return 0;
  });

  const winners = new Map<string, Command<T>>();
  const order: string[] = [];
  const contenders = new Map<string, string[]>();
  const winnerSource = new Map<string, string>();

  orderedLayers.forEach(({commands, source}) => {
    commands.forEach((command) => {
      const key = getCommandKey(command.name);
      const contenderList = contenders.get(key);

      if (!contenderList) {
        contenders.set(key, [source]);
      } else if (!contenderList.includes(source)) {
        contenderList.push(source);
      }

      if (!winners.has(key)) {
        order.push(key);
      }
      winners.set(key, command);
      winnerSource.set(key, source);
    });
  });

  contenders.forEach((sources, key) => {
    if (sources.length < 2) {
      return;
    }
    const winner = winners.get(key) as Command<T>;
    logger.warn(
      `Command '${key}' is registered by more than one source ` +
        `(${sources.join(', ')}). Using the definition from the highest ` +
        `precedence source '${winnerSource.get(key)}'. Registered command: '${
          winner.name
        }'.`,
    );
  });

  return order.map((key) => winners.get(key) as Command<T>);
}
