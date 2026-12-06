# Explainer video

`explainer.html` is the source of the README GIF (`docs/img/explainer.gif`) and
the 16:9 social video. It is a deterministic timeline: `render(t)` draws the
frame at `t` seconds, so the same input always produces the same frames.

Open `explainer.html?t=25` in a browser to see any moment.

## Render

Requires Node, Google Chrome and ffmpeg.

```sh
cd docs/video/capture
PUPPETEER_SKIP_DOWNLOAD=1 npm install

# 16:9 social cut, 1920x1080 at 30 fps
node capture.js social 1920 1080 30 ../frames-social
ffmpeg -framerate 30 -i ../frames-social/f%05d.png -c:v libx264 -pix_fmt yuv420p \
  -crf 18 -preset slow -movflags +faststart ../acdm-explainer-16x9.mp4

# README GIF: same timeline at 1.25x, 800 px, 12 fps
SPEED=1.25 node capture.js readme 800 450 12 ../frames-readme
ffmpeg -framerate 12 -i ../frames-readme/f%05d.png -vf \
  "split[a][b];[a]palettegen=max_colors=128:stats_mode=diff[p];[b][p]paletteuse=dither=bayer:bayer_scale=4:diff_mode=rectangle" \
  -loop 0 ../../img/explainer.gif

# Keyframes for review
node capture.js social 1280 720 30 ../keys 6,9.5,14,25.6,37
```

Set `CHROME` if Chrome is not at the default macOS path.

## Editing

Timing lives in the `T` and `D` tables near the top of `explainer.html`;
captions, packet schedules and colors are defined beside them. Agent logos in
`logos.js` come from [Lobe Icons](https://github.com/lobehub/lobe-icons) (MIT);
the marks belong to their owners and are shown only to indicate compatibility.
