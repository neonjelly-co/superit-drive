// In the place of @excalidraw/mermaid-to-excalidraw, which the Drive leaves out (vite-excalidraw.ts). Excalidraw asks it
// whether a pasted text is a diagram, and pastes it as a text when it is told no.
export async function parseMermaidToExcalidraw(): Promise<never> {
	throw new Error("no diagrams from Mermaid");
}
