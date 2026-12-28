# Favicon artwork

The favicon is a close-up of the town crier from `docs/images/town-crier.png`.
`internal/reader/static/favicon.svg` is the source. The raster sizes are checked
in, so building Tidings needs no graphics tools.

To regenerate them, install librsvg's `rsvg-convert` and ImageMagick, then run
from the repository root:

```sh
rsvg-convert --width 16 --height 16 --output internal/reader/static/favicon-16.png internal/reader/static/favicon.svg
rsvg-convert --width 32 --height 32 --output internal/reader/static/favicon-32.png internal/reader/static/favicon.svg
rsvg-convert --width 48 --height 48 --output internal/reader/static/favicon-48.png internal/reader/static/favicon.svg
rsvg-convert --width 180 --height 180 --output internal/reader/static/apple-touch-icon.png internal/reader/static/favicon.svg
magick internal/reader/static/favicon-16.png internal/reader/static/favicon-32.png internal/reader/static/favicon-48.png internal/reader/static/favicon.ico
```

The icons for installing Tidings as an app are listed in
`internal/reader/static/manifest.json`. The maskable one fills its square,
because Android cuts it to its own shape:

```sh
for size in 192 512; do
  rsvg-convert --width "$size" --height "$size" --output "icon-$size.png" internal/reader/static/favicon.svg
  magick "icon-$size.png" -strip -colors 255 "PNG8:internal/reader/static/icon-$size.png"
done
sed -e 's/ clip-path="url(#portrait)"//' -e 's/viewBox="0 0 100 100"/viewBox="-14 -12 128 128"/' internal/reader/static/favicon.svg > maskable.svg
rsvg-convert --width 512 --height 512 --background-color '#355c48' --output maskable.png maskable.svg
magick maskable.png -strip -colors 255 PNG8:internal/reader/static/icon-maskable-512.png
rm icon-192.png icon-512.png maskable.svg maskable.png
```

Pages link the icons with a `?v=town-crier` suffix so browsers drop the old bell.
Change the suffix when the artwork changes.
