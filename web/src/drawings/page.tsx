// The page of a drawing: Excalidraw below a bar with the drawing's name and whether it is saved. What is drawn goes
// through connection.ts; here is what is Excalidraw's about it.
import {
	CaptureUpdateAction,
	Excalidraw,
	MainMenu,
	isInvisiblySmallElement,
	reconcileElements,
	restoreElements,
	serializeAsJSON,
} from "@excalidraw/excalidraw";
import "@excalidraw/excalidraw/index.css";
import "./page.css";
import type { AppState, BinaryFileData, ExcalidrawImperativeAPI, ExcalidrawInitialDataState } from "@excalidraw/excalidraw/types";
import { ArrowLeft, Download } from "lucide-react";
import { Component, type ComponentProps, type ReactNode, useCallback, useEffect, useRef, useState } from "react";

import { lang, t } from "../i18n";
import { type Canvas, Connection, type Element, type Image, type Peer, type Pointer, type Settings, type Status, type View } from "./connection";
import { ready } from "./merge";
import { type Source, inPlace } from "./source";
import { collaborators, FollowingNote, People, persons, short, socketOf } from "./people";
import { onlyImage } from "./scene-files";

type Scene = ReturnType<ExcalidrawImperativeAPI["getSceneElementsIncludingDeleted"]>;
type LinkOpen = NonNullable<ComponentProps<typeof Excalidraw>["onLinkOpen"]>;

