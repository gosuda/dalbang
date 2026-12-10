# image

Recipe for the dalbang desktop image: the upstream xfce-novnc recipe (Ubuntu 24.04, XFCE, TigerVNC, noVNC, Plank, WhiteSur) with Chromium in place of Google Chrome, because the Chrome .deb licence forbids redistribution.

- `UPSTREAM`: upstream URL and pinned commit.
- `ubuntu-user.patch`: guards upstream's `useradd`; the ubuntu:24.04 base already has uid 1000 `ubuntu`.
- `chromium.patch`: Chromium from ppa:xtradeb/apps (signing key fetched by the fingerprint Launchpad reports, checked in the RUN). The wrapper sits at /usr/local/bin/chromium; the dock item, XFCE helper and desktop entry launch it. Replaces the earlier arch-chrome.patch, which fixed the architecture of the Google repo line.
- `prune-assets.patch`: no Cursor logo (the panel menu uses the stock `view-app-grid` icon); the Apple logo icons of WhiteSur (start-here, folder-apple and the symlinks to them) are kept out of the build context, so no layer holds them; icon caches are rebuilt.
- `wallpaper.patch`: the wallpaper of unknown origin is not shipped; every xfdesktop entry uses a two-colour vertical gradient (color-style 2; 1 is horizontal) with colors sampled from the old picture instead.
- `labels-licenses.patch`: OCI labels, and `licenses/` copied to /usr/share/doc/dalbang-desktop/.
- `licenses/`: NOTICE and the licence texts (WhiteSur MIT and GPL-3.0, OFL-1.1 fonts).
- Boot files, which the server writes into the guest, live in internal/out/gvx/boot/: `chromium` to /usr/local/bin/chromium (0755), `chromium-policy.json` to /etc/chromium/policies/managed/, and `xfwm4.xml` to /etc/xdg/xfce4/xfconf/xfce-perchannel-xml/, which locks xfwm4 compositing off for the desktop user.
- The dalbang worker does not run the image's entrypoint. internal/out/gvx/boot.go starts the desktop itself, from the image's tini, xauth, install, Xtigervnc, /etc/init.d/dbus, xdpyinfo, /etc/skel and /usr/local/share/xstartup, and overrides the image's VNC_RESOLUTION, VNC_PORT, VNC_DPI, DISPLAY and NOVNC_PORT with what it starts. Files runs its guest program, internal/app/guestfiles.py, with the image's /usr/bin/python3. websockify and TigerVNC's wrapper serve plain Docker runs only.

CI builds one platform at a time with `scripts/build-image.sh PLATFORM ARCHIVE`, which writes an OCI archive and needs a host of that architecture. To run the image under plain Docker, build it by hand from the repository root; the patches apply in this order:

    git clone https://git.iwanhae.kr/wan/xfce-novnc.git .cache/image/src
    git -C .cache/image/src checkout 02bd9e17fdd4b285f2ec047f91a3a92a5c0ac179
    for p in ubuntu-user chromium prune-assets labels-licenses wallpaper; do git -C .cache/image/src apply ../../../image/$p.patch; done
    docker buildx build --platform linux/amd64 --provenance=false --build-context licenses=image/licenses \
      --label org.opencontainers.image.created=$(date -u +%FT%TZ) \
      --label org.opencontainers.image.version=2026.12.07 \
      --tag ghcr.io/gosuda/dalbang-desktop:2026.12.07 --load .cache/image/src

For arm64 use `--platform linux/arm64` on an arm64 host; the PPA ships arm64. Add `--label org.opencontainers.image.revision=<dalbang commit>` for a release build.
