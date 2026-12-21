// The Hungarian of Excalidraw that Excalidraw does not have yet, for what a drawing's page shows (vite-excalidraw.ts puts
// the two together). A test next to it says which of its English texts are in neither.
type Words = { [key: string]: string | Words };

export const missing: Words = {
	labels: {
		copySource: "Forrás másolása a vágólapra",
		changeStroke: "Körvonal színének módosítása",
		changeBackground: "Háttér színének módosítása",
		arrowhead_circle: "Kör",
		arrowhead_circle_outline: "Kör (körvonal)",
		arrowhead_triangle_outline: "Háromszög (körvonal)",
		arrowhead_diamond: "Rombusz",
		arrowhead_diamond_outline: "Rombusz (körvonal)",
		arrowhead_crowfoot_many: "Varjúláb (több)",
		arrowhead_crowfoot_one: "Varjúláb (egy)",
		arrowhead_crowfoot_one_or_many: "Varjúláb (egy vagy több)",
		more_options: "További lehetőségek",
		arrowtypes: "Nyíl típusa",
		arrowtype_sharp: "Szögletes nyíl",
		arrowtype_round: "Íves nyíl",
		arrowtype_elbowed: "Derékszögű nyíl",
		clearCanvas: "Vászon törlése",
		toggleGrid: "Rács be- és kikapcsolása",
		showFonts: "Betűtípusok megjelenítése",
		theme: "Téma",
		bindText: "Szöveg rögzítése az alakzathoz",
		link: {
			labelEmbed: "Hivatkozás és beágyazás",
			empty: "Nincs hivatkozás megadva",
			hint: "Írd vagy illeszd be a hivatkozást",
			goToElement: "Ugrás a célelemhez",
		},
		lineEditor: { edit: "Vonal szerkesztése", editArrow: "Nyíl szerkesztése" },
		sidebarLock: "Oldalsáv nyitva tartása",
		selectAllElementsInFrame: "A keret összes elemének kijelölése",
		removeAllElementsFromFrame: "Az összes elem eltávolítása a keretből",
		eyeDropper: "Szín felvétele a vászonról",
		zoomToFitViewport: "Nagyítás az ablak méretére",
		zoomToFitSelection: "Nagyítás a kijelölésre",
		zoomToFit: "Nagyítás, hogy minden elem látszódjon",
		autoResize: "Szöveg automatikus méretezése",
		imageCropping: "Kép körbevágása",
		unCroppedDimension: "Vágatlan méret",
		copyElementLink: "Elemre mutató hivatkozás másolása",
		linkToElement: "Hivatkozás egy elemre",
		wrapSelectionInFrame: "Kijelölés keretbe foglalása",
	},
	elementLink: {
		title: "Hivatkozás egy elemre",
		desc: "Kattints egy alakzatra a vásznon, vagy illessz be egy hivatkozást.",
		notFound: "A hivatkozott elem nincs a vásznon.",
	},
	search: {
		title: "Keresés a vásznon",
		noMatch: "Nincs találat…",
		singleResult: "találat",
		multipleResults: "találat",
		placeholder: "Szöveg keresése a vásznon…",
	},
	buttons: {
		copyLink: "Hivatkozás másolása",
		systemMode: "A rendszer témája",
		objectsSnapMode: "Igazítás az elemekhez",
	},
	alerts: { couldNotCopyToClipboard: "Nem sikerült a vágólapra másolni." },
	errors: {
		failedToFetchImage: "Nem sikerült letölteni a képet.",
		imageToolNotSupported: "A képek ki vannak kapcsolva.",
		brave_measure_text_error: {
			line1: "Úgy tűnik, a Brave böngészőt használod, bekapcsolt <bold>Aggressively Block Fingerprinting</bold> beállítással.",
			line2: "Ez elronthatja a <bold>szövegeket</bold> a rajzaidban.",
			line3: "Javasoljuk, hogy kapcsold ki ezt a beállítást. <link>Így teheted meg</link>.",
			line4: "Ha a beállítás kikapcsolása után sem jók a szövegek, nyiss egy <issueLink>hibajegyet</issueLink> a GitHubon, vagy írj a <discordLink>Discordon</discordLink>",
		},
		asyncPasteFailedOnRead: "Nem sikerült a beillesztés (a vágólap nem olvasható).",
		asyncPasteFailedOnParse: "Nem sikerült a beillesztés.",
		copyToSystemClipboardFailed: "Nem sikerült a vágólapra másolni.",
	},
	toolBar: {
		penMode: "Toll mód – érintés tiltása",
		frame: "Keret eszköz",
		hand: "Kéz (vászon mozgatása)",
	},
	element: {
		rectangle: "Téglalap",
		diamond: "Rombusz",
		ellipse: "Ellipszis",
		arrow: "Nyíl",
		line: "Vonal",
		freedraw: "Szabadkézi rajz",
		text: "Szöveg",
		image: "Kép",
		group: "Csoport",
		frame: "Keret",
		embeddable: "Beágyazott weboldal",
		selection: "Kijelölés",
		iframe: "Beágyazott oldal",
	},
	hints: {
		dismissSearch: "Esc a keresés bezárásához",
		canvasPanning: "A vászon mozgatásához tartsd nyomva az egér görgőjét vagy a szóközt húzás közben, vagy használd a kéz eszközt",
		arrowTool: "Kattints több ponthoz, vagy húzd egyetlen vonalhoz. Nyomd meg újra: {{arrowShortcut}}, hogy másik nyíltípust válassz.",
		lineEditor_info: "A pontok szerkesztéséhez CtrlOrCmd és dupla kattintás, vagy CtrlOrCmd + Enter",
		createFlowchart: "CtrlOrCmd és egy nyílbillentyű: folyamatábra készítése",
		eraserRevert: "Tartsd nyomva az Alt billentyűt a törlésre jelölt elemek visszaállításához",
		firefox_clipboard_write:
			'Ez a funkció valószínűleg bekapcsolható, ha a "dom.events.asyncClipboard.clipboardItem" beállítás értéke "true". A Firefox beállításai az "about:config" oldalon módosíthatók.',
		disableSnapping: "Tartsd nyomva a CtrlOrCmd billentyűt az igazítás kikapcsolásához",
		enterCropEditor: "Kattints duplán a képre, vagy nyomj Entert a körbevágásához",
		leaveCropEditor: "Kattints a képen kívülre, vagy nyomj Entert vagy Escape-et a körbevágás befejezéséhez",
	},
	helpDialog: {
		createFlowchart: "Folyamatábra készítése egy alakzatból",
		navigateFlowchart: "Mozgás a folyamatábrában",
		editLineArrowPoints: "Vonal vagy nyíl pontjainak szerkesztése",
		editText: "Szöveg szerkesztése vagy címke hozzáadása",
		tools: "Eszközök",
		toggleElementLock: "Kijelölés zárolása vagy feloldása",
		movePageUpDown: "Mozgás fel vagy le",
		movePageLeftRight: "Mozgás balra vagy jobbra",
		cropStart: "Kép körbevágása",
		cropFinish: "Kép körbevágásának befejezése",
	},
	imageExportDialog: {
		label: {
			withBackground: "Háttér",
			onlySelected: "Csak a kijelölt",
			darkMode: "Sötét mód",
			embedScene: "Rajz beágyazása",
			scale: "Méretarány",
			padding: "Margó",
		},
		tooltip: { embedScene: "A rajz adatai is bekerülnek az exportált PNG vagy SVG fájlba, így a rajz visszaállítható belőle.\nEttől nagyobb lesz a fájl." },
		title: { exportToPng: "Exportálás PNG-be", exportToSvg: "Exportálás SVG-be", copyPngToClipboard: "PNG másolása a vágólapra" },
	},
	stats: {
		shapes: "Alakzatok",
		fullTitle: "A vászon és az alakzatok tulajdonságai",
		generalStats: "Általános",
		elementProperties: "Az alakzat tulajdonságai",
	},
	toast: {
		copyToClipboardAsSvg: "Vágólapra másolva SVG-ként: {{exportSelection}}\n({{exportColorScheme}})",
		pasteAsSingleElement: "{{shortcut}}: beillesztés egyetlen elemként,\nvagy illeszd be egy meglévő szövegbe",
		elementLinkCopied: "A hivatkozás a vágólapra került",
	},
	colors: { grape: "Szőlő" },
	colorPicker: {
		mostUsedCustomColors: "Leggyakoribb egyéni színek",
		colors: "Színek",
		shades: "Árnyalatok",
		noShades: "Ennek a színnek nincsenek árnyalatai",
	},
	commandPalette: { title: "Parancspaletta" },
	quickSearch: { placeholder: "Gyorskeresés" },
	fontList: {
		badge: { old: "régi" },
		sceneFonts: "Ebben a rajzban",
		availableFonts: "Elérhető betűtípusok",
		empty: "Nincs ilyen betűtípus",
	},
};

/** The words of Excalidraw's own module of Hungarian (one export for each group), with those above where it has none. */
export function complete(theirs: object): Words {
	const both = (a: Words, b: Words): Words => {
		const all: Words = { ...a };
		for (const [key, ours] of Object.entries(b)) {
			const had = a[key];
			all[key] = typeof ours === "string" ? had || ours : both(typeof had === "object" ? had : {}, ours);
		}
		return all;
	};
	return both(theirs as Words, missing);
}
