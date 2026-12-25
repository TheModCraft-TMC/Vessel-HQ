module.exports = {
  '*.(js|ts){,x}': 'bun run eslint --cache --fix',
  '*.(ts){,x}': () => 'bun run typecheck',
  '*.{js,ts,tsx,css,md,html,json}': 'bun run prettier --log-level warn --write',
  '*.go': () => ['make lint-server', 'make docs-sync-check'],
};
