// How Excalidraw (@excalidraw/excalidraw) is built into the interface. The published package is used as it is, but for
// what is done to it here as it is built. Each change names the text of the package it changes, and the build fails
// when that is not there any more: look at it again when the package is moved to another version.
//
//   - Its fonts are served from the Drive, in a folder named by the package's version, and never asked of another host,
//     as it does when it does not get them. Those for Chinese, Japanese and Korean (Xiaolai) are left out: they are 12 of
//     its 13 MB, and such a text is shown in the browser's own font. So is Liberation Sans, which Excalidraw offers
//     nobody, and which does not say its licence.
//   - Its Hungarian is less than its own threshold for a language, and is completed in src/i18n/excalidraw-hu.ts. The
//     other languages are left out: the Drive speaks two.
//   - Diagrams from Mermaid, a megabyte and more of other packages, are left out (src/drawings/no-mermaid.ts).
//   - An exported SVG gets its fonts whole (src/drawings/whole-fonts.ts), with no worker to cut them down in.
import { cpSync, createReadStream, existsSync, readdirSync, readFileSync } from "node:fs";
import type { Plugin } from "vite";

const folder = `${import.meta.dirname}/node_modules/@excalidraw/excalidraw`;
const version: string = JSON.parse(readFileSync(`${folder}/package.json`, "utf8")).version;
const without = ["Xiaolai", "Liberation"];
/** Where its fonts are, below the page. */
const assets = `assets/excalidraw-${version}`;

const changes: { file: RegExp; from: RegExp; to: string }[] = [
	{ file: /chunk-\w+\.js$/, from: /return (\w+)\.push\(new URL\(\w+,\w+\.ASSETS_FALLBACK_URL\)\),\1\}/g, to: "return $1}" },
	{ file: /chunk-\w+\.js$/, from: /"\.\/fonts\/(?:Xiaolai|Liberation)\/[^"]+"/g, to: '"local:"' },
	{ file: /chunk-\w+\.js$/, from: /typeof Worker<"u"/g, to: "!1" },
	{ file: /chunk-\w+\.js$/, from: /"hu-HU":\d+/g, to: '"hu-HU":100' },
	{
		file: /index\.js$/,
		from: /"\.\/locales\/hu-HU\.json":\(\)=>(import\("[^"]+"\))/g,
		to: `"./hu-HU":()=>Promise.all([$1,import("${import.meta.dirname}/src/i18n/excalidraw-hu.ts")]).then(([theirs,ours])=>ours.complete(theirs))`,
	},
	{ file: /index\.js$/, from: /"\.\/locales\/(?!en\.json)[\w-]+\.json":\(\)=>import\("[^"]+"\),?/g, to: "" },
	{ file: /index\.js$/, from: /"\.\/hu-HU":/g, to: '"./locales/hu-HU.json":' },
];

export function excalidraw(): Plugin {
	const done = new Set<number>();
	return {
		name: "excalidraw",
		enforce: "pre",
		config: () => ({
			define: { __EXCALIDRAW_ASSETS__: JSON.stringify(`${assets}/`) },
			resolve: {
				alias: [
					{ find: /^@excalidraw\/excalidraw$/, replacement: `${folder}/dist/prod/index.js` },
					{ find: /^@excalidraw\/excalidraw\/index\.css$/, replacement: `${folder}/dist/prod/index.css` },
					{ find: /^@excalidraw\/mermaid-to-excalidraw$/, replacement: `${import.meta.dirname}/src/drawings/no-mermaid.ts` },
					{ find: /^\.\/subset-shared\.chunk\.js$/, replacement: `${import.meta.dirname}/src/drawings/whole-fonts.ts` },
					{ find: /^\.\/subset-worker\.chunk\.js$/, replacement: `${import.meta.dirname}/src/drawings/whole-fonts.ts` },
				],
			},
		}),
		transform(code, id) {
			if (!id.startsWith(`${folder}/dist/prod/`)) return null;
			let now = code;
			changes.forEach(({ file, from, to }, i) => {
				if (!file.test(id) || now.search(from) < 0) return;
				now = now.replace(from, to);
				done.add(i);
			});
			return now === code ? null : { code: now, map: null };
		},
		buildEnd(error) {
			if (error || this.meta.watchMode) return;
			changes.forEach(({ from }, i) => {
				if (!done.has(i)) this.error(`Excalidraw ${version} has no ${from} to change (vite-excalidraw.ts)`);
			});
		},
		writeBundle({ dir }) {
			for (const family of readdirSync(`${folder}/dist/prod/fonts`)) {
				if (!without.includes(family)) cpSync(`${folder}/dist/prod/fonts/${family}`, `${dir}/${assets}/fonts/${family}`, { recursive: true });
			}
		},
		configureServer(server) {
			server.middlewares.use(`/${assets}`, (req, res, next) => {
				const file = `${folder}/dist/prod${(req.url ?? "").split("?")[0]}`;
				if (!/\/fonts\/\w+\/[\w.-]+\.woff2$/.test(file) || !existsSync(file)) return next();
				res.setHeader("Content-Type", "font/woff2");
				createReadStream(file).pipe(res);
			});
		},
	};
}
