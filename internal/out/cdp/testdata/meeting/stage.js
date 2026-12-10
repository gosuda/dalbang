// stage.js plays a meeting on a reproduced platform page for the meeting
// tests. The page defines window.platform, the parts of its DOM a meeting
// changes; stage.js drives them the way the platform does and posts every
// device toggle and the join to /record, so the test reads what the adapter
// did from the page's side.
(() => {
	const p = window.platform;
	const record = (event) => fetch("/record", {method: "POST", body: JSON.stringify(event)});
	const refuse = new URLSearchParams(location.search).has("refuse");
	// A background tab throttles timers, not messages: each step is a task
	// of its own, so every change reaches the page's observers.
	const tick = () => new Promise((resolve) => {
		const channel = new MessageChannel();
		channel.port1.onmessage = resolve;
		channel.port2.postMessage(0);
	});

	// A page starts with its devices on, unless it sets startsOn to false.
	const startsOn = p.startsOn ?? true;
	for (const [device, el] of Object.entries(p.devices)) {
		p.setDevice(el, startsOn);
		record({device, on: startsOn});
		el.addEventListener("click", () => {
			const on = !p.isOn(el);
			p.setDevice(el, on);
			record({device, on});
		});
	}

	const play = async () => {
		const script = await (await fetch("/captions.json")).json();
		for (const u of script.utterances) {
			const entry = p.addEntry(u.speaker, u.says[0]);
			for (const said of u.says.slice(1)) {
				await tick();
				entry.say(said);
			}
			await tick();
			if (u.removed) {
				entry.remove();
				await tick();
			}
		}
	};

	p.join.addEventListener("click", async () => {
		record({joined: p.name.value});
		p.showLobby();
		await new Promise((resolve) => setTimeout(resolve, 300));
		if (refuse) {
			p.showRefused();
			return;
		}
		p.showCall();
		p.wireCaptions(play);
	});
})();
