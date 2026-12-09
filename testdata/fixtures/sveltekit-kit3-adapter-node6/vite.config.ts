import adapter from '@sveltejs/adapter-node';
import { sveltekit } from '@sveltejs/kit/vite';
import { defineConfig } from 'vite';

export default defineConfig({
	plugins: [
		sveltekit({
			// Pinned so two builds of identical source produce identical output
			// (see the sveltekit-kit3 fixture's vite.config.ts for why).
			version: { name: process.env.SOURCE_DATE_EPOCH || 'pokkum-reproducible-build' },
			adapter: adapter()
		})
	]
});
