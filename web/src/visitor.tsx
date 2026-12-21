// A visitor's page of a drawing: someone who came with a public link watches it here, at the link's own address
// (/s/{token}/items/{item}/drawing, internal/server/drawingsoutside.go). It has nothing else of the interface, and is in
// the language that the link's other pages are in: the one the address names, or the browser's.
import "./styles.css";
import { Suspense, lazy } from "react";
import { createRoot } from "react-dom/client";
import { prepare } from "./drawings/prepare";
import { throughLink } from "./drawings/source";
import { start } from "./i18n";

const Drawing = lazy(() => {
	prepare("/s/guest"); // where the interface's files are for whoever is not signed in
	return import("./drawings/page").then((m) => ({ default: m.Drawing }));
});

const root = document.getElementById("root");
if (!root) throw new Error("visitor.html has no #root");

const here = new URL(window.location.href);
const source = throughLink(here);
void start(here.searchParams.get("lang")).then(() =>
	createRoot(root).render(
		<Suspense>
			<Drawing source={source} />
		</Suspense>,
	),
);