/** The settings of a drawing that belong to it, each with what it may be: a file, and another browser, can say anything. */
const settingsShared: { [key: string]: (v: unknown) => boolean } = {
	viewBackgroundColor: (v) => typeof v === "string" && /^[#a-zA-Z0-9(),.% ]{0,64}$/.test(v),
	gridSize: (v) => Number.isInteger(v) && (v as number) > 0 && (v as number) < 10_000,
	gridStep: (v) => Number.isInteger(v) && (v as number) > 0 && (v as number) < 10_000,
	gridModeEnabled: (v) => typeof v === "boolean",
};

const settingsOf = (from: object): Settings => Object.fromEntries(Object.entries(from).filter(([k, v]) => settingsShared[k]?.(v)));

/**
 * Elements as Excalidraw takes them, without those it cannot show. An "iframe" is a page that Excalidraw makes of code in
 * the drawing: it is never shown here, and stays in the file.
 */
function shown(elements: readonly Element[]): Scene {
	return elements.flatMap((e) => {
		if (!e || typeof e !== "object" || (e as { type?: unknown }).type === "iframe") return [];
		try {
			return restoreElements([e] as never, null) as unknown as Scene;
		} catch {
			return [];
		}
	});
}

/** The drawing on the page, for the connection. */
class ExcalidrawCanvas implements Canvas {
	api: ExcalidrawImperativeAPI | null = null;
	/** Whether Excalidraw shows the drawing that was opened. What comes before that waits. */
	private loaded = false;
	private waiting: (() => void)[] = [];
	private opened: Scene = [];
	private before: Settings = {};
	private mine: Settings = {};
	private peers: readonly Peer[] = [];
	private followed: Peer | null = null;
	/** What the one who is followed sees, and the size of the drawing here that it was fitted to. */
	private seen: { view: View; width: number; height: number } | null = null;

	constructor(
		private readonly start: (data: ExcalidrawInitialDataState) => void,
		private readonly shown: (peers: readonly Peer[]) => void,
		private readonly follows: (peer: Peer | null) => void,
		private readonly left: () => void,
	) {}

	/** Excalidraw is there. (The property onUserFollow, that its types have for this, does nothing.) */
	attach(api: ExcalidrawImperativeAPI) {
		this.api = api;
		api.onUserFollow(({ action, userToFollow: { socketId } }) => {
			// Not when the one who was followed left, or another took their place: this person moved the drawing.
			if (action === "UNFOLLOW" && this.followed && socketOf(this.followed) === socketId && this.peers.some((p) => socketOf(p) === socketId)) this.left();
		});
	}

	open(elements: Element[], settings: Settings) {
		this.opened = shown(elements);
		this.start({ elements: this.opened, appState: settingsOf(settings) as Partial<AppState>, scrollToContent: true });
	}

	/** Excalidraw has changed something, or only shows it again. */
	changed(state: AppState) {
		if (!this.api) return;
		const now = settingsOf(state);
		if (!this.loaded) {
			this.loaded = true;
			this.opened = [];
			this.before = now;
			for (const next of this.waiting) next();
			this.waiting = [];
			this.api.updateScene({ collaborators: collaborators(this.peers) });
			this.following(this.followed);
			return;
		}
		for (const [k, v] of Object.entries(now)) if (v !== this.before[k]) this.mine = { ...this.mine, [k]: v };
		this.before = now;
		if (this.seen && (this.seen.width !== state.width || this.seen.height !== state.height)) this.show(this.seen.view);
	}

	merge(elements: Element[], settings: Settings) {
		if (!this.loaded || !this.api) {
			this.waiting.push(() => this.merge(elements, settings));
			return;
		}
		const state = this.api.getAppState();
		const here = this.api.getSceneElementsIncludingDeleted();
		// What is being drawn, resized or written at this moment stays as it is until it is let go.
		const busy = new Set([state.newElement?.id, state.multiElement?.id, state.resizingElement?.id, state.editingTextElement?.id]);
		const remote = ready(here, shown(elements), busy) as unknown as Parameters<typeof reconcileElements>[1];
		const appState = settingsOf(settings);
		this.before = { ...this.before, ...appState };
		this.mine = Object.fromEntries(Object.entries(this.mine).filter(([k]) => !(k in appState)));
		this.api.updateScene({
			elements: reconcileElements(here, remote, state),
			appState: appState as Pick<AppState, "viewBackgroundColor">,
			// What others draw is not this person's to undo.
			captureUpdate: CaptureUpdateAction.NEVER,
		});
	}

	elements(): readonly Element[] {
		return this.loaded && this.api ? this.api.getSceneElementsIncludingDeleted() : this.opened;
	}

	settings = () => this.mine;
	unfinished = (e: Element) => isInvisiblySmallElement(e as never);
	image = (id: string) => this.api?.getFiles()[id as never] as Image | undefined;

	addImage(image: Image) {
		if (!this.loaded || !this.api) {
			this.waiting.push(() => this.addImage(image));
			return;
		}
		if (image.dataURL.startsWith("data:image/")) this.api.addFiles([image as unknown as BinaryFileData]);
	}

	others(peers: readonly Peer[]) {
		this.shown(peers);
		this.peers = peers;
		if (this.loaded) this.api?.updateScene({ collaborators: collaborators(peers) });
	}

	/** Excalidraw draws a frame around the drawing, and stops it by itself when this person moves the drawing (attach). */
	following(peer: Peer | null) {
		this.follows(peer);
		this.followed = peer;
		this.seen = null;
		if (!this.loaded) return;
		const userToFollow = peer && { socketId: socketOf(peer), username: short(peer.name) };
		this.api?.updateScene({ appState: { userToFollow } as never, captureUpdate: CaptureUpdateAction.NEVER });
	}

	/** All of what the other one sees, in the middle, as large as it fits. (Excalidraw's own way there takes only every
	 * tenth of a zoom, so that not even two windows of one size would show the same.) */
	show(view: View) {
		if (!this.loaded || !this.api) return;
		const { width, height } = this.api.getAppState();
		this.seen = { view, width, height };
		const zoom = Math.min(30, Math.max(0.1, Math.min(width / view.width, height / view.height)));
		const scrollX = width / zoom / 2 - (view.x + view.width / 2);
		const scrollY = height / zoom / 2 - (view.y + view.height / 2);
		this.api.updateScene({ appState: { scrollX, scrollY, zoom: { value: zoom } } as never, captureUpdate: CaptureUpdateAction.NEVER });
	}

	/** The drawing as it is on this page, as an .excalidraw file. */
	file(): Blob | null {
		if (!this.api) return null;
		const json = serializeAsJSON(this.api.getSceneElementsIncludingDeleted(), this.api.getAppState(), this.api.getFiles(), "local");
		return new Blob([json], { type: "application/json" });
	}
}

function back(home: string) {
	if (window.history.length > 1) window.history.back();
	else window.location.assign(home);
}

/**
 * Opens a link of a drawing: a page or a mail address in a new tab, which gets no hand on this one. Anything else, such
 * as a script, does nothing. A link to an element of this drawing goes there.
 */
const openLink = (canvas: ExcalidrawCanvas): LinkOpen => (element, event) => {
	event.preventDefault();
	let to: URL;
	try {
		to = new URL(element.link ?? "", window.location.href);
	} catch {
		return;
	}
	if (to.origin === window.location.origin && to.pathname === window.location.pathname) {
		const id = to.searchParams.get("element");
		const target = canvas.api?.getSceneElements().find((e) => e.id === id || e.groupIds.includes(id ?? ""));
		if (target) canvas.api?.scrollToContent(target, { fitToContent: true, animate: true });
		return;
	}
	if (["http:", "https:", "mailto:"].includes(to.protocol)) window.open(to.href, "_blank", "noopener,noreferrer");
};

const linkTo = (id: string) => {
	const to = new URL(window.location.href);
	to.searchParams.set("element", id);
	return to.href;
};

/** The page for a member or a guest. */
export default function DrawingPage({ placeId, itemId }: { placeId: number; itemId: number }) {
	const [source] = useState(() => inPlace(placeId, itemId));
	return <Drawing source={source} />;
}

export function Drawing({ source }: { source: Source }) {
	const [data, setData] = useState<ExcalidrawInitialDataState | null>(null);
	const [status, setStatus] = useState<Status | null>(null);
	const [peers, setPeers] = useState<readonly Peer[]>([]);
	const [followed, setFollowed] = useState<Peer | null>(null);
	const connection = useRef<Connection | null>(null);
	const [canvas] = useState(
		() =>
			new ExcalidrawCanvas(
				setData,
				(now) => {
					// They move all the time, and here is shown only who they are.
					const who = (peers: readonly Peer[]) => `${peers.length} ${persons(peers).map((p) => `${p.id} ${p.who} ${p.watches} ${p.name}`).join("\n")}`;
					setPeers((before) => (who(before) === who(now) ? before : now));
				},
				setFollowed,
				() => connection.current?.follow(null),
			),
	);

	useEffect(() => {
		const c = new Connection(source, canvas, setStatus);
		connection.current = c;
		const online = () => c.retry();
		const leaving = (e: BeforeUnloadEvent) => {
			if (c.wouldLose()) e.preventDefault();
		};
		// A browser that keeps the page for "back" would keep it without its connection.
		const shownAgain = (e: PageTransitionEvent) => {
			if (e.persisted) window.location.reload();
		};
		// Whoever looks at another page points nowhere in this one.
		const hidden = () => {
			if (document.hidden) c.point(null);
		};
		document.addEventListener("visibilitychange", hidden);
		window.addEventListener("online", online);
		window.addEventListener("beforeunload", leaving);
		window.addEventListener("pageshow", shownAgain);
		return () => {
			document.removeEventListener("visibilitychange", hidden);
			window.removeEventListener("online", online);
			window.removeEventListener("beforeunload", leaving);
			window.removeEventListener("pageshow", shownAgain);
			c.dispose();
		};
	}, [source, canvas]);

	const name = status?.name.replace(/\.excalidraw$/i, "") ?? "";
	useEffect(() => {
		if (name) document.title = name;
	}, [name]);

	// Saving is the Drive's, and there is no other file to open over this one: the browser's own answer to these keys
	// would be about the page.
	useEffect(() => {
		const keys = (e: KeyboardEvent) => {
			if ((e.ctrlKey || e.metaKey) && !e.shiftKey && !e.altKey && (e.key === "s" || e.key === "o")) e.preventDefault();
		};
		window.addEventListener("keydown", keys);
		return () => window.removeEventListener("keydown", keys);
	}, []);

	const drawn = useCallback(
		(_: unknown, state: AppState) => {
			canvas.changed(state);
			connection.current?.touched();
			connection.current?.select(Object.keys(state.selectedElementIds));
			const { scrollX, scrollY, width, height, zoom } = state;
			connection.current?.sees({ x: hundredth(-scrollX), y: hundredth(-scrollY), width: hundredth(width / zoom.value), height: hundredth(height / zoom.value) });
		},
		[canvas],
	);
	const points = useCallback(({ pointer, button }: { pointer: { x: number; y: number; tool: Pointer["tool"] }; button: "down" | "up" }) => {
		connection.current?.point({ x: tenth(pointer.x), y: tenth(pointer.y), tool: pointer.tool, down: button === "down" });
	}, []);

	const follow = useCallback((id: number | null) => connection.current?.follow(id), []);

	const downloadCopy = () => {
		const file = canvas.file();
		if (!file) return;
		const a = document.createElement("a");
		a.href = URL.createObjectURL(file);
		a.download = status?.name || t.drawings.untitled;
		a.click();
		setTimeout(() => URL.revokeObjectURL(a.href), 60_000);
	};

	// A connection that is back in a moment, as after the proxy took new settings, needs no note: it would move the
	// drawing under somebody's hand, twice. The bar says it at once.
	const lost = status?.phase === "lost";
	const [lostLong, setLostLong] = useState(false);
	useEffect(() => {
		setLostLong(false);
		if (!lost) return;
		const timer = setTimeout(() => setLostLong(true), 5000);
		return () => clearTimeout(timer);
	}, [lost]);
	const note = status && (!lost || lostLong || !data) && noteOf(status, data !== null);
	return (
		<div className="drawing flex h-dvh flex-col bg-background text-foreground">
			<header className="flex h-11 shrink-0 items-center gap-2 border-b border-border bg-card px-2">
				<button type="button" onClick={() => back(source.home)} title={t.drawings.back} aria-label={t.drawings.back} className="rounded-md p-2 hover:bg-muted">
					<ArrowLeft className="size-4" />
				</button>
				<h1 className="min-w-0 truncate text-sm font-medium">{name || t.drawings.whiteboard}</h1>
				<div className="ml-auto flex min-w-0 items-center gap-3 pr-2">
					<FollowingNote followed={followed} follow={follow} />
					<People peers={peers} followed={followed} follow={follow} />
					<p role="status" className="shrink-0 text-xs text-muted-foreground">
						{status && data && <Saved status={status} />}
					</p>
				</div>
			</header>
			{note && (
				<div role="alert" className="flex shrink-0 flex-wrap items-center gap-x-3 gap-y-2 border-b border-border bg-card px-4 py-2 text-sm">
					<p className={`min-w-0 basis-64 grow ${note.bad ? "text-destructive" : "text-attention"}`}>{note.text}</p>
					{note.again && (
						<button type="button" onClick={() => window.location.reload()} className={button}>
							{t.drawings.openAgain}
						</button>
					)}
					{note.copy &&
						(data ? (
							<button type="button" onClick={downloadCopy} className={button}>
								{t.drawings.downloadCopy}
							</button>
						) : (
							<a href={source.download} className={button}>
								{t.drawings.downloadCopy}
							</a>
						))}
				</div>
			)}
			<main className="min-h-0 flex-1" onDropCapture={dropped(canvas)}>
				{data ? (
					<Boundary
						fallback={
							<div className="flex flex-col items-start gap-4 p-6">
								<p className="text-sm text-muted-foreground">{t.drawings.couldNotShow}</p>
								<a href={source.download} className={button}>
									{t.drawings.downloadCopy}
								</a>
							</div>
						}
					>
						<Whiteboard
							canvas={canvas}
							data={data}
							name={name}
							canChange={status?.canChange ?? false}
							together={peers.length > 0}
							drawn={drawn}
							points={points}
							downloadCopy={downloadCopy}
						/>
					</Boundary>
				) : (
					status?.phase !== "ended" && <p className="p-6 text-sm text-muted-foreground">{t.drawings.opening}</p>
				)}
			</main>
		</div>
	);
}

/** Where somebody points needs no more digits than this. */
const tenth = (n: number) => Math.round(n * 10) / 10;
/** What part of it somebody sees does: zoomed in as far as it goes, a tenth is three pixels. */
const hundredth = (n: number) => Math.round(n * 100) / 100;

const button = "shrink-0 rounded-md border border-border bg-card px-3 py-1.5 text-sm font-medium text-foreground hover:bg-muted";

type WhiteboardProps = {
	canvas: ExcalidrawCanvas;
	data: ExcalidrawInitialDataState;
	name: string;
	canChange: boolean;
	/** Whether somebody else is there: Excalidraw then offers its laser pointer beside the tools. */
	together: boolean;
	drawn: (elements: unknown, state: AppState) => void;
	points: NonNullable<ComponentProps<typeof Excalidraw>["onPointerUpdate"]>;
	downloadCopy: () => void;
};

/** Excalidraw, without what the Drive does in its place or does not do. */
function Whiteboard({ canvas, data, name, canChange, together, drawn, points, downloadCopy }: WhiteboardProps) {
	const [onLinkOpen] = useState(() => openLink(canvas));
	return (
		<Excalidraw
			excalidrawAPI={(a) => canvas.attach(a)}
			initialData={data}
			onChange={drawn}
			onPointerUpdate={points}
			isCollaborating={together}
			name={name}
			viewModeEnabled={!canChange}
			langCode={lang === "hu" ? "hu-HU" : "en"}
			theme="light"
			autoFocus
			handleKeyboardGlobally
			aiEnabled={false}
			validateEmbeddable={false}
			onLinkOpen={onLinkOpen}
			generateLinkForSelection={linkTo}
			UIOptions={{ canvasActions: { loadScene: false, saveToActiveFile: false, toggleTheme: false } }}
		>
			<MainMenu>
				<MainMenu.Item onSelect={downloadCopy} icon={<Download />}>
					{t.drawings.downloadCopy}
				</MainMenu.Item>
				<MainMenu.DefaultItems.SaveAsImage />
				<MainMenu.DefaultItems.SearchMenu />
				<MainMenu.DefaultItems.Help />
				{canChange && (
					<>
						<MainMenu.DefaultItems.ClearCanvas />
						<MainMenu.Separator />
						<MainMenu.DefaultItems.ChangeCanvasBackground />
					</>
				)}
			</MainMenu>
		</Excalidraw>
	);
}

/** Lets only images be dropped, and only as images (scene-files.ts). */
const dropped = (canvas: ExcalidrawCanvas) => (event: React.DragEvent) => {
	const again = event.nativeEvent as DragEvent & { cleaned?: boolean };
	const [file] = again.dataTransfer?.files ?? [];
	if (again.cleaned || !file || !again.target) return;
	event.preventDefault();
	event.stopPropagation();
	const { target, clientX, clientY } = again;
	void onlyImage(file).then((image) => {
		if (!image) {
			canvas.api?.setToast({ message: t.drawings.onlyImages, closable: true, duration: 6000 });
			return;
		}
		const dataTransfer = new DataTransfer();
		dataTransfer.items.add(image);
		target.dispatchEvent(Object.assign(new DragEvent("drop", { bubbles: true, cancelable: true, clientX, clientY, dataTransfer }), { cleaned: true }));
	});
};

/** Whether the drawing is saved, in a word or two. */
function Saved({ status }: { status: Status }) {
	if (status.phase === "ended") return null;
	if (status.phase === "lost") return <span className="text-attention">{t.drawings.notConnected}</span>;
	if (!status.canChange) return t.drawings.viewOnly;
	if (status.save === "failed" || status.refused) return <span className="text-destructive">{t.drawings.notSaved}</span>;
	return status.unsent || status.save === "waiting" ? t.drawings.saving : t.drawings.saved;
}

type Note = { text: string; bad?: boolean; again?: boolean; copy?: boolean };

/** What the person has to know, and may do about it. */
function noteOf(s: Status, shown: boolean): Note | null {
	const d = t.drawings;
	if (s.phase === "ended") {
		const unsaved = shown && (s.unsent || s.save !== "saved");
		if (s.message) return { text: s.message, bad: true, copy: unsaved };
		switch (s.why) {
			case "no-access":
				return { text: d.noAccess, bad: true, copy: unsaved };
			case "gone":
				return { text: d.gone, bad: true, copy: shown };
			case "replaced":
				return { text: replaced(s, unsaved), bad: unsaved || s.copyWhy !== undefined, again: true, copy: shown };
			case "damaged":
				return { text: d.damaged, bad: true, copy: true };
			case "too-large":
				return { text: d.tooLarge, bad: true, copy: true };
			default:
				return { text: d.ended, bad: true, again: true, copy: unsaved };
		}
	}
	if (s.phase === "lost") {
		const why = s.why === "busy" ? d.busy : s.why === "restarting" ? d.restarting : (s.message ?? d.lost);
		return { text: shown && s.canChange ? `${why} ${d.keepOpen}` : why };
	}
	if (s.refused) return { text: s.refused === "full" ? d.tooMuch : d.notTaken, bad: true, copy: true };
	if (s.save === "failed") {
		return { text: s.saveWhy === "full" ? d.full : s.saveWhy === "no-access" ? d.mayNotSave : d.couldNotSave, bad: true, copy: true };
	}
	if (s.phase === "open" && !s.canChange && s.unsent) return { text: d.nowViewer, bad: true, copy: true };
	return null;
}

/** The file is another one now: where what was drawn here is, and what of it is nowhere else. */
function replaced(s: Status, unsaved: boolean): string {
	const d = t.drawings;
	if (s.copy) return `${d.replacedCopied(s.copy)}${s.unsent ? ` ${d.replacedLast}` : ""}`;
	if (s.copyWhy) return `${d.replaced} ${s.copyWhy === "no-access" ? d.replacedNoCopy : s.copyWhy === "full" ? d.replacedFull : d.replacedNotYet}`;
	return `${d.replaced} ${unsaved ? d.replacedUnsaved : d.replacedNothing}`;
}

/** Says so when a drawing breaks the page, instead of an empty one. */
class Boundary extends Component<{ fallback: ReactNode; children: ReactNode }, { broken: boolean }> {
	override state = { broken: false };
	static getDerivedStateFromError = () => ({ broken: true });
	override render() {
		return this.state.broken ? this.props.fallback : this.props.children;
	}
}
