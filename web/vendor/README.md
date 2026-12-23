# Vendored frontend libraries (local, no CDN required at runtime)

- `xterm.js` / `xterm.css`: @xterm/xterm 5.5.0
  Source: https://cdn.jsdelivr.net/npm/@xterm/xterm@5.5.0/lib/xterm.js
          https://cdn.jsdelivr.net/npm/@xterm/xterm@5.5.0/css/xterm.css
  License: MIT (https://github.com/xtermjs/xterm.js)
- `xterm-addon-fit.js`: @xterm/addon-fit 0.10.0
  Source: https://cdn.jsdelivr.net/npm/@xterm/addon-fit@0.10.0/lib/addon-fit.js
  License: MIT

These files are embedded into the pc-server binary via //go:embed.
If they are ever removed, app.js falls back to loading the same versions
from jsDelivr CDN and shows a notice in the SSH panel.
