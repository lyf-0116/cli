import resolveCommands, {
  CommandLayer,
  CommandSourceRank,
  BUILT_IN_COMMAND_SOURCE,
  PROJECT_COMMAND_SOURCE,
  getCommandKey,
} from '../resolveCommands';
import {logger} from '@react-native-community/cli-tools';

const makeCommand = (name: string, extra: Record<string, unknown> = {}) => ({
  name,
  func: jest.fn(),
  ...extra,
});

const dependencyLayer = (source: string, names: string[]): CommandLayer => ({
  source,
  rank: CommandSourceRank.Dependency,
  commands: names.map((name) => makeCommand(name)),
});

beforeEach(() => {
  jest.clearAllMocks();
});

describe('getCommandKey', () => {
  test('uses the first whitespace-separated token as identity', () => {
    expect(getCommandKey('run <name>')).toBe('run');
    expect(getCommandKey('run [name] --flag')).toBe('run');
    expect(getCommandKey('start')).toBe('start');
  });
});

describe('resolveCommands', () => {
  test('keeps every distinct command in first-seen order', () => {
    const resolved = resolveCommands([
      dependencyLayer('plugin-a', ['alpha', 'gamma']),
      dependencyLayer('plugin-b', ['beta']),
    ]);

    expect(resolved.map((command) => command.name)).toEqual([
      'alpha',
      'gamma',
      'beta',
    ]);
  });

  test('ownership of a duplicated dependency command is independent of layer order', () => {
    const layers: CommandLayer[] = [
      {
        source: 'plugin-a',
        rank: CommandSourceRank.Dependency,
        commands: [makeCommand('shared', {description: 'from plugin-a'})],
      },
      {
        source: 'plugin-b',
        rank: CommandSourceRank.Dependency,
        commands: [makeCommand('shared', {description: 'from plugin-b'})],
      },
    ];

    const forward = resolveCommands(layers);
    const reversed = resolveCommands([...layers].reverse());

    expect(forward).toHaveLength(1);
    expect(reversed).toHaveLength(1);
    expect(forward[0].description).toBe('from plugin-b');
    expect(reversed[0].description).toBe('from plugin-b');
    expect(forward[0]).toBe(reversed[0]);
  });

  test('project commands override dependency and built-in commands', () => {
    const resolved = resolveCommands([
      {
        source: BUILT_IN_COMMAND_SOURCE,
        rank: CommandSourceRank.BuiltIn,
        commands: [makeCommand('shared', {description: 'built-in'})],
      },
      dependencyLayer('plugin-a', ['shared']),
      {
        source: PROJECT_COMMAND_SOURCE,
        rank: CommandSourceRank.Project,
        commands: [
          makeCommand('shared', {
            description: 'project',
            options: [{name: '--project-only'}],
          }),
        ],
      },
    ]);

    expect(resolved).toHaveLength(1);
    expect(resolved[0].description).toBe('project');
    expect(resolved[0].options).toEqual([{name: '--project-only'}]);
  });

  test('dependency commands override built-in commands', () => {
    const resolved = resolveCommands([
      {
        source: BUILT_IN_COMMAND_SOURCE,
        rank: CommandSourceRank.BuiltIn,
        commands: [makeCommand('shared', {description: 'built-in'})],
      },
      dependencyLayer('plugin-a', ['shared']),
    ]);

    expect(resolved[0].description).toBeUndefined();
  });

  test('collapses commands that only differ by their arguments', () => {
    const resolved = resolveCommands([
      dependencyLayer('plugin-a', ['run <name>']),
      dependencyLayer('plugin-b', ['run [name]']),
    ]);

    expect(resolved.map((command) => command.name)).toEqual(['run [name]']);
    expect(getCommandKey(resolved[0].name)).toBe('run');
  });

  test('adding another plugin never flips the order of existing commands', () => {
    const baseLayers = [
      dependencyLayer('plugin-a', ['alpha']),
      dependencyLayer('plugin-b', ['beta']),
      dependencyLayer('plugin-c', ['gamma']),
    ];

    const baseline = resolveCommands(baseLayers).map((command) => command.name);

    const withExtra = resolveCommands([
      ...baseLayers,
      dependencyLayer('plugin-d', ['delta']),
    ]).map((command) => command.name);

    expect(withExtra.slice(0, baseline.length)).toEqual(baseline);
    expect(withExtra).toContain('delta');
  });

  test('produces identical results across twenty shuffled layer orderings', () => {
    const layers: CommandLayer[] = [
      dependencyLayer('plugin-a', ['shared', 'alpha']),
      dependencyLayer('plugin-b', ['shared', 'beta']),
      dependencyLayer('plugin-c', ['gamma']),
      dependencyLayer('plugin-d', ['delta', 'alpha']),
      dependencyLayer('plugin-e', ['epsilon']),
    ];

    const reference = resolveCommands(layers);

    for (let attempt = 0; attempt < 20; attempt += 1) {
      const shuffled = [...layers];
      for (let index = shuffled.length - 1; index > 0; index -= 1) {
        const swapIndex = Math.floor(Math.random() * (index + 1));
        [shuffled[index], shuffled[swapIndex]] = [
          shuffled[swapIndex],
          shuffled[index],
        ];
      }

      const resolved = resolveCommands(shuffled);
      expect(resolved.map((command) => command.name)).toEqual(
        reference.map((command) => command.name),
      );
      expect(resolved.map((command) => command.func)).toEqual(
        reference.map((command) => command.func),
      );
    }
  });

  test('logs every source involved in a collision and the winning source', () => {
    resolveCommands([
      dependencyLayer('plugin-a', ['shared']),
      dependencyLayer('plugin-b', ['shared']),
      dependencyLayer('plugin-c', ['shared']),
    ]);

    expect(logger.warn).toHaveBeenCalledTimes(1);
    const message = (logger.warn as jest.Mock).mock.calls[0][0] as string;
    expect(message).toContain("Command 'shared'");
    expect(message).toContain('plugin-a, plugin-b, plugin-c');
    expect(message).toContain("'plugin-c'");
  });

  test('does not warn when a name is contributed by a single source', () => {
    resolveCommands([
      dependencyLayer('plugin-a', ['alpha', 'beta']),
      dependencyLayer('plugin-b', ['gamma']),
    ]);

    expect(logger.warn).not.toHaveBeenCalled();
  });
});
