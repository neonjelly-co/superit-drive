import { useQuery } from "@tanstack/react-query";
import { Download } from "lucide-react";
import { useEffect, useRef } from "react";
import { ApiError, api, pagesRoot } from "../api";
import { t } from "../i18n";

/**
 * The editor page: the editor fills the screen, and its own title bar shows the file's name (where it can be renamed)
 * and the close button. The token is posted into the editor's frame, never put in the address. Closing the editor goes
 * back to the folder the person came from. A session that the Drive has ended for good loads the page again, which opens
 * the file anew or says why not.
 */
export function OfficeEditor({ placeId, itemId }: { placeId: number; itemId: number }) {
	const session = useQuery({
		queryKey: ["office-file", placeId, itemId],
		queryFn: () => api.openInOffice(placeId, itemId),
		retry: false,
	});
	const form = useRef<HTMLFormElement>(null);
	const posted = useRef(false);
	const stepsAtFirst = useRef(0);

	useEffect(() => {
		stepsAtFirst.current = window.history.length;
	}, []);

	useEffect(() => {
		if (!session.data || posted.current) return;
		posted.current = true;
		form.current?.submit();
	}, [session.data]);

	const origin = originOf(session.data?.editorUrl);
	useEffect(() => {
		if (!origin) return;
		const onMessage = (event: MessageEvent) => {
			if (event.origin !== origin) return;
			const data = typeof event.data === "string" ? parse(event.data) : event.data;
			const id = data && typeof data === "object" && "MessageId" in data ? String(data.MessageId) : "";
			if (id === "UI_Close" || event.data === "UI_Close") back(stepsAtFirst.current);
			if (id === "Session_Closed" && reasonOf(data) === "OwnerTermination") window.location.reload();
		};
		window.addEventListener("message", onMessage);
		return () => window.removeEventListener("message", onMessage);
	}, [origin]);

	// The frame has no address of its own before the form is posted into it, so what it may use is given to the editor's by
	// name.
	const allow = ["clipboard-read", "clipboard-write", "fullscreen"].map((use) => `${use} ${origin}`).join("; ");

	return (
		<div className="flex h-dvh flex-col bg-background text-foreground">
			{session.isError ? (
				<NotOpened error={session.error} placeId={placeId} itemId={itemId} again={() => void session.refetch()} />
			) : (
				<>
					<iframe name="office-frame" title={session.data?.name ?? t.office.opening} className="min-h-0 w-full flex-1 border-0" allow={origin && allow} />
					{session.data && (
						<form ref={form} method="post" action={session.data.editorUrl} target="office-frame" className="hidden">
							<input type="hidden" name="access_token" value={session.data.accessToken} />
							<input type="hidden" name="access_token_ttl" value={String(session.data.accessTokenTtl)} />
						</form>
					)}
				</>
			)}
		</div>
	);
}

/**
 * Why the file did not open, and what is left to do: the way back; the download, when they have the file and only the
 * editor does not open it (it is too large, or a kind it does not know, or too many are open); and trying again when
 * that may work later.
 */
function NotOpened({ error, placeId, itemId, again }: { error: Error; placeId: number; itemId: number; again: () => void }) {
	const status = error instanceof ApiError ? error.status : 0;
	const gone = status === 404 && pagesRoot() !== "";
	return (
		<main className="mx-auto w-full max-w-xl p-6 max-md:p-4">
			<p role="status">{gone ? t.office.gone : error.message || t.office.couldNotOpen}</p>
			<div className="mt-5 flex flex-wrap gap-2">
				{(status === 409 || status === 503) && (
					<a href={api.downloadUrl(placeId, itemId)} download className={`${action} border-primary bg-primary text-primary-foreground hover:bg-primary/80`}>
						<Download aria-hidden className="size-4" /> {t.common.download}
					</a>
				)}
				{(status === 503 || status === 0) && (
					<button type="button" onClick={again} className={`${action} border-border bg-card hover:bg-muted`}>
						{t.common.tryAgain}
					</button>
				)}
				<button type="button" onClick={() => back(window.history.length)} className={`${action} border-border bg-card hover:bg-muted`}>
					{t.office.back}
				</button>
			</div>
		</main>
	);
}

const action =
	"inline-flex h-9 items-center gap-1.5 rounded-md border px-3 text-sm font-medium outline-none focus-visible:ring-[3px] focus-visible:ring-ring/50 max-md:h-11";

function originOf(address = ""): string {
	try {
		return new URL(address).origin;
	} catch {
		return "";
	}
}

function parse(data: string): unknown {
	try {
		return JSON.parse(data);
	} catch {
		return data;
	}
}

function reasonOf(message: object): unknown {
	const values = "Values" in message ? message.Values : null;
	return values && typeof values === "object" && "Reason" in values ? values.Reason : undefined;
}

/**
 * Back to where the person came from. On a small screen the editor adds steps of its own to the history, so a step back
 * would stay in the editor: then it is the page they came from by its address.
 */
function back(stepsAtFirst: number) {
	if (window.history.length > 1 && window.history.length === stepsAtFirst) window.history.back();
	else window.location.replace(cameFrom(document.referrer, window.location, pagesRoot()));
}

/** The page the person came from, when it is another of these pages, or else the first of them. */
export function cameFrom(referrer: string, here: { origin: string; href: string }, root: string): string {
	return referrer.startsWith(`${here.origin}${root}/`) && referrer !== here.href ? referrer : `${root}/`;
}
