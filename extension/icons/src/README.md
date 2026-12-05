# Icons

- `icon48.png`, `icon128.png` (and the installer's `QuickDownload.ico`): the full
  detective-flame logo.
- `icon16.png`, `icon32.png` (toolbar): `toolbar.svg`, the flame and the hat only,
  so the icon stays readable at 16 px.

To re-render the toolbar sizes, open `toolbar.svg` in Chrome/Edge headless at
exactly 16×16 and 32×32 CSS px with device scale 1 and a transparent background
(`--default-background-color=00000000 --force-device-scale-factor=1 --screenshot`),
crop, then recompress losslessly (keep a file only if every pixel is identical).
