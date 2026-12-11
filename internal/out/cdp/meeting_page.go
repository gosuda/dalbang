package cdp

// meetingScript is the one function the adapter calls in the meeting tab,
// in its own isolated world, where the page's scripts cannot replace what
// it calls. It takes a request whose op names the step:
//
//   - probe: which of the page's markers show, a marker showing only
//     elements that are rendered, and whose rendered text holds its text;
//   - click: clicks the one element the markers in at show, and returns how
//     many they show;
//   - read: the attribute attr of the one element at shows;
//   - name: writes name into the one input at shows and reads it back;
//   - captions: the finished caption lines after line after, at most max and
//     together at most budget characters of speakers and texts, and the
//     number of the oldest line kept; null before any other call.
//
// Its first call in a document starts watching the captions. A line is
// finished once a later entry follows it or it leaves the page, so the line
// a speaker is still saying, which the platforms rewrite as they go, is
// never read half done. Each finished line with text gets the next number;
// the world keeps the last keep of them, each speaker cut at maxSpeaker
// characters and each text at maxText, with speakerCut or textCut set when
// it cut one. The world outlives the DevTools
// session that made it, so a later connection reads on where the last one
// stopped.
const meetingScript = `function (req) {
	const page = req.page;
	const flat = (el) => (el?.textContent ?? "").replace(/\s+/g, " ").trim();
	const shows = (m) => [...document.querySelectorAll(m.selector)].filter((el) => el.checkVisibility() && (!m.text || el.innerText.includes(m.text)));
	const shown = (m) => shows(m).length > 0;
	const watch = (c) => {
		const state = {seq: 0, lines: [], live: new Map(), done: new WeakSet()};
		const read = (entry) => ({
			speaker: c.speaker ? flat(entry.querySelector(c.speaker)) : "",
			text: c.text ? flat(entry.querySelector(c.text)) : flat(entry),
		});
		const scan = () => {
			const region = document.querySelector(c.region);
			const entries = region ? [...region.querySelectorAll(c.entry)] : [];
			for (const entry of entries) {
				if (!state.done.has(entry)) state.live.set(entry, read(entry));
			}
			const writing = entries.at(-1);
			for (const [entry, line] of state.live) {
				if (entry === writing && entry.isConnected) continue;
				state.live.delete(entry);
				state.done.add(entry);
				if (!line.text) continue;
				state.lines.push({
					seq: ++state.seq,
					speaker: line.speaker.slice(0, req.maxSpeaker),
					text: line.text.slice(0, req.maxText),
					speakerCut: line.speaker.length > req.maxSpeaker,
					textCut: line.text.length > req.maxText,
					at: Date.now(),
				});
				if (state.lines.length > req.keep) state.lines.shift();
			}
		};
		new MutationObserver(scan).observe(document, {subtree: true, childList: true, characterData: true});
		scan();
		return state;
	};
	if (req.op === "captions") {
		const c = globalThis.dalbangCaptions;
		if (!c) return null;
		const lines = [];
		let size = 0;
		for (const l of c.lines) {
			if (l.seq <= req.after) continue;
			size += l.speaker.length + l.text.length;
			if (lines.length === req.max || (lines.length > 0 && size > req.budget)) break;
			lines.push(l);
		}
		return {kept: c.lines[0]?.seq ?? c.seq + 1, lines};
	}
	globalThis.dalbangCaptions ??= watch(page.captions);
	const found = (req.at ?? []).flatMap(shows);
	switch (req.op) {
	case "probe":
		return {
			refused: page.refused.some(shown),
			inCall: shown(page.inCall),
			lobby: page.lobby.some(shown),
			prejoin: shown(page.prejoin),
			captions: shown(page.captionsShown),
		};
	case "click":
		if (found.length === 1) found[0].click();
		return found.length;
	case "read":
		return {count: found.length, value: found.length === 1 ? found[0].getAttribute(req.attr) : null};
	case "name":
		if (found.length !== 1) return {count: found.length, value: null};
		found[0].value = req.name;
		found[0].dispatchEvent(new Event("input", {bubbles: true}));
		found[0].dispatchEvent(new Event("change", {bubbles: true}));
		return {count: 1, value: found[0].value};
	}
	throw new Error("no step " + req.op);
}`
