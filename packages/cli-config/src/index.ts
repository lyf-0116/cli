import config from './commands/config';

export {default} from './loadConfig';
export {loadConfigAsync} from './loadConfig';
export {default as resolveCommands} from './resolveCommands';
export {
  CommandSourceRank,
  BUILT_IN_COMMAND_SOURCE,
  PROJECT_COMMAND_SOURCE,
  getCommandKey,
} from './resolveCommands';
export type {CommandLayer} from './resolveCommands';

export const commands = [config];
