// In the place of the part of Excalidraw that cuts an exported SVG's fonts down to the letters it uses
// (vite-excalidraw.ts). That part is 1.8 MB, larger than all the rest of Excalidraw, and makes code out of texts as it
// runs, which the page's policy forbids. An exported SVG has the whole fonts it uses instead: some 50 kB more.
export const Commands = {};

export async function toBase64(font: ArrayBuffer): Promise<string> {
	return new Promise((resolve, reject) => {
		const reader = new FileReader();
		reader.onload = () => resolve(reader.result as string);
		reader.onerror = () => reject(reader.error);
		reader.readAsDataURL(new Blob([font], { type: "font/woff2" }));
	});
}

export const subsetToBase64 = toBase64;
