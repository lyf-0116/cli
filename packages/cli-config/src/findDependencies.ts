import path from 'path';
import fs from 'fs';

/**
 * Returns an array of dependencies from project's package.json
 */
export default function findDependencies(root: string): Array<string> {
  let pjson;

  try {
    const content = fs.readFileSync(path.join(root, 'package.json'), 'utf8');
    pjson = JSON.parse(content);
  } catch (e) {
    return [];
  }

  const deps = new Set([
    ...Object.keys(pjson.dependencies || {}),
    ...Object.keys(pjson.peerDependencies || {}),
    ...Object.keys(pjson.devDependencies || {}),
  ]);

  // A stable, scan-independent order is required so that merging plugin
  // configs (commands, platforms, health checks) yields the same result on
  // every machine and every reinstall, regardless of package manager layout.
  return Array.from(deps).sort();
}
