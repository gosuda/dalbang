# Wave 0 spikes

Receipts for the go/no-go spikes in the approved design plan. Raw output lives in `.cache/spikes/wave0/` (local, not versioned).

| Spike | Result | Evidence |
|---|---|---|
| Chrome redistribution | **Fails**: a public image may not contain Google Chrome | The .deb's only licence file, `/opt/google/chrome/WidevineCdm/LICENSE` (158.0.8127.107), says "You may not use, modify, sell, or otherwise distribute the Software without a separate license agreement with Google." Google's Terms of Service: "You may not copy, modify, distribute, sell, or lease any part of our services or software." Chrome for Testing ships the same component. Local builds for our own spikes are not distribution |
| Desktop image build (outside gvx) | **Passes** on linux/amd64 | Publishable `ghcr.io/gosuda/dalbang-desktop:2026.12.07` (Chromium 156.0.8078.129 from the xtradeb PPA), manifest `sha256:872de3d245dfac89a084e66299c8d8c084af02aed56e56c5bf60dee00712c10f`, 15 layers, 1.36 GB unpacked. Under plain Docker: websockify up in 4.8 s, noVNC 200, Xtigervnc 1280x800 and xfce4-session running, 264.5 MiB idle and 608.8 MiB with Chromium open. The CDP wrapper answers on 127.0.0.1:9222, and all five Chromium policies apply. No Google package, path or key in any layer. arm64 was not built: this host has no arm64 emulation, so it goes to CI |
| Desktop boot under gvx | pending | |
| Screen path | pending | |
| Hibernate | pending | |
| Providers | blocked: needs xAI, OpenAI and Anthropic keys | |
| Flutter client | pending | |
| CDP + WebRTC | pending | |
| Voice | blocked: needs provider keys | |

## Licences of the rest of the image (for the publishing task)

- WhiteSur GTK theme: MIT; keep its notice.
- WhiteSur icon theme and cursors: GPL-3.0. Ship the licence and point to the pinned source. The default icon build carries the Apple logo, so build it with the KDE Plasma logo option or remove those icons.
- Inter, JetBrains Mono, Public Sans and Source Sans 3: OFL-1.1. Ship each notice and licence next to the fonts, and install Source Sans 3 unmodified.
- The Cursor logo: no licence found (Anysphere reserves all rights). The published image drops it.
