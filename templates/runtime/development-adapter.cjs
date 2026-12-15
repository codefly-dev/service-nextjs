const fs = require('node:fs');
const path = require('node:path');
const { createRequire } = require('node:module');
const { pathToFileURL } = require('node:url');

module.exports = {
  name: 'codefly-scoped-development',
  async modifyConfig(config, context) {
    if (context.phase !== 'phase-development-server') return config;
    const prior = process.env.CODEFLY_NEXT_DELEGATE_ADAPTER;
    if (prior && prior !== __filename) {
      const resolve = createRequire(path.join(context.projectDir, 'package.json')).resolve;
      const imported = await import(pathToFileURL(resolve(prior)).href);
      const adapter = imported.default ?? imported;
      if (adapter.modifyConfig) config = await adapter.modifyConfig(config, context);
    }
    // Next has already resolved async configs, applied defaults and selected
    // the development subdirectory. Keep the user's root and Next's layout.
    const root = config.distDirRoot ?? config.distDir;
    const scopeRoot = path.join(root, 'codefly', process.env.CODEFLY_NEXT_OUTPUT_SCOPE);
    const scoped = {
      ...config,
      distDirRoot: scopeRoot,
      distDir: path.join(scopeRoot, path.relative(root, config.distDir)),
    };
    const tsconfigPath = scopedTypeScriptConfiguration(config, context.projectDir, process.env.CODEFLY_NEXT_OUTPUT_SCOPE);
    if (tsconfigPath) scoped.typescript = { ...config.typescript, tsconfigPath };
    return scoped;
  },
};

// On every start Next adds its output directory's type globs to the
// application's TypeScript configuration. With a scoped output directory that
// would write this scope's path into a file the application commits. Next
// leaves a configuration that extends another one alone, and resolves path
// aliases against the configuration that declares them, so the scope gets its
// own configuration that only extends the application's. Turbopack does not
// read a configuration inside the output directory, so it sits in the
// dependency directory's tool cache, which no application commits.
function scopedTypeScriptConfiguration(config, projectDir, scope) {
  const application = path.resolve(projectDir, config.typescript?.tsconfigPath || 'tsconfig.json');
  if (!fs.existsSync(application)) return undefined;
  const scoped = path.join(projectDir, 'node_modules', '.cache', 'codefly-next', scope, 'tsconfig.json');
  const reference = path.relative(path.dirname(scoped), application).split(path.sep).join('/');
  const content = JSON.stringify({ extends: reference.startsWith('.') ? reference : `./${reference}` }, null, 2) + '\n';
  // Keep the inode stable when a running server of this scope watches it.
  let installed;
  try {
    installed = fs.readFileSync(scoped, 'utf8');
  } catch {}
  if (installed !== content) {
    fs.mkdirSync(path.dirname(scoped), { recursive: true });
    fs.writeFileSync(scoped, content);
  }
  return path.relative(projectDir, scoped);
}
