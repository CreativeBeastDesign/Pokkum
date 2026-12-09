# `sveltekit-kit3-adapter-node6` fixture

A minimal SvelteKit 3 project on the **released** `@sveltejs/adapter-node`
6.x line. `sveltekit-kit3` pins the release candidate `6.0.0-next.10`, whose
build output has a different shape; this fixture covers the shape every
6.0.x release emits (checked against 6.0.7).

It exists because Pokkum v1.4.0 through v1.5.0 could not build any app on
adapter-node 6.0.x. The handler patch failed with "no recognizable
prerendered or client path pattern" (see `CHANGELOG.md` and
`testdata/adapter-node/README.md`, section `bundled-6.0.7/`).

**Provenance:** hand-assembled on 2026-12-09, not captured from `sv create`.
`package.json`, `vite.config.ts` and the routes were written for this
fixture; `tsconfig.json`, `src/app.html`, `src/app.d.ts`, `.npmrc` and
`.gitignore` are copied from `sveltekit-kit3`. The versions are the ones
the MaKi frontend that hit the bug resolved to.

| package | version |
| --- | --- |
| `@sveltejs/kit` | `3.1.1` |
| `@sveltejs/adapter-node` | `6.0.7` (pulls in `@sveltejs/adapter-server` `0.2.0`) |
| `@sveltejs/vite-plugin-svelte` | `7.3.3` |
| `svelte` | `5.57.2` |
| `vite` | `8.4.2` |
| `typescript` | `6.0.3` |

Routes:

| Route | Rendering | What it checks in an image |
| --- | --- | --- |
| `/` | SSR on each request | the server handler runs |
| `/about` | prerendered (`export const prerender = true`) | served from the `/app/prerendered` layer through `POKKUM_PRERENDERED_DIR` |
| `/favicon.svg`, `/_app/immutable/**` | client assets | served from the `/app/client` layer through `POKKUM_CLIENT_DIR` |

What a build emits (`bun install && bun run build`): `build/handler.js` is
`export * from './server/handler.js'`, which is
`export { t as handler } from "./adapter-node-handler.js"`, and
`build/server/adapter-node-handler.js` resolves both directories as template
literals (`` `${dir}/client${base}` ``, `` `${dir}/prerendered${base}` ``).

## Local setup

`bun.lock` is committed; `node_modules/`, `.svelte-kit/`, `build/` and
`.pokkum/` are gitignored. Run `bun install` here before the real-bun tests
(`TestRealBuild_StrategyLayered_AdapterNode6`,
`TestRuntimeSmoke_LayeredStrategy_AdapterNode6_ServesAssets`); they skip
without it, except where `POKKUM_REQUIRE_RUNTIME_SMOKE=1` turns the skip into
a failure.
