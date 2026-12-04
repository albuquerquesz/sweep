# Waybar module

`sweep waybar` (same as `sweep status --waybar`) prints one JSON line for a
waybar `custom` module with `"return-type": "json"`:

```json
{"text":"181G","alt":"ok","tooltip":"/  181G free of 476G (61% used) · ok\nwarn below 40G · act below 15G\n~1.9G reclaimable by sweep (safe)","class":"ok","percentage":61}
```

| field        | meaning                                                        |
|--------------|----------------------------------------------------------------|
| `text`       | free space on the watched mount with the worst level           |
| `alt`        | `ok`, `warn` or `critical` (selects `format-icons`)            |
| `class`      | same as `alt`; becomes a CSS class on `#custom-sweep`          |
| `percentage` | used space, 0–100 (like `df`'s Use%)                           |
| `tooltip`    | every mount, thresholds, reclaimable estimate, last clean      |

The reclaimable estimate is cached for 30 minutes in
`$XDG_STATE_HOME/sweep/state.json`, so a short `interval` stays cheap.

## Module config

Add to your waybar config (JSONC) and put `"custom/sweep"` in a `modules-*` list:

```jsonc
"custom/sweep": {
  "exec": "sweep waybar",
  "return-type": "json",
  "interval": 300,
  "signal": 9,
  "format": "{icon} {text}",
  "format-icons": { "ok": "󰋊", "warn": "󰪥", "critical": "󰀦" },
  "tooltip": true,
  "on-click": "uwsm app -- kitty -e sh -c 'sweep scan; read -r _'",
  "on-click-right": "sweep clean --level safe --yes --notify",
  "on-click-middle": "pkill -RTMIN+9 waybar"
}
```

Replace `uwsm app -- kitty -e` with however you launch a terminal.

To refresh the module right after every clean, set the same signal number in
sweep's config; sweep then runs `pkill -RTMIN+9 waybar` after each clean:

```toml
# ~/.config/sweep/config.toml
waybar_signal = 9
```

## CSS

```css
#custom-sweep { padding: 0 8px; }
#custom-sweep.ok       { color: @foreground; }
#custom-sweep.warn     { color: #f9e2af; }
#custom-sweep.critical {
  color: #1e1e2e;
  background: #f38ba8;
  border-radius: 8px;
  animation: sweep-blink 1s steps(2) infinite;
}
#custom-sweep.error    { color: #6c7086; }
@keyframes sweep-blink { to { background: #eba0ac; } }
```

If sweep cannot read the disk or its config file it prints `{"text":"?","class":"error",...}`
instead of failing, so the bar never shows a broken module.
