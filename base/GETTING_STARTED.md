# Getting Started

## Development

```bash
codefly run service
codefly endpoint <module>/<service> --type http
```

`codefly run service` starts the application with its dependencies and its
injected environment. The port is derived by Codefly, not fixed, so the second
command prints the address the app is serving on.

To install the dependencies by hand:

```bash
cd code
npm ci
```

`npm ci` installs exactly what `package-lock.json` records, which is what CI and
the production container build install too. The framework version comes from
this application, not from the agent release: `package.json` declares it and the
lockfile pins it. Commit both whenever either changes.

## Testing

```bash
npm test
```

## Structure

```
code/
├── src/
│   ├── app/           # App Router pages and layouts
│   ├── lib/           # Shared utilities, hooks, transforms
│   ├── stores/        # Zustand stores
│   └── test/          # Test setup and MSW mocks
├── packages/          # Additive application-owned npm workspaces
├── next.config.ts
├── tsconfig.json
└── package.json
```

## Application packages

The generated application supports npm workspaces below `code/packages/*`.
Packages are application-owned and must be imported through an explicit
composition root. The generic Next.js agent intentionally provides no package
scanner, self-registration mechanism, product contract, or deployment URL.

When adding a package, declare its exact dependency in `code/package.json`,
regenerate `code/package-lock.json`, and run lint, typecheck, tests, and a
production build. SaaS applications should consume the public SDK owned by the
SaaS Starter instead of creating a second contract in this template.

With Codefly's explicit local source root and branch, a native run builds npm
dependencies from those checkouts in a private copy of this service. After
editing the application or a dependency, destroy the run and start a new one.
Destroying the run removes the copy. Nix and container runs require
the normal published install.
